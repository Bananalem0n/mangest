package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"mangest/internal/inventory"
	"mangest/internal/repos"
	"mangest/internal/repos/repotest"
	"mangest/internal/runs"
	"mangest/internal/servers"
	"mangest/internal/store"
)

// lockedBuffer is a log the API's goroutines write while a test reads it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// newFileRunsAPI wires every call the way the program does, followed files
// included, and connects a repository holding examples/sample-repo-2 and
// files as repository 1. Ansible is the real one.
func newFileRunsAPI(t *testing.T, files map[string]string) (*runsAPI, *lockedBuffer) {
	t.Helper()
	ctx := context.Background()
	src := filepath.Join(t.TempDir(), "source")
	sample := filepath.Join("..", "..", "examples", "sample-repo-2")
	all := map[string]string{}
	err := filepath.WalkDir(sample, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(sample, p)
		b, err := os.ReadFile(p)
		all[filepath.ToSlash(rel)] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range files {
		all[name] = text
	}
	for name, text := range all {
		p := filepath.Join(src, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"init", "--quiet", "--initial-branch=main"}, {"add", "--all"}, {"commit", "--quiet", "-m", "files"},
	} {
		if _, err := repotest.Run(src, args...); err != nil {
			t.Fatal(err)
		}
	}

	data := t.TempDir()
	st, err := store.Open(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	rps, err := repos.New(st.DB(), repos.Config{DataDir: data})
	if err != nil {
		t.Fatal(err)
	}
	knownHosts := filepath.Join(data, "known_hosts")
	srvs, err := servers.New(st.DB(), servers.Config{KnownHostsFile: knownHosts, Files: rps})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := srvs.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	inv, err := inventory.New(st.DB(), inventory.Config{Source: rps, Servers: srvs, Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	rns, err := runs.New(st.DB(), runs.Config{DataDir: data, KnownHostsFile: knownHosts, Source: rps})
	if err != nil {
		t.Fatal(err)
	}
	logs := &lockedBuffer{}
	log := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	api := New(withPeople(st.DB(), Config{Version: "x", Logger: log, Servers: srvs, Repos: rps, Runs: rns, Inventory: inv}))
	ts := httptest.NewServer(api)
	t.Cleanup(ts.Close)
	a := &runsAPI{ts: ts, api: api, runs: rns, repos: rps, db: st, data: data, source: src,
		release: filepath.Join(t.TempDir(), "release")}
	t.Cleanup(func() { a.endAll(t) })
	if r := decodeRepo(t, call(t, ts, "POST", "/api/repositories", connectBody("ops", src)), http.StatusCreated); r.ID != 1 {
		t.Fatalf("repository %+v", r)
	}
	return a, logs
}

// follow follows a file of repository 1 in project 1.
func (a *runsAPI) follow(t *testing.T, body string) sourceJSON {
	t.Helper()
	return decodeSource(t, call(t, a.ts, "POST", "/api/projects/1/inventory-sources", body), http.StatusCreated)
}

// projectServers are project 1's servers by name.
func (a *runsAPI) projectServers(t *testing.T) map[string]serverJSON {
	t.Helper()
	var list struct {
		Servers []serverJSON `json:"servers"`
	}
	decodeStrict(t, call(t, a.ts, "GET", "/api/projects/1/servers", ""), http.StatusOK, &list)
	out := map[string]serverJSON{}
	for _, s := range list.Servers {
		out[s.Name] = s
	}
	return out
}

// commit changes files in the connected repository's source and commits
// them.
func (a *runsAPI) commit(t *testing.T, files map[string]string) {
	t.Helper()
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(a.source, filepath.FromSlash(name)), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := repotest.Run(a.source, "commit", "--quiet", "-am", "change"); err != nil {
		t.Fatal(err)
	}
}

func runBody(repository int64, playbook string, ids ...int64) string {
	b, _ := json.Marshal(map[string]any{"repository_id": repository, "playbook": playbook, "server_ids": ids})
	return string(b)
}

// labWithOdd is examples/sample-repo-2's lab.ini with web-3, and a host
// whose name Ansible would read as an option.
const labWithOdd = `[web]
web-1
web-3
--version

[db]
db-1

[lab:children]
web
db

[all:vars]
ansible_connection=local
ansible_python_interpreter=auto_silent
`

// Acceptance: a run on web-1 and db-1 leaves web-3 alone and gives web-1
// the greeting from inventories/group_vars/web.yml. A host named
// --version is skipped by the reader, and the run is limited through a
// file. The run records the file, the project and who started it, and
// each result where its server was.
func TestRunOnFollowedFile(t *testing.T) {
	a, _ := newFileRunsAPI(t, map[string]string{"inventories/lab.ini": labWithOdd})
	src := a.follow(t, `{"repository_id": 1, "path": "inventories/lab.ini", "environment_id": 1}`)
	if src.ServerCount != 3 || len(src.Skipped) != 1 || src.Skipped[0].Name != "--version" {
		t.Fatalf("followed file %+v, want three servers and --version skipped", src)
	}
	srvs := a.projectServers(t)
	if _, ok := srvs["--version"]; ok || len(srvs) != 3 {
		t.Fatalf("servers %v", srvs)
	}
	web1, db1 := srvs["web-1"], srvs["db-1"]
	run := started(t, a.start(t, runBody(1, "playbooks/show-greeting.yml", web1.ID, db1.ID)))
	if run.InventoryPath != "inventories/lab.ini" || run.ProjectID != 1 || run.StartedByUserID == nil ||
		*run.StartedByUserID != 1 || run.ConfirmedProtected {
		t.Errorf("started run %+v", run)
	}
	ended := a.wait(t, run.ID)
	if ended.Status != "succeeded" {
		t.Fatalf("run %+v\n%s", ended, a.outputLog(t, run.ID))
	}
	type where struct{ name, env, address, status string }
	var got []where
	for _, r := range ended.Results {
		got = append(got, where{r.ServerName, r.Environment, r.Address, r.Status})
	}
	want := []where{{"web-1", "default", web1.Address, "changed"}, {"db-1", "default", db1.Address, "changed"}}
	if !slices.Equal(got, want) || web1.Address == "" {
		t.Errorf("results %+v, want %+v", got, want)
	}

	entries, err := os.ReadDir(a.runs.ArtifactsDir(run.ID))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{"db-1.txt", "web-1.txt"}) {
		t.Errorf("artifacts %v, want one for each chosen server and none for web-3", names)
	}
	for name, want := range map[string]string{"web-1.txt": "from-the-repo-group-vars\n", "db-1.txt": "none\n"} {
		if b, err := os.ReadFile(filepath.Join(a.runs.ArtifactsDir(run.ID), name)); err != nil || string(b) != want {
			t.Errorf("%s holds %q (%v), want %q", name, b, err, want)
		}
	}
	if b, err := os.ReadFile(filepath.Join(a.runs.Dir(run.ID), "limit.txt")); err != nil || string(b) != "web-1\ndb-1\n" {
		t.Errorf("limit file %q (%v)", b, err)
	}
	for _, name := range []string{"overlay.yml", "inventory.json"} {
		if _, err := os.Lstat(filepath.Join(a.runs.Dir(run.ID), name)); err == nil {
			t.Errorf("the run has %s: no source user or key, and the file is the inventory", name)
		}
	}

	// The list's new filter.
	var list struct {
		Runs []runJSON `json:"runs"`
	}
	decodeStrict(t, call(t, a.ts, "GET", "/api/runs?started_by_user_id=1", ""), http.StatusOK, &list)
	if len(list.Runs) != 1 || list.Runs[0].ID != run.ID {
		t.Errorf("runs started by user 1: %+v", list.Runs)
	}
	decodeStrict(t, call(t, a.ts, "GET", "/api/runs?started_by_user_id=2", ""), http.StatusOK, &list)
	if len(list.Runs) != 0 {
		t.Errorf("runs started by user 2: %+v", list.Runs)
	}
	wantError(t, call(t, a.ts, "GET", "/api/runs?started_by_user_id=x", ""), http.StatusUnprocessableEntity, "validation_error")
}

// Acceptance: a followed file whose source sets ssh_user: Ansible sees
// that user for the chosen servers, through the overlay file.
func TestRunFollowedFileUser(t *testing.T) {
	// The repository names its own users, beside the file and in it: the
	// source's user replaces them all, under either name Ansible's ssh
	// reads it by.
	a, _ := newFileRunsAPI(t, map[string]string{
		"inventories/host_vars/web-1.yml": "ansible_user: from-host-vars\nansible_ssh_user: from-host-vars-ssh\n",
		"inventories/group_vars/lab.yml":  "ansible_user: from-group-vars\n",
		"playbooks/show-user.yml": `- name: Show the user each server gets
  hosts: all
  gather_facts: false
  remote_user: from-play
  tasks:
    - name: Write it into the run's artifacts
      ansible.builtin.copy:
        content: "{{ ansible_user | default('none') }} {{ ansible_ssh_user | default('none') }}\n"
        dest: "{{ mangest_artifacts_dir }}/{{ inventory_hostname }}.txt"
        mode: "0600"
      delegate_to: localhost
`})
	a.follow(t, `{"repository_id": 1, "path": "inventories/lab.ini", "environment_id": 1, "ssh_user": "deploy"}`)
	srvs := a.projectServers(t)
	run := started(t, a.start(t, runBody(1, "playbooks/show-user.yml", srvs["web-1"].ID)))
	if ended := a.wait(t, run.ID); ended.Status != "succeeded" {
		t.Fatalf("run %+v\n%s", ended, a.outputLog(t, run.ID))
	}
	overlay, err := os.ReadFile(filepath.Join(a.runs.Dir(run.ID), "overlay.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(overlay), "    'web-1':\n      ansible_user: !unsafe 'deploy'\n") ||
		strings.Contains(string(overlay), "web-2") || strings.Contains(string(overlay), "db-1") ||
		strings.Contains(string(overlay), "private_key") {
		t.Errorf("overlay:\n%s", overlay)
	}
	if b, err := os.ReadFile(filepath.Join(a.runs.ArtifactsDir(run.ID), "web-1.txt")); err != nil || string(b) != "deploy deploy\n" {
		t.Errorf("web-1 got the users %q (%v), want deploy for both", b, err)
	}
	settings, err := os.ReadFile(filepath.Join(a.runs.Dir(run.ID), "settings.json"))
	if err != nil || !strings.Contains(string(settings), `"ansible_ssh_user"`) || strings.Contains(string(settings), "web-") {
		t.Errorf("settings %s (%v)", settings, err)
	}
}

// Acceptance: an inventory with api_token=made-up-value-123 on a host and
// a playbook that prints it: the output holds ******** and not the value,
// and the value is in no file under the data folder that mangest wrote.
// The group_vars and host_vars beside the playbook are inventory variables
// of the run too.
func TestRunHidesInventorySecrets(t *testing.T) {
	const value = "made-up-value-123"
	values := []string{value, "made-up-playbook-group-456", "made-up-playbook-host-789"}
	a, logs := newFileRunsAPI(t, map[string]string{
		"inventories/secret.ini":        "[web]\nweb-1 api_token=" + value + "\n\n[all:vars]\nansible_connection=local\nansible_python_interpreter=auto_silent\n",
		"playbooks/group_vars/all.yml":  "service_token: " + values[1] + "\n",
		"playbooks/host_vars/web-1.yml": "db_password: " + values[2] + "\n",
		"playbooks/show-token.yml": `- name: Print the token
  hosts: all
  gather_facts: false
  tasks:
    - name: Print it
      ansible.builtin.debug:
        msg: "token is {{ api_token }}"
    - name: Print it as a variable
      ansible.builtin.debug:
        var: api_token
    - name: Print those beside the playbook
      ansible.builtin.debug:
        msg: "service is {{ service_token }}, database is {{ db_password }}"
`})
	a.follow(t, `{"repository_id": 1, "path": "inventories/secret.ini", "environment_id": 1}`)
	run := started(t, a.start(t, runBody(1, "playbooks/show-token.yml", a.projectServers(t)["web-1"].ID)))
	if ended := a.wait(t, run.ID); ended.Status != "succeeded" {
		t.Fatalf("run %+v\n%s", ended, a.outputLog(t, run.ID))
	}
	out := a.outputLog(t, run.ID)
	if !strings.Contains(out, `"msg": "token is ********"`) || !strings.Contains(out, `"api_token": "********"`) ||
		!strings.Contains(out, `"msg": "service is ********, database is ********"`) {
		t.Errorf("output.log does not show the values hidden:\n%s", out)
	}
	r := call(t, a.ts, "GET", fmt.Sprintf("/api/runs/%d/output", run.ID), "")
	if r.status != http.StatusOK || !bytes.Contains(r.body, []byte("token is ********")) ||
		!bytes.Contains(r.body, []byte("service is ********, database is ********")) {
		t.Errorf("output stream %d:\n%s", r.status, r.body)
	}
	for name, text := range map[string]string{"output.log": out, "output stream": string(r.body), "the API's log": logs.String(),
		"the run": string(call(t, a.ts, "GET", fmt.Sprintf("/api/runs/%d", run.ID), "").body)} {
		for _, v := range values {
			if strings.Contains(text, v) {
				t.Errorf("%s holds %s", name, v)
			}
		}
	}
	a.dataHoldsNone(t, values)
}

// dataHoldsNone fails t if a file under the data folder holds one of
// values. The connected repository's own copy holds them, as the
// repository does; nothing else may.
func (a *runsAPI) dataHoldsNone(t *testing.T, values []string) {
	t.Helper()
	checkout := a.repos.CheckoutDir(1)
	err := filepath.WalkDir(a.data, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		if p == checkout || strings.HasPrefix(p, checkout+string(filepath.Separator)) {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, v := range values {
			if bytes.Contains(b, []byte(v)) {
				t.Errorf("%s holds %s", p, v)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// With playbook_vars_root = all in the repository's ansible.cfg, a run
// also reads the group_vars and host_vars beside each play the playbook
// imports, and beside its roles: those values are hidden too. Found in
// review with a play imported from another folder.
func TestRunHidesImportedPlayVars(t *testing.T) {
	values := []string{"imported-group-value-1", "imported-host-value-2", "role-tasks-value-3"}
	a, logs := newFileRunsAPI(t, map[string]string{
		"ansible.cfg":            "[defaults]\nplaybook_vars_root = all\n",
		"inventories/secret.ini": "[web]\nweb-1\n\n[all:vars]\nansible_connection=local\nansible_python_interpreter=auto_silent\n",
		"playbooks/site.yml":     "- import_playbook: ../shared/show.yml\n",
		"shared/show.yml": `- name: Print the imported play's variables
  hosts: web
  gather_facts: false
  roles:
    - app
  tasks:
    - name: Print them
      ansible.builtin.debug:
        msg: "token {{ api_token }}, password {{ db_password }}"
`,
		"shared/group_vars/web.yml":           "api_token: " + values[0] + "\n",
		"shared/host_vars/web-1.yml":          "db_password: " + values[1] + "\n",
		"shared/roles/app/tasks/main.yml":     "- name: Print the role's\n  ansible.builtin.debug:\n    msg: \"role {{ role_secret }}\"\n",
		"shared/roles/app/group_vars/web.yml": "role_secret: " + values[2] + "\n",
	})
	a.follow(t, `{"repository_id": 1, "path": "inventories/secret.ini", "environment_id": 1}`)
	run := started(t, a.start(t, runBody(1, "playbooks/site.yml", a.projectServers(t)["web-1"].ID)))
	if ended := a.wait(t, run.ID); ended.Status != "succeeded" {
		t.Fatalf("run %+v\n%s", ended, a.outputLog(t, run.ID))
	}
	out := a.outputLog(t, run.ID)
	wants := []string{"token ********, password ********", "role ********"}
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Errorf("output.log does not show %s:\n%s", want, out)
		}
	}
	r := call(t, a.ts, "GET", fmt.Sprintf("/api/runs/%d/output", run.ID), "")
	if r.status != http.StatusOK || !bytes.Contains(r.body, []byte(wants[0])) || !bytes.Contains(r.body, []byte(wants[1])) {
		t.Errorf("output stream %d:\n%s", r.status, r.body)
	}
	for name, text := range map[string]string{"output.log": out, "output stream": string(r.body), "the API's log": logs.String()} {
		for _, v := range values {
			if strings.Contains(text, v) {
				t.Errorf("%s holds %s", name, v)
			}
		}
	}
	a.dataHoldsNone(t, values)
}

// A run from a followed file opens no encrypted file, even with the
// password the repository's ansible.cfg names: mangest cannot read such a
// file first, so could not hide its values. The run fails and prints
// none of it (a
// server whose variables are encrypted cannot be used yet).
func TestRunOpensNoEncryptedFile(t *testing.T) {
	needVault(t)
	const password, value = "made-up-password-for-a-test", "vaulted-value-123"
	encrypted := encryptText(t, password, "api_token: "+value+"\n")
	a, _ := newFileRunsAPI(t, map[string]string{
		"ansible.cfg":                     "[defaults]\nvault_password_file = vault-pass.txt\n",
		"vault-pass.txt":                  password + "\n",
		"inventories/secret.ini":          "[web]\nweb-1\n\n[all:vars]\nansible_connection=local\nansible_python_interpreter=auto_silent\n",
		"inventories/host_vars/web-1.yml": encrypted,
		"playbooks/show-vaulted.yml":      "- hosts: all\n  gather_facts: false\n  tasks:\n    - ansible.builtin.debug:\n        var: api_token\n",
	})
	a.follow(t, `{"repository_id": 1, "path": "inventories/secret.ini", "environment_id": 1}`)
	run := started(t, a.start(t, runBody(1, "playbooks/show-vaulted.yml", a.projectServers(t)["web-1"].ID)))
	ended := a.wait(t, run.ID)
	out := a.outputLog(t, run.ID)
	if ended.Status != "failed" || strings.Contains(out, value) {
		t.Errorf("run %s, want failed and no value:\n%s", ended.Status, out)
	}
	a.dataHoldsNone(t, []string{value})
}

// A link in the repository to a folder outside it could have Ansible read
// group_vars that mangest has not read, through a play imported by way of
// the link: the run is refused before Ansible starts, and says why.
func TestRunRefusesLinkOutsideTheRepository(t *testing.T) {
	const value = "outside-value-123"
	outside := t.TempDir()
	for name, text := range map[string]string{
		"group_vars/web.yml": "api_token: " + value + "\n",
		"show.yml":           "- hosts: web\n  gather_facts: false\n  tasks:\n    - ansible.builtin.debug:\n        var: api_token\n",
	} {
		p := filepath.Join(outside, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	a, _ := newFileRunsAPI(t, map[string]string{
		"ansible.cfg":        "[defaults]\nplaybook_vars_root = all\n",
		"playbooks/site.yml": "- import_playbook: ../shared/show.yml\n",
	})
	a.follow(t, `{"repository_id": 1, "path": "inventories/lab.ini", "environment_id": 1}`)
	if err := os.Symlink(outside, filepath.Join(a.source, "shared")); err != nil {
		t.Fatal(err)
	}
	if _, err := repotest.Run(a.source, "add", "--", "shared"); err != nil {
		t.Fatal(err)
	}
	a.commit(t, nil)
	// The run is recorded, failed, and the answer names it, as for any
	// run that could not be prepared.
	e := wantError(t, a.start(t, runBody(1, "playbooks/site.yml", a.projectServers(t)["web-1"].ID)), http.StatusInternalServerError, "internal_error")
	id, ok := e.Error.Details["run_id"].(float64)
	if !ok {
		t.Fatalf("details %v", e.Error.Details)
	}
	ended := a.wait(t, int64(id))
	if ended.Status != "failed" || !strings.HasPrefix(ended.Message, "Nothing ran:") || !strings.Contains(ended.Message, `"shared"`) {
		t.Errorf("run %s: %s", ended.Status, ended.Message)
	}
	if _, err := os.Stat(filepath.Join(a.runs.Dir(ended.ID), "output.log")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Ansible ran: output.log %v", err)
	}
	a.dataHoldsNone(t, []string{value})
}

// runHides runs playbook on web-1 of inventories/secret.ini and checks
// that it succeeds, that output.log and the output stream each hold every
// one of wants, and that none of values is in output.log, the stream, the
// API's log or a file under the data folder.
func runHides(t *testing.T, files map[string]string, playbook string, wants, values []string) {
	t.Helper()
	all := map[string]string{
		"inventories/secret.ini": "[web]\nweb-1\n\n[all:vars]\nansible_connection=local\nansible_python_interpreter=auto_silent\n",
	}
	for name, text := range files {
		all[name] = text
	}
	a, logs := newFileRunsAPI(t, all)
	a.follow(t, `{"repository_id": 1, "path": "inventories/secret.ini", "environment_id": 1}`)
	run := started(t, a.start(t, runBody(1, playbook, a.projectServers(t)["web-1"].ID)))
	if ended := a.wait(t, run.ID); ended.Status != "succeeded" {
		t.Fatalf("run %+v\n%s", ended, a.outputLog(t, run.ID))
	}
	out := a.outputLog(t, run.ID)
	r := call(t, a.ts, "GET", fmt.Sprintf("/api/runs/%d/output", run.ID), "")
	if r.status != http.StatusOK {
		t.Fatalf("output stream %d", r.status)
	}
	// The stream's lines, as the page shows them.
	var lines []string
	for _, l := range strings.Split(string(r.body), "\n") {
		data, ok := strings.CutPrefix(l, "data: ")
		if !ok || !strings.HasPrefix(data, `{"n":`) {
			continue
		}
		var e struct{ Text string }
		if err := json.Unmarshal([]byte(data), &e); err != nil {
			t.Fatalf("stream line %q: %v", l, err)
		}
		lines = append(lines, e.Text)
	}
	stream := strings.Join(lines, "\n")
	for name, text := range map[string]string{"output.log": out, "output stream": stream} {
		for _, want := range wants {
			if !strings.Contains(text, want) {
				t.Errorf("%s does not show %s:\n%s", name, want, text)
			}
		}
	}
	for name, text := range map[string]string{"output.log": out, "output stream": stream, "the stream as sent": string(r.body),
		"the API's log": logs.String()} {
		for _, v := range values {
			if strings.Contains(text, v) {
				t.Errorf("%s holds %s", name, v)
			}
		}
	}
	a.dataHoldsNone(t, values)
}

// The repository's ansible.cfg can have the run load group_vars and
// host_vars only when a task asks for them, or only with the inventory:
// their values are hidden all the same. Found in review with stage = task.
func TestRunHidesVarsOfEveryStage(t *testing.T) {
	for _, stage := range []string{"task", "inventory", "all"} {
		t.Run(stage, func(t *testing.T) {
			values := []string{"staged-group-value-1", "staged-host-value-2"}
			runHides(t, map[string]string{
				"ansible.cfg":                     "[vars_host_group_vars]\nstage = " + stage + "\n",
				"inventories/group_vars/web.yml":  "api_token: " + values[0] + "\n",
				"inventories/host_vars/web-1.yml": "db_password: " + values[1] + "\n",
				"playbooks/show.yml":              "- hosts: web\n  gather_facts: false\n  tasks:\n    - ansible.builtin.debug:\n        msg: \"token {{ api_token }}, password {{ db_password }}\"\n",
			}, "playbooks/show.yml", []string{"token ********, password ********"}, values)
		})
	}
}

// A group's folder of files is read to any depth, by the run and by the
// read of its secrets. Found in review with a file 34 folders down.
func TestRunHidesDeepVars(t *testing.T) {
	const value = "deep-down-value-123"
	runHides(t, map[string]string{
		"inventories/group_vars/web/" + strings.Repeat("d/", 40) + "token.yml": "api_token: " + value + "\n",
		"playbooks/show.yml": "- hosts: web\n  gather_facts: false\n  tasks:\n    - ansible.builtin.debug:\n        var: api_token\n",
	}, "playbooks/show.yml", []string{`"api_token": "********"`}, []string{value})
}

// Ansible opens group_vars and host_vars by name through the file
// system, so on a volume that folds case, as a Mac's does by default, a
// run reads Group_Vars, HOST_VARS and hoﬆ_vars ("ﬆ" folds to "st") as
// those folders, and their values are hidden. A volume that does not fold
// case finds none of them, and the run prints "unset". Found in review
// with Group_Vars.
func TestRunHidesVarsFoldersOfAnyCase(t *testing.T) {
	values := []string{"mixed-case-value-1", "upper-case-value-2", "folded-value-3"}
	// shown is what the run prints for a value in folder, which Ansible
	// opens as name: the run's copy is on the volume of t.TempDir.
	shown := func(folder, name string) string {
		d := t.TempDir()
		if err := os.Mkdir(filepath.Join(d, folder), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(d, name)); err != nil {
			return "unset"
		}
		return "********"
	}
	want := fmt.Sprintf("token %s, password %s, secret %s",
		shown("Group_Vars", "group_vars"), shown("HOST_VARS", "host_vars"), shown("hoﬆ_vars", "host_vars"))
	t.Logf("want %q", want)
	runHides(t, map[string]string{
		"playbooks/Group_Vars/web.yml":    "api_token: " + values[0] + "\n",
		"inventories/HOST_VARS/web-1.yml": "db_password: " + values[1] + "\n",
		"playbooks/hoﬆ_vars/web-1.yml":    "app_secret: " + values[2] + "\n",
		"playbooks/show.yml": "- hosts: web\n  gather_facts: false\n  tasks:\n    - ansible.builtin.debug:\n" +
			"        msg: \"token {{ api_token | default('unset') }}, password {{ db_password | default('unset') }}, secret {{ app_secret | default('unset') }}\"\n",
	}, "playbooks/show.yml", []string{want}, values)
}

// The repository's ansible.cfg may ask for results as YAML, which folds a
// long value across lines; a run prints them as JSON. A value with both a
// quote and a non-ASCII character is printed with the quote escaped and
// the rest as it is.
func TestRunHidesValuesInAnyResultFormat(t *testing.T) {
	long := "correct horse battery staple, and enough more words that the value is longer than a line of YAML"
	odd := `pä"ss-wörd-123`
	runHides(t, map[string]string{
		"ansible.cfg":                    "[defaults]\ncallback_result_format = yaml\n",
		"inventories/group_vars/web.yml": "db_password: '" + long + "'\napi_token: '" + odd + "'\n",
		"playbooks/show.yml": "- hosts: web\n  gather_facts: false\n  tasks:\n" +
			"    - ansible.builtin.debug:\n        var: db_password\n" +
			"    - ansible.builtin.debug:\n        var: api_token\n",
	}, "playbooks/show.yml", []string{`"db_password": "********"`, `"api_token": "********"`},
		[]string{long, odd, `pä\"ss-wörd-123`, "correct horse", "line of YAML", "ss-wörd-123"})
}

// needVault skips t when ansible-vault is not installed.
func needVault(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("ansible-vault"); err != nil {
		t.Skip("ansible-vault is not installed")
	}
}

// encryptText returns plain encrypted with ansible-vault and password.
func encryptText(t *testing.T, password, plain string) string {
	t.Helper()
	work := t.TempDir()
	pass := filepath.Join(work, "password")
	if err := os.WriteFile(pass, []byte(password+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("ansible-vault", "encrypt", "--vault-password-file", pass, "--output", "-", "-")
	cmd.Dir = work
	cmd.Stdin = strings.NewReader(plain)
	cmd.Env = append(os.Environ(), "ANSIBLE_VAULT_IDENTITY_LIST=", "ANSIBLE_VAULT_PASSWORD_FILE=")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("ansible-vault: %v", err)
	}
	return string(out)
}

// Acceptance: the start order of docs/api-slice-2.md, "Start a run", with
// the four new refusals, and confirm_protected: not needed for a dry run,
// and recorded when given. The run's sync reads the followed file again.
func TestRunStartOrderFromFile(t *testing.T) {
	a, _ := newFileRunsAPI(t, map[string]string{"playbooks/wait.yml": runFiles["playbooks/wait.yml"]})
	a.follow(t, `{"repository_id": 1, "path": "inventories/lab.ini", "environment_id": 1}`)
	if s := decodeServer(t, call(t, a.ts, "POST", "/api/servers", `{"name": "this-machine", "connection": "local"}`), http.StatusCreated); s.Name != "this-machine" {
		t.Fatalf("server %+v", s)
	}
	if r := decodeRepo(t, call(t, a.ts, "POST", "/api/repositories", connectBody("other", a.source)), http.StatusCreated); r.ID != 2 {
		t.Fatalf("repository %+v", r)
	}
	srvs := a.projectServers(t)
	web1, web2, db1, hand := srvs["web-1"].ID, srvs["web-2"].ID, srvs["db-1"].ID, srvs["this-machine"].ID

	// web-2 leaves the file. The run's own sync reads the file again.
	lab, err := os.ReadFile(filepath.Join(a.source, "inventories", "lab.ini"))
	if err != nil {
		t.Fatal(err)
	}
	a.commit(t, map[string]string{"inventories/lab.ini": strings.Replace(string(lab), "web-2\n", "", 1)})
	const ping = "playbooks/ping.yml"
	wantError(t, a.start(t, runBody(1, ping, 99, web2)), http.StatusNotFound, "server_not_found")
	wantError(t, a.start(t, runBody(1, "playbooks/none.yml", web2, hand)), http.StatusUnprocessableEntity, "playbook_not_found")
	e := wantError(t, a.start(t, runBody(1, ping, web1, web2, hand)), http.StatusUnprocessableEntity, "server_not_in_inventory")
	if got, _ := json.Marshal(e.Error.Details["servers"]); string(got) != fmt.Sprintf(`[{"id":%d,"name":"web-2"}]`, web2) {
		t.Errorf("details.servers %s", got)
	}
	wantError(t, a.start(t, runBody(1, ping, web1, hand)), http.StatusUnprocessableEntity, "mixed_servers")
	wantError(t, a.start(t, runBody(2, ping, web1, hand)), http.StatusUnprocessableEntity, "mixed_servers")
	// docs/api-slice-3.md, "Inventory from another repository": the file
	// may be in any repository of the project.
	other := started(t, a.start(t, runBody(2, ping, web1, db1)))
	if ended := a.wait(t, other.ID); ended.Status != "succeeded" || ended.InventoryRepositoryID == nil || *ended.InventoryRepositoryID != 1 {
		t.Errorf("run with the inventory of repository 1: %+v", ended)
	}

	// A protected environment.
	decodeStrict(t, call(t, a.ts, "PATCH", "/api/projects/1/environments/1", `{"protected": true}`), http.StatusOK, &map[string]any{})
	wantError(t, a.start(t, runBody(2, ping, web1)), http.StatusUnprocessableEntity, "confirmation_needed")
	e = wantError(t, a.start(t, runBody(1, ping, web1, db1)), http.StatusUnprocessableEntity, "confirmation_needed")
	if got, _ := json.Marshal(e.Error.Details["environments"]); string(got) != `["default"]` {
		t.Errorf("details.environments %s", got)
	}
	wantError(t, a.start(t, runBody(1, ping, hand)), http.StatusUnprocessableEntity, "confirmation_needed")
	wantError(t, a.start(t, fmt.Sprintf(`{"repository_id": 1, "playbook": %q, "server_ids": [%d], "confirm_protected": null}`, ping, web1)),
		http.StatusUnprocessableEntity, "validation_error")
	dry := started(t, a.start(t, fmt.Sprintf(`{"repository_id": 1, "playbook": %q, "server_ids": [%d], "dry_run": true}`, ping, web1)))
	if ended := a.wait(t, dry.ID); ended.Status != "succeeded" || ended.ConfirmedProtected {
		t.Errorf("dry run %+v", ended)
	}
	confirmed := started(t, a.start(t, fmt.Sprintf(`{"repository_id": 1, "playbook": %q, "server_ids": [%d], "confirm_protected": true}`, ping, web1)))
	if ended := a.wait(t, confirmed.ID); ended.Status != "succeeded" || !ended.ConfirmedProtected || ended.InventoryPath != "inventories/lab.ini" {
		t.Errorf("confirmed run %+v", ended)
	}
	// The confirmation is asked for before a busy server is.
	waiting := started(t, a.start(t, fmt.Sprintf(`{"repository_id": 1, "playbook": "playbooks/wait.yml", "server_ids": [%d], "arguments": {"release": %q}, "confirm_protected": true}`,
		web1, a.release)))
	wantError(t, a.start(t, runBody(1, ping, web1)), http.StatusUnprocessableEntity, "confirmation_needed")
	wantError(t, a.start(t, fmt.Sprintf(`{"repository_id": 1, "playbook": %q, "server_ids": [%d], "confirm_protected": true}`, ping, web1)),
		http.StatusConflict, "server_busy")
	a.letRunsEnd(t)
	if ended := a.wait(t, waiting.ID); ended.Status != "succeeded" {
		t.Errorf("waiting run %+v\n%s", ended, a.outputLog(t, waiting.ID))
	}
}
