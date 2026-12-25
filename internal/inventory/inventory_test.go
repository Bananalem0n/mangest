package inventory

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"mangest/internal/ansible"
	"mangest/internal/ansible/ansibletest"
	"mangest/internal/repos"
	"mangest/internal/repos/repotest"
	"mangest/internal/servers"
	"mangest/internal/store"
)

// TestMain keeps git off the user's settings and credentials, and every
// test off SSH: see repotest.IsolateGit and ansibletest.Main.
func TestMain(m *testing.M) {
	if err := repotest.IsolateGit(); err != nil {
		panic(err)
	}
	os.Exit(ansibletest.Main(m))
}

func needAnsible(t *testing.T, tools ...string) {
	t.Helper()
	for _, tool := range append([]string{"ansible-inventory"}, tools...) {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s is not on PATH. mangest needs Ansible, and this test runs it against this machine", tool)
		}
	}
}

// file is a file of a test repository: text, a program, or a link.
type file struct {
	text string
	exec bool
	link string
}

type fixture struct {
	svc     *Service
	db      *sql.DB
	data    string
	repo    int64
	src     string
	repos   *repos.Service
	servers *servers.Service
}

// newFixture commits files to a new git repository, connects mangest to
// it in project 1 and returns a Service reading it.
func newFixture(t *testing.T, files map[string]file) fixture {
	t.Helper()
	src := filepath.Join(t.TempDir(), "source")
	for name, f := range files {
		p := filepath.Join(src, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		var err error
		switch {
		case f.link != "":
			err = os.Symlink(f.link, p)
		case f.exec:
			err = os.WriteFile(p, []byte(f.text), 0o755)
		default:
			err = os.WriteFile(p, []byte(f.text), 0o644)
		}
		if err != nil {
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
	st, err := store.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	rps, err := repos.New(st.DB(), repos.Config{DataDir: data})
	if err != nil {
		t.Fatal(err)
	}
	repo, err := rps.Connect(context.Background(), 1, repos.Input{Name: repos.Some("ops"), URL: repos.Some(src)})
	if err != nil {
		t.Fatal(err)
	}
	srvs, err := servers.New(st.DB(), servers.Config{KnownHostsFile: filepath.Join(data, "known_hosts"), Files: rps})
	if err != nil {
		t.Fatal(err)
	}
	// No connection test is left running when the test ends, before the
	// database closes and the folders go.
	t.Cleanup(func() {
		if err := srvs.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	svc, err := New(st.DB(), Config{Source: rps, Servers: srvs, Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return fixture{svc: svc, db: st.DB(), data: data, repo: repo.ID, src: src, repos: rps, servers: srvs}
}

func (f fixture) preview(t *testing.T, path string) (Preview, error) {
	t.Helper()
	return f.svc.Preview(context.Background(), 1, f.repo, path)
}

func sampleLab(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "examples", "sample-repo-2", "inventories", "lab.ini"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func names[T any](list []T, name func(T) string) []string {
	out := []string{}
	for _, v := range list {
		out = append(out, name(v))
	}
	return out
}

func hostNames(p Preview) []string { return names(p.Hosts, func(h Host) string { return h.Name }) }

func unreadableErr(t *testing.T, err error) *UnreadableError {
	t.Helper()
	var ue *UnreadableError
	if !errors.As(err, &ue) {
		t.Fatalf("error %v (%T), want an *UnreadableError", err, err)
	}
	return ue
}

func noFile(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s exists (%v): something in the repository ran", path, err)
	}
}

// Acceptance: examples/sample-repo-2/inventories/lab.ini gives three
// hosts, web-1 with the groups lab and web.
func TestPreviewSampleFile(t *testing.T) {
	needAnsible(t)
	f := newFixture(t, map[string]file{"inventories/lab.ini": {text: sampleLab(t)}})
	p, err := f.preview(t, "inventories/lab.ini")
	if err != nil {
		t.Fatal(err)
	}
	want := Preview{Path: "inventories/lab.ini", Skipped: []Skipped{}, Hosts: []Host{
		{Name: "db-1", Address: "db-1", SSHPort: 22, Connection: "local", Groups: []string{"db", "lab"}},
		{Name: "web-1", Address: "web-1", SSHPort: 22, Connection: "local", Groups: []string{"lab", "web"}},
		{Name: "web-2", Address: "web-2", SSHPort: 22, Connection: "local", Groups: []string{"lab", "web"}},
	}}
	got, _ := json.Marshal(p)
	wantJSON, _ := json.Marshal(want)
	if !bytes.Equal(got, wantJSON) {
		t.Errorf("preview\n %s\nwant\n %s", got, wantJSON)
	}
}

// Acceptance: a path that is not one of the scan's inventories, and one
// with "..", are inventory_not_found.
func TestPreviewPathNotAnInventory(t *testing.T) {
	needAnsible(t)
	f := newFixture(t, map[string]file{
		"inventories/lab.ini": {text: sampleLab(t)},
		"playbooks/site.yml":  {text: "- hosts: all\n  tasks: []\n"},
		"README.md":           {text: "web-1\n"},
	})
	for _, path := range []string{
		"", ".", "README.md", "playbooks/site.yml", "inventories/none.ini", "inventories",
		"../inventories/lab.ini", "inventories/../inventories/lab.ini", "inventories/./lab.ini",
		"/inventories/lab.ini", f.data + "/inventories/lab.ini", "inventories/lab.ini/", "inventories//lab.ini",
	} {
		if _, err := f.preview(t, path); !errors.Is(err, ErrNotFound) {
			t.Errorf("%q: %v, want ErrNotFound", path, err)
		}
	}
}

// Acceptance: the value of ansible_password is not in the preview's
// answer, the database or an error. Nor is any other value of a file
// Ansible refuses, however short, though Ansible quotes the line.
func TestPreviewKeepsSecretsOut(t *testing.T) {
	needAnsible(t)
	const secret = "s3cret-0f3c9a-made-up"
	// Made up. Short, so no rule about length lets them through.
	const short, other = "k8Pq", "m2Rj"
	f := newFixture(t, map[string]file{
		"inventories/good.ini": {text: "[web]\nweb-1 ansible_host=192.0.2.10 ansible_password=" + secret + " ansible_become_password=" + secret + "\n"},
		"inventories/bad.ini":  {text: "[web]\nweb-1 ansible_password=\"" + short + " dummy_note=" + other + " " + secret + "\n"},
	})
	p, err := f.preview(t, "inventories/good.ini")
	if err != nil {
		t.Fatal(err)
	}
	answer, _ := json.Marshal(p)
	if strings.Contains(string(answer), secret) || !strings.Contains(string(answer), `"address":"192.0.2.10"`) {
		t.Errorf("preview %s", answer)
	}

	_, err = f.preview(t, "inventories/bad.ini")
	ue := unreadableErr(t, err)
	if !strings.Contains(ue.Output, "Error parsing host definition '…': …") {
		t.Errorf("no Ansible text for a file Ansible refused: %q", ue.Output)
	}
	for _, s := range []string{secret, short, other} {
		if strings.Contains(ue.Message+ue.Output+err.Error(), s) {
			t.Errorf("%q is in the error: %q / %q", s, ue.Message, ue.Output)
		}
	}

	for _, name := range []string{store.FileName, store.FileName + "-wal", store.FileName + "-shm"} {
		b, err := os.ReadFile(filepath.Join(f.data, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range []string{secret, short, other} {
			if bytes.Contains(b, []byte(s)) {
				t.Errorf("%q is in %s", s, name)
			}
		}
	}
}

// Acceptance: a host whose ansible_host is a template is skipped, and the
// marker its lookup would create does not exist afterwards.
func TestPreviewSkipsTemplatesAndRunsNothing(t *testing.T) {
	needAnsible(t)
	marker := filepath.Join(t.TempDir(), "lookup-ran")
	f := newFixture(t, map[string]file{
		"inventories/lab.ini": {text: "[web]\nweb-1 ansible_host=\"{{ lookup('pipe', 'touch " + marker + "') }}\"\nweb-2 ansible_host=192.0.2.11\n"},
	})
	p, err := f.preview(t, "inventories/lab.ini")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(hostNames(p), []string{"web-2"}) {
		t.Errorf("hosts %v, want web-2", hostNames(p))
	}
	want := []Skipped{{Name: "web-1", Reason: "Its address is worked out when a playbook runs, so mangest cannot know it."}}
	if !slices.Equal(p.Skipped, want) {
		t.Errorf("skipped %v, want %v", p.Skipped, want)
	}
	noFile(t, marker)
}

// Acceptance: an executable script as the file is inventory_unreadable,
// and the marker it would create does not exist afterwards. A script is
// refused even when its lines read as INI, which Ansible's INI reader
// would take for hosts; Ansible is not asked to read it.
func TestPreviewRefusesAScript(t *testing.T) {
	needAnsible(t)
	marker := filepath.Join(t.TempDir(), "script-ran")
	f := newFixture(t, map[string]file{
		"inventories/dynamic.sh":  {exec: true, text: "#!/bin/sh\ntouch " + marker + "\necho '{\"web\": {\"hosts\": [\"web-1\"]}, \"_meta\": {\"hostvars\": {}}}'\n"},
		"inventories/noop.sh":     {exec: true, text: "#!/bin/sh\ntrue\n"},
		"inventories/hosts":       {exec: true, text: "[web]\nweb-1\n"},
		"inventories/shebang.ini": {text: "#!/bin/sh\n[web]\nweb-1\n"},
		"inventories/lab.ini":     {text: "[web]\nweb-1\n"},
		"inventories/aws.yml":     {text: "plugin: ansible.builtin.constructed\n"},
	})
	for _, path := range []string{"inventories/dynamic.sh", "inventories/noop.sh", "inventories/hosts", "inventories/shebang.ini"} {
		p, err := f.preview(t, path)
		ue := unreadableErr(t, err)
		if ue.Output != "" || !strings.Contains(ue.Message, path+" is a script") || p.Hosts != nil {
			t.Errorf("%s: %+v, %+v; want a script refused with no Ansible text", path, ue, p)
		}
	}
	_, err := f.preview(t, "inventories/aws.yml")
	ue := unreadableErr(t, err)
	if ue.Output == "" || !strings.Contains(ue.Message, "inventories/aws.yml") {
		t.Errorf("aws.yml: %+v", ue)
	}
	if strings.Contains(ue.Output, f.data) || strings.Contains(ue.Output, "mangest-read-") {
		t.Errorf("aws.yml: Ansible's text names mangest's folders: %s", ue.Output)
	}
	p, err := f.preview(t, "inventories/lab.ini")
	if err != nil || len(p.Hosts) != 1 || p.Hosts[0].Name != "web-1" {
		t.Errorf("lab.ini: %+v, %v; want web-1", p, err)
	}
	noFile(t, marker)
}

// Acceptance: a file beside an encrypted group_vars file is read. The
// vault is made with ansible-vault and a made-up password.
func TestPreviewBesideEncryptedGroupVars(t *testing.T) {
	needAnsible(t, "ansible-vault")
	work := t.TempDir()
	password := filepath.Join(work, "password")
	plain := filepath.Join(work, "plain.yml")
	encrypted := filepath.Join(work, "web.yml")
	if err := os.WriteFile(password, []byte("made-up-password-for-a-test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plain, []byte("db_password: also-made-up\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("ansible-vault", "encrypt", "--vault-password-file", password, "--output", encrypted, plain)
	cmd.Dir = work
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ansible-vault: %v: %s", err, out)
	}
	vault, err := os.ReadFile(encrypted)
	if err != nil || !bytes.HasPrefix(vault, []byte("$ANSIBLE_VAULT;")) {
		t.Fatalf("not encrypted: %v %.40s", err, vault)
	}
	f := newFixture(t, map[string]file{
		"inventories/lab.ini":            {text: sampleLab(t)},
		"inventories/group_vars/web.yml": {text: string(vault)},
	})
	p, err := f.preview(t, "inventories/lab.ini")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(hostNames(p), []string{"db-1", "web-1", "web-2"}) {
		t.Errorf("hosts %v", hostNames(p))
	}
}

// Acceptance: db-[1:3] gives three hosts, and a file with 2001 hosts is
// inventory_unreadable.
func TestPreviewRangesAndHostLimit(t *testing.T) {
	needAnsible(t)
	f := newFixture(t, map[string]file{
		"inventories/range.ini": {text: "[db]\ndb-[1:3] ansible_port=2222 ansible_user=deploy\n"},
		"inventories/big.ini":   {text: "[web]\nweb-[1:2001]\n"},
	})
	p, err := f.preview(t, "inventories/range.ini")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(hostNames(p), []string{"db-1", "db-2", "db-3"}) {
		t.Errorf("hosts %v, want db-1 to db-3", hostNames(p))
	}
	if h := p.Hosts[1]; h.Address != "db-2" || h.SSHPort != 2222 || h.SSHUser != "deploy" || h.Connection != "ssh" || !slices.Equal(h.Groups, []string{"db"}) {
		t.Errorf("db-2 is %+v", h)
	}
	_, err = f.preview(t, "inventories/big.ini")
	ue := unreadableErr(t, err)
	if !strings.Contains(ue.Message, "2001") || ue.Output != "" {
		t.Errorf("%+v", ue)
	}
}

// A link that leads outside the repository is not read, even when its
// target is an inventory; the scan does not list it.
func TestPreviewLinkOutside(t *testing.T) {
	needAnsible(t)
	outside := filepath.Join(t.TempDir(), "hosts.ini")
	if err := os.WriteFile(outside, []byte("web-1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, map[string]file{
		"inventories/lab.ini":  {text: sampleLab(t)},
		"inventories/out.ini":  {link: outside},
		"inventories/same.ini": {link: "lab.ini"},
	})
	if _, err := f.preview(t, "inventories/out.ini"); !errors.Is(err, ErrNotFound) {
		t.Errorf("link outside: %v, want ErrNotFound", err)
	}
	p, err := f.preview(t, "inventories/same.ini")
	if err != nil || len(p.Hosts) != 3 {
		t.Errorf("link inside: %v, %v", p, err)
	}
}

// The repository's ansible.cfg applies, as for a run, but a link that
// leads outside the repository is not used.
func TestPreviewUsesTheRepositoryConfig(t *testing.T) {
	needAnsible(t)
	files := map[string]file{
		"inventories/hosts.inv": {text: "all:\n  hosts:\n    yaml-1:\n"},
		"ansible.cfg":           {text: "[inventory_plugin_yaml]\nyaml_valid_extensions = .inv\n"},
	}
	p, err := newFixture(t, files).preview(t, "inventories/hosts.inv")
	if err != nil || !slices.Equal(hostNames(p), []string{"yaml-1"}) {
		t.Errorf("with ansible.cfg: %v, %v; want yaml-1", p, err)
	}

	outside := filepath.Join(t.TempDir(), "ansible.cfg")
	if err := os.WriteFile(outside, []byte(files["ansible.cfg"].text), 0o644); err != nil {
		t.Fatal(err)
	}
	files["ansible.cfg"] = file{link: outside}
	_, err = newFixture(t, files).preview(t, "inventories/hosts.inv")
	if ue := unreadableErr(t, err); !strings.Contains(ue.Message, "ansible.cfg") {
		t.Errorf("%+v", ue)
	}
}

// A server added by hand, or from another file, takes its name; one from
// this same file does not.
func TestPreviewSkipsNamesTaken(t *testing.T) {
	needAnsible(t)
	f := newFixture(t, map[string]file{
		"inventories/lab.ini":   {text: sampleLab(t)},
		"inventories/other.ini": {text: "db-1\n"},
	})
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := f.db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	const now = "2026-12-06T02:15:04Z"
	exec(`INSERT INTO inventory_sources (id, project_id, repository_id, path, environment_id, created_by, created_at)
		VALUES (1, 1, ?, 'inventories/lab.ini', 1, 1, ?), (2, 1, ?, 'inventories/other.ini', 1, 1, ?)`, f.repo, now, f.repo, now)
	exec(`INSERT INTO servers (project_id, environment_id, name, origin, inventory_source_id, connection, test_json, created_at) VALUES
		(1, 1, 'web-1', 'manual', NULL, 'local', '{}', ?),
		(1, 1, 'web-2', 'inventory', 1, 'local', '{}', ?),
		(1, 1, 'db-1', 'inventory', 2, 'local', '{}', ?)`, now, now, now)

	p, err := f.preview(t, "inventories/lab.ini")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(hostNames(p), []string{"web-2"}) {
		t.Errorf("hosts %v, want web-2", hostNames(p))
	}
	if got := names(p.Skipped, func(s Skipped) string { return s.Name }); !slices.Equal(got, []string{"db-1", "web-1"}) {
		t.Errorf("skipped %v, want db-1 and web-1", p.Skipped)
	}
	// Another project's servers take no name.
	p, err = f.svc.Preview(context.Background(), 2, f.repo, "inventories/lab.ini")
	if err != nil || len(p.Hosts) != 3 {
		t.Errorf("project 2: %v, %v", p, err)
	}
}

func TestPreviewTimeout(t *testing.T) {
	ansibletest.StandIn(t, "ansible-inventory", "#!/bin/sh\nexec sleep 60\n")
	f := newFixture(t, map[string]file{"inventories/lab.ini": {text: "web-1\n"}})
	f.svc.timeout = 2 * time.Second
	_, err := f.preview(t, "inventories/lab.ini")
	if ue := unreadableErr(t, err); !strings.Contains(ue.Message, "took longer than 2s") {
		t.Errorf("%+v", ue)
	}
}

func TestPreviewAnsibleMissing(t *testing.T) {
	f := newFixture(t, map[string]file{"inventories/lab.ini": {text: "web-1\n"}})
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(git))
	if _, err := exec.LookPath("ansible-inventory"); err == nil {
		t.Skip("ansible-inventory is beside git")
	}
	if _, err := f.preview(t, "inventories/lab.ini"); !errors.Is(err, ansible.ErrInventoryNotInstalled) {
		t.Errorf("%v, want ErrInventoryNotInstalled", err)
	}
}
