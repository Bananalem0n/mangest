package repos

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"mangest/internal/repos/repotest"
)

// writeTree makes a folder holding files, keyed by slash path, and returns
// its path.
func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func symlink(t *testing.T, dir, name, target string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, p); err != nil {
		t.Fatal(err)
	}
}

func scanOf(t *testing.T, dir string) Scan {
	t.Helper()
	sc, err := scanTree(context.Background(), dir)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	return sc
}

func wantEqual(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		g, _ := json.Marshal(got)
		w, _ := json.Marshal(want)
		t.Errorf("%s:\n got %s\nwant %s", what, g, w)
	}
}

func unreadablePaths(sc Scan) []string {
	paths := []string{}
	for _, u := range sc.Unreadable {
		paths = append(paths, u.Path)
	}
	return paths
}

// Acceptance: a scan of examples/sample-repo lists its three playbooks with
// their hosts values and no findings. The JSON is compared whole, so an
// empty list encoded as null fails too.
func TestScanSampleRepo(t *testing.T) {
	sc := scanOf(t, filepath.Join("..", "..", "examples", "sample-repo"))
	got, err := json.Marshal(sc)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"commit":"","playbooks":[` +
		`{"path":"playbooks/fetch-file.yml","plays":[{"name":"Fetch a file","hosts":"all"}]},` +
		`{"path":"playbooks/ping.yml","plays":[{"name":"Check that servers answer","hosts":"all"}]},` +
		`{"path":"playbooks/web-only.yml","plays":[{"name":"Check the web servers","hosts":"web"}]}],` +
		`"inventories":[],"roles":[],"group_vars":[],"host_vars":[],"config":null,` +
		`"requirements":[],"findings":[],"unreadable":[]}`
	if string(got) != want {
		t.Errorf("scan of the sample repository:\n got %s\nwant %s", got, want)
	}
}

// Acceptance: a task file inside roles/x/tasks/ is not listed as a
// playbook, even when it looks like one. The rest is the playbook rule.
func TestScanPlaybooks(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"site.yml": "- import_playbook: playbooks/web.yml\n" +
			"- ansible.builtin.import_playbook: playbooks/db.yaml\n",
		"playbooks/web.yml": "- name: Web\n  hosts: [web, edge]\n  tasks: []\n" +
			"- hosts: \"{{ target }}\"\n",
		"playbooks/db.yaml":     "---\n- name: Db\n  hosts: db\n",
		"playbooks/numbers.yml": "- hosts: 1.5\n  name: 42\n",
		"playbooks/nobody.yml":  "- name: No hosts yet\n  hosts:\n",
		// Not playbooks.
		"playbooks/mixed.yml":     "- hosts: all\n- name: not a play\n  ansible.builtin.debug: {}\n",
		"playbooks/mapping.yml":   "hosts: all\n",
		"playbooks/empty.yml":     "[]\n",
		"playbooks/comment.yml":   "# nothing yet\n",
		"playbooks/two-docs.yml":  "- hosts: a\n---\n- hosts: b\n",
		"playbooks/notes.txt":     "- hosts: all\n",
		"roles/x/tasks/main.yml":  "- name: Ping\n  ansible.builtin.ping:\n",
		"roles/x/tasks/play.yml":  "- hosts: all\n",
		"roles/site.yml":          "- hosts: all\n",
		"group_vars/all.yml":      "- hosts: all\n",
		"host_vars/web-1.yml":     "- hosts: all\n",
		".git/hooks/playbook.yml": "- hosts: all\n",
	})
	sc := scanOf(t, dir)
	wantEqual(t, "playbooks", sc.Playbooks, []Playbook{
		{Path: "playbooks/db.yaml", Plays: []Play{{Name: "Db", Hosts: "db"}}},
		{Path: "playbooks/nobody.yml", Plays: []Play{{Name: "No hosts yet", Hosts: ""}}},
		{Path: "playbooks/numbers.yml", Plays: []Play{{Name: "42", Hosts: "1.5"}}},
		{Path: "playbooks/web.yml", Plays: []Play{{Name: "Web", Hosts: "web,edge"}, {Name: "", Hosts: "{{ target }}"}}},
		{Path: "site.yml", Plays: []Play{{Name: "playbooks/web.yml", Hosts: ""}, {Name: "playbooks/db.yaml", Hosts: ""}}},
	})
	wantEqual(t, "findings", sc.Findings, []Finding{})
	wantEqual(t, "unreadable", sc.Unreadable, []Unreadable{})
}

func TestScanInventories(t *testing.T) {
	files := map[string]string{
		"hosts":                        "web-1\n",
		"inventory.ini":                "[web]\nweb-1\n",
		"inventory/prod.yml":           "all: {}\n",
		"inventories/staging":          "web-1\n",
		"inventories/prod/hosts":       "web-1\n",
		"inventories/prod/extra.ini":   "web-1\n",
		"inventory/group_vars/all.yml": "a: 1\n",
		"hostsfile":                    "web-1\n",
	}
	for _, name := range []string{"hosts", "hosts.ini", "hosts.yml", "hosts.yaml",
		"inventory", "inventory.ini", "inventory.yml", "inventory.yaml"} {
		files["deploy/"+name] = "all: {}\n"
		if strings.HasSuffix(name, ".ini") {
			// Ansible reads a .ini file only as INI.
			files["deploy/"+name] = "[all]\nweb-1\n"
		}
	}
	sc := scanOf(t, writeTree(t, files))
	wantEqual(t, "inventories", sc.Inventories, []string{
		"deploy/hosts", "deploy/hosts.ini", "deploy/hosts.yaml", "deploy/hosts.yml",
		"deploy/inventory", "deploy/inventory.ini", "deploy/inventory.yaml", "deploy/inventory.yml",
		"hosts", "inventories/prod/hosts", "inventories/staging", "inventory.ini", "inventory/prod.yml",
	})
	wantEqual(t, "unreadable", sc.Unreadable, []Unreadable{})
}

func TestScanRoles(t *testing.T) {
	sc := scanOf(t, writeTree(t, map[string]string{
		"roles/common/tasks/main.yml":           "- ansible.builtin.ping:\n",
		"roles/meta-only/meta/main.yml":         "dependencies: []\n",
		"roles/defaults-only/defaults/main.yml": "a: 1\n",
		"roles/files-only/files/x.txt":          "x\n",
		"roles/README.md":                       "roles\n",
		"playbooks/roles/web/tasks/main.yml":    "- ansible.builtin.ping:\n",
		"other/common/tasks/main.yml":           "- ansible.builtin.ping:\n",
	}))
	wantEqual(t, "roles", sc.Roles, []Role{
		{Name: "web", Path: "playbooks/roles/web"},
		{Name: "common", Path: "roles/common"},
		{Name: "defaults-only", Path: "roles/defaults-only"},
		{Name: "meta-only", Path: "roles/meta-only"},
	})
}

func TestScanVariablesFolders(t *testing.T) {
	sc := scanOf(t, writeTree(t, map[string]string{
		"group_vars/all.yml":                   "a: 1\n",
		"group_vars/prod/main.yml":             "a: 2\n",
		"inventories/prod/group_vars/db":       "a: 3\n",
		"host_vars/web-1.yml":                  "a: 4\n",
		"inventories/prod/host_vars/db-1.json": "{\"a\": 5}\n",
		"vars/common.yml":                      "a: 6\n",
	}))
	wantEqual(t, "group_vars", sc.GroupVars, []string{
		"group_vars/all.yml", "group_vars/prod/main.yml", "inventories/prod/group_vars/db",
	})
	wantEqual(t, "host_vars", sc.HostVars, []string{
		"host_vars/web-1.yml", "inventories/prod/host_vars/db-1.json",
	})
}

func TestScanConfig(t *testing.T) {
	sc := scanOf(t, writeTree(t, map[string]string{"ansible.cfg": "[defaults]\n"}))
	if sc.Config == nil || *sc.Config != "ansible.cfg" {
		t.Errorf("config %v, want ansible.cfg", sc.Config)
	}
	sc = scanOf(t, writeTree(t, map[string]string{"playbooks/ansible.cfg": "[defaults]\n"}))
	if sc.Config != nil {
		t.Errorf("config %q, want none: only the repository root counts", *sc.Config)
	}
}

func TestScanRequirements(t *testing.T) {
	sc := scanOf(t, writeTree(t, map[string]string{
		"requirements.yml":              "collections:\n  - community.general\n",
		"requirements.yaml":             "roles:\n  - name: geerlingguy.nginx\n",
		"roles/requirements.yml":        "- src: geerlingguy.nginx\n",
		"collections/requirements.yaml": "roles:\n  - name: x\ncollections:\n  - y.z\n",
		"collections/requirements.yml":  "# filled in later\n",
		"playbooks/requirements.yml":    "- src: x\n",
	}))
	wantEqual(t, "requirements", sc.Requirements, []Requirements{
		{Path: "collections/requirements.yaml", Kind: "mixed"},
		{Path: "collections/requirements.yml", Kind: "collections"},
		{Path: "requirements.yaml", Kind: "roles"},
		{Path: "requirements.yml", Kind: "collections"},
		{Path: "roles/requirements.yml", Kind: "roles"},
	})
}

// Acceptance: each finding kind is raised by a fixture that has it and not
// by one that lacks it.
func TestScanFindings(t *testing.T) {
	for _, c := range []struct {
		name, kind, path string
		has, lacks       string
	}{
		{"vault-encrypted vars file", FindingVault, "group_vars/prod/vault.yml",
			"$ANSIBLE_VAULT;1.1;AES256\n6162636465\n",
			"# $ANSIBLE_VAULT;1.1;AES256\npassword: plain\n"},
		{"vault-encrypted file of any kind", FindingVault, "roles/x/files/key.pem",
			"$ANSIBLE_VAULT;1.2;AES256;prod\n6162636465\n",
			"-----BEGIN KEY-----\n$ANSIBLE_VAULT;1.1;AES256\n"},
		{"vault-tagged value", FindingVault, "group_vars/all.yml",
			"db_password: !vault |\n  $ANSIBLE_VAULT;1.1;AES256\n  6162636465\n",
			"db_password: \"$ANSIBLE_VAULT;1.1;AES256\"\n"},
		{"vault-tagged value deep in a playbook", FindingVault, "site.yml",
			"- hosts: all\n  vars:\n    api:\n      token: !vault |\n        $ANSIBLE_VAULT;1.1;AES256\n        6162\n",
			"- hosts: all\n  vars:\n    api:\n      token: plain\n"},
		{"vars_prompt", FindingVarsPrompt, "site.yml",
			"- hosts: all\n  vars_prompt:\n    - name: who\n      prompt: Who are you\n",
			"- hosts: all\n  vars:\n    who: me\n"},
		{"key file on an INI host line", FindingSSHKeyFile, "inventory/hosts.ini",
			"[web]\nweb-1 ansible_host=10.0.0.1 ansible_ssh_private_key_file=~/.ssh/web\n",
			"[web]\nweb-1 ansible_host=10.0.0.1\n# ansible_ssh_private_key_file=~/.ssh/web\n"},
		{"key file in INI group vars", FindingSSHKeyFile, "hosts",
			"[all:vars]\nansible_private_key_file = /keys/id\n",
			"[all:vars]\nansible_user = deploy\n"},
		// The variable's name as a value, or quoted on a host line, is
		// what Ansible itself reads.
		{"key file in a quoted INI host setting", FindingSSHKeyFile, "hosts.ini",
			"[all]\nweb 'ansible_private_key_file=/example/id'\n",
			"[all:vars]\nnote = ansible_private_key_file\n"},
		{"vault-tagged value in a role's files", FindingVault, "roles/x/files/settings.yml",
			"test_value: !vault |\n  $ANSIBLE_VAULT;1.1;AES256\n  6162636465\n",
			"test_value: plain\n"},
		{"key file in a YAML inventory", FindingSSHKeyFile, "inventories/prod/hosts.yml",
			"all:\n  hosts:\n    web-1:\n      ansible_ssh_private_key_file: /keys/web\n",
			"all:\n  hosts:\n    web-1:\n      ansible_user: deploy\n"},
		{"key file in host_vars", FindingSSHKeyFile, "host_vars/web-1",
			"ansible_private_key_file: /keys/web\n",
			"ansible_user: deploy\n"},
		{"key file in role defaults", FindingSSHKeyFile, "roles/x/defaults/main.yml",
			"ansible_ssh_private_key_file: /keys/web\n",
			"x_user: deploy\n"},
		{"key file in a vars_files file", FindingSSHKeyFile, "vars/common.yml",
			"ansible_ssh_private_key_file: /keys/web\n",
			"common_user: deploy\n"},
		{"delegate_to localhost in a role", FindingControlTask, "roles/x/tasks/main.yml",
			"- name: Build\n  ansible.builtin.command: make\n  delegate_to: localhost\n",
			"- name: Build\n  ansible.builtin.command: make\n  delegate_to: build-1\n"},
		{"delegate_to 127.0.0.1 in a block's rescue", FindingControlTask, "site.yml",
			"- hosts: all\n  tasks:\n    - block:\n        - ansible.builtin.ping:\n      rescue:\n        - ansible.builtin.debug: {msg: x}\n          delegate_to: 127.0.0.1\n",
			"- hosts: all\n  tasks:\n    - block:\n        - ansible.builtin.ping:\n      rescue:\n        - ansible.builtin.debug: {msg: x}\n          delegate_to: web-1\n"},
		{"delegate_to localhost in a handler", FindingControlTask, "site.yml",
			"- hosts: all\n  handlers:\n    - name: Note\n      ansible.builtin.debug: {msg: x}\n      delegate_to: localhost\n",
			"- hosts: all\n  handlers:\n    - name: Note\n      ansible.builtin.debug: {msg: x}\n"},
		{"local_action", FindingControlTask, "tasks/build.yml",
			"- local_action: ansible.builtin.command make\n",
			"- ansible.builtin.command: make\n"},
		{"connection: local", FindingControlTask, "site.yml",
			"- hosts: all\n  connection: local\n  tasks: []\n",
			"- hosts: all\n  connection: ssh\n  tasks: []\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			sc := scanOf(t, writeTree(t, map[string]string{c.path: c.has}))
			if len(sc.Findings) != 1 || sc.Findings[0].Kind != c.kind || sc.Findings[0].Path != c.path {
				t.Fatalf("findings %+v, want one %s for %s", sc.Findings, c.kind, c.path)
			}
			checkMessage(t, sc.Findings[0].Message)
			if c.kind == FindingSSHKeyFile {
				want := msgSSHKeyVars
				if strings.HasPrefix(c.path, "inventor") || strings.HasPrefix(path.Base(c.path), "hosts") {
					want = msgSSHKeyInventory
				}
				if sc.Findings[0].Message != want {
					t.Errorf("message %q, want %q", sc.Findings[0].Message, want)
				}
			}
			wantEqual(t, "unreadable", sc.Unreadable, []Unreadable{})

			sc = scanOf(t, writeTree(t, map[string]string{c.path: c.lacks}))
			wantEqual(t, "findings without it", sc.Findings, []Finding{})
			wantEqual(t, "unreadable without it", sc.Unreadable, []Unreadable{})
		})
	}
}

// checkMessage holds a finding's message to the style rule: one or two
// plain sentences, and no Ansible variable names.
func checkMessage(t *testing.T, msg string) {
	t.Helper()
	if !strings.HasSuffix(msg, ".") || strings.Count(msg, ". ") > 1 || strings.Contains(msg, "_") {
		t.Errorf("message %q is not one or two plain sentences", msg)
	}
}

// One finding per kind and file, sorted by path and then kind.
func TestScanFindingsOrder(t *testing.T) {
	sc := scanOf(t, writeTree(t, map[string]string{
		"site.yml": "- hosts: all\n  connection: local\n  vars_prompt:\n    - name: who\n      prompt: Who\n" +
			"  tasks:\n    - ansible.builtin.ping:\n      delegate_to: localhost\n    - local_action: ansible.builtin.ping\n",
		"a.yml": "- ansible.builtin.ping:\n  delegate_to: localhost\n- ansible.builtin.ping:\n  delegate_to: localhost\n",
	}))
	var got []string
	for _, f := range sc.Findings {
		got = append(got, f.Path+" "+f.Kind)
	}
	wantEqual(t, "findings", got, []string{"a.yml control_machine_task", "site.yml control_machine_task", "site.yml vars_prompt"})
}

// Aliases that refer to themselves must not send the scan round in
// circles.
func TestScanSelfReferringAliases(t *testing.T) {
	sc := scanOf(t, writeTree(t, map[string]string{
		"loop.yml":  "a: &a [ *a ]\n",
		"tasks.yml": "- &t\n  block: [ *t ]\n",
	}))
	wantEqual(t, "findings", sc.Findings, []Finding{})
	wantEqual(t, "unreadable", sc.Unreadable, []Unreadable{})
}

// Acceptance: a file with broken YAML is listed in unreadable and the rest
// of the scan is complete.
func TestScanUnreadable(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"playbooks/broken.yml":        "- name: x\n  hosts: all\n tasks: [\n",
		"playbooks/good.yml":          "- name: Good\n  hosts: all\n  vars_prompt:\n    - name: who\n      prompt: Who\n",
		"group_vars/all.yml":          "a: [1,\n",
		"requirements.yml":            "collections: [\n",
		"roles/common/tasks/main.yml": "- ansible.builtin.ping:\n",
		"inventory/hosts.ini":         "[web]\nweb-1\n",
		"ansible.cfg":                 "[defaults]\n",
		"playbooks/locked.yml":        "- hosts: all\n",
		"secret/inside.yml":           "- hosts: all\n",
		"big.yml":                     "#" + strings.Repeat("x", maxParsed) + "\n",
	})
	for _, p := range []string{"playbooks/locked.yml", "secret"} {
		p := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.Chmod(p, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(p, 0o755) })
	}
	sc := scanOf(t, dir)

	wantEqual(t, "playbooks", sc.Playbooks, []Playbook{{Path: "playbooks/good.yml", Plays: []Play{{Name: "Good", Hosts: "all"}}}})
	wantEqual(t, "roles", sc.Roles, []Role{{Name: "common", Path: "roles/common"}})
	wantEqual(t, "inventories", sc.Inventories, []string{"inventory/hosts.ini"})
	wantEqual(t, "group_vars", sc.GroupVars, []string{"group_vars/all.yml"})
	wantEqual(t, "requirements", sc.Requirements, []Requirements{})
	if sc.Config == nil || *sc.Config != "ansible.cfg" {
		t.Errorf("config %v", sc.Config)
	}
	if len(sc.Findings) != 1 || sc.Findings[0].Kind != FindingVarsPrompt || sc.Findings[0].Path != "playbooks/good.yml" {
		t.Errorf("findings %+v", sc.Findings)
	}

	wantEqual(t, "unreadable", unreadablePaths(sc), []string{
		"big.yml", "group_vars/all.yml", "playbooks/broken.yml", "playbooks/locked.yml", "requirements.yml", "secret",
	})
	reasons := map[string]string{}
	for _, u := range sc.Unreadable {
		reasons[u.Path] = u.Reason
		if strings.Contains(u.Reason, dir) || strings.Contains(u.Reason, string(filepath.Separator)+"var") {
			t.Errorf("reason %q holds a path on this machine", u.Reason)
		}
	}
	for _, p := range []string{"playbooks/broken.yml", "group_vars/all.yml", "requirements.yml"} {
		if !strings.HasPrefix(reasons[p], "not valid YAML: line ") {
			t.Errorf("%s: reason %q", p, reasons[p])
		}
	}
	if reasons["playbooks/broken.yml"] != "not valid YAML: line 3: did not find expected '-' indicator" {
		t.Errorf("broken.yml: reason %q", reasons["playbooks/broken.yml"])
	}
	for _, p := range []string{"playbooks/locked.yml", "secret"} {
		if reasons[p] != "could not be read: permission denied" {
			t.Errorf("%s: reason %q", p, reasons[p])
		}
	}
	if !strings.HasPrefix(reasons["big.yml"], "larger than") {
		t.Errorf("big.yml: reason %q", reasons["big.yml"])
	}
}

// A play's vars_files can name a file in any folder, with any extension.
// Ansible looks for it in a vars folder beside the playbook, then beside
// the playbook.
func TestScanVarsFilesReferences(t *testing.T) {
	files := map[string]string{
		"secrets/settings.yml":   "ansible_private_key_file: /example/id\n",
		"secrets/fallback.conf":  "db_password: !vault |\n  $ANSIBLE_VAULT;1.1;AES256\n  6162\n",
		"secrets/broken.txt":     "a: [1,\n",
		"secrets/unused.yml":     "ansible_private_key_file: /example/id\n",
		"playbooks/vars/web.cfg": "ansible_ssh_private_key_file: /example/web\n",
		"site.yml": "- hosts: all\n  vars_files:\n    - secrets/settings.yml\n" +
			"    - [missing.yml, secrets/fallback.conf]\n    - secrets/broken.txt\n" +
			"    - \"{{ env }}/unused.yml\"\n    - /etc/outside.yml\n    - ../escape.yml\n",
		"playbooks/web.yml": "- hosts: web\n  vars_files: web.cfg\n",
	}
	sc := scanOf(t, writeTree(t, files))
	var got []string
	for _, f := range sc.Findings {
		got = append(got, f.Path+" "+f.Kind)
		if f.Kind == FindingSSHKeyFile && f.Message != msgSSHKeyVars {
			t.Errorf("%s: message %q", f.Path, f.Message)
		}
	}
	wantEqual(t, "findings", got, []string{
		"playbooks/vars/web.cfg ssh_key_file",
		"secrets/fallback.conf vault_encrypted",
		"secrets/settings.yml ssh_key_file",
	})
	wantEqual(t, "unreadable", unreadablePaths(sc), []string{"secrets/broken.txt"})
	if len(sc.Unreadable) > 0 && !strings.HasPrefix(sc.Unreadable[0].Reason, "not valid YAML: ") {
		t.Errorf("reason %q", sc.Unreadable[0].Reason)
	}

	// Without the references, only what the files hold on their own
	// counts.
	files["site.yml"] = "- hosts: all\n"
	files["playbooks/web.yml"] = "- hosts: web\n"
	sc = scanOf(t, writeTree(t, files))
	wantEqual(t, "findings without references", sc.Findings, []Finding{})
	wantEqual(t, "unreadable without references", sc.Unreadable, []Unreadable{})
}

// Ansible copies a role's files and templates rather than reading them:
// they are never playbooks, and only a value tagged !vault is found in
// them. One that is not valid YAML is unreadable, unless it holds Jinja
// syntax: then it is a template, which is YAML only once it is filled in.
func TestScanRoleDataFiles(t *testing.T) {
	sc := scanOf(t, writeTree(t, map[string]string{
		"site.yml":                       "- name: Site\n  hosts: all\n",
		"roles/x/tasks/main.yml":         "- ansible.builtin.ping:\n",
		"roles/x/files/settings.yml":     "test_value: !vault |\n  $ANSIBLE_VAULT;1.1;AES256\n  6162636465\n",
		"roles/x/files/play.yml":         "- hosts: all\n  vars_prompt:\n    - name: who\n",
		"roles/x/files/delegate.yml":     "- ansible.builtin.ping:\n  delegate_to: localhost\n",
		"roles/x/templates/keyfile.yaml": "ansible_private_key_file: /example/id\n",
		"roles/x/files/broken.yml":       "items: [\n",
		"roles/x/templates/plain.yaml":   "items: [\n",
		"roles/x/templates/conf.yml":     "{% if x %}\na: 1\n{% endif %}\n",
		"roles/x/templates/tagged.yml":   "{% if x %}\na: !vault [\n{% endif %}\n",
		"roles/x/files/listed.yml":       "items: [{{ first }},\n{# the rest #}\n",
		"roles/x/files/conf.yml.j2":      "items: [\n",
	}))
	wantEqual(t, "playbooks", sc.Playbooks, []Playbook{{Path: "site.yml", Plays: []Play{{Name: "Site", Hosts: "all"}}}})
	wantEqual(t, "roles", sc.Roles, []Role{{Name: "x", Path: "roles/x"}})
	wantEqual(t, "findings", sc.Findings, []Finding{
		{Kind: FindingVault, Path: "roles/x/files/settings.yml", Message: msgVaultValues},
	})
	wantEqual(t, "unreadable", sc.Unreadable, []Unreadable{
		{Path: "roles/x/files/broken.yml", Reason: "not valid YAML: line 2: did not find expected node content"},
		{Path: "roles/x/templates/plain.yaml", Reason: "not valid YAML: line 2: did not find expected node content"},
	})
}

// An inventory or config file that Ansible refuses is unreadable, and the
// rest of the scan is complete.
func TestScanUnreadableINI(t *testing.T) {
	sc := scanOf(t, writeTree(t, map[string]string{
		"hosts.ini":            "[all\nweb ansible_private_key_file=/example/id\n",
		"ansible.cfg":          "[defaults\nremote_user = deploy\n",
		"inventory/staging":    "[web:vars]\na=1\n",
		"inventory/notes.txt":  "anything at all\n",
		"inventory/.hidden":    "[all\n",
		"inventory/script":     "#!/bin/sh\necho '{}'\n",
		"inventory/prod.toml":  "[all.hosts]\n",
		"deploy/inventory.ini": "[db:vars]\na=1\n",
		"site.yml":             "- name: Site\n  hosts: web\n",
		"group_vars/all.yml":   "ansible_user: deploy\n",
	}))
	wantEqual(t, "playbooks", sc.Playbooks, []Playbook{{Path: "site.yml", Plays: []Play{{Name: "Site", Hosts: "web"}}}})
	// The contract lists every file in an inventory folder, but Ansible
	// skips notes.txt and hidden files there, so they are not read.
	wantEqual(t, "inventories", sc.Inventories, []string{
		"deploy/inventory.ini", "hosts.ini", "inventory/.hidden", "inventory/notes.txt",
		"inventory/prod.toml", "inventory/script", "inventory/staging",
	})
	wantEqual(t, "group_vars", sc.GroupVars, []string{"group_vars/all.yml"})
	if sc.Config == nil || *sc.Config != "ansible.cfg" {
		t.Errorf("config %v", sc.Config)
	}
	wantEqual(t, "findings", sc.Findings, []Finding{})
	wantEqual(t, "unreadable", sc.Unreadable, []Unreadable{
		{Path: "ansible.cfg", Reason: reasonNotINI + "line 1: " + iniBadSection},
		{Path: "deploy/inventory.ini", Reason: reasonNotINI + "line 1: " + iniUndeclared},
		{Path: "hosts.ini", Reason: reasonNotINI + "line 1: " + iniBadSection},
	})
}

// Only a missing checkout fails the scan. One that is there but cannot be
// read is listed as unreadable.
func TestScanUnreadableCheckout(t *testing.T) {
	dir := writeTree(t, map[string]string{"site.yml": "- hosts: all\n"})
	if err := os.Chmod(dir, 0o100); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	sc := scanOf(t, dir)
	wantEqual(t, "playbooks", sc.Playbooks, []Playbook{})
	wantEqual(t, "findings", sc.Findings, []Finding{})
	wantEqual(t, "unreadable", sc.Unreadable, []Unreadable{{Path: ".", Reason: "could not be read: permission denied"}})
}

// Acceptance: a symbolic link pointing outside the checkout is not read.
// The files outside would add a playbook, a role and three findings if
// they were.
func TestScanSymbolicLinks(t *testing.T) {
	outside := writeTree(t, map[string]string{
		"site.yml":                 "- hosts: all\n  vars_prompt:\n    - name: who\n      prompt: Who\n",
		"roles/ext/tasks/main.yml": "- local_action: ansible.builtin.command make\n",
		"vault":                    "$ANSIBLE_VAULT;1.1;AES256\n6162\n",
	})
	dir := writeTree(t, map[string]string{
		"playbooks/real.yml":          "- name: Real\n  hosts: web\n",
		"roles/common/tasks/main.yml": "- ansible.builtin.ping:\n",
	})
	rel, err := filepath.Rel(filepath.Join(dir, "playbooks"), filepath.Join(outside, "site.yml"))
	if err != nil {
		t.Fatal(err)
	}
	symlink(t, dir, "playbooks/escape.yml", rel)
	symlink(t, dir, "absolute.yml", filepath.Join(outside, "site.yml"))
	// A full path is refused even when it names a file inside: what it
	// means depends on where the checkout is.
	symlink(t, dir, "absolute-inside.yml", filepath.Join(dir, "playbooks", "real.yml"))
	symlink(t, dir, "inventory/hosts", filepath.Join(outside, "vault"))
	symlink(t, dir, "roles/ext", filepath.Join(outside, "roles", "ext"))
	symlink(t, dir, "up", "..")
	symlink(t, dir, "dangling.yml", "nothing.yml")
	symlink(t, dir, "loop.yml", "loop.yml")
	// Links that stay inside are followed: a file is read as if it were
	// at the link, and a folder counts as a role but is not walked twice.
	symlink(t, dir, "site.yml", "playbooks/real.yml")
	symlink(t, dir, "roles/alias", "common")
	symlink(t, dir, "more-playbooks", "playbooks")

	sc := scanOf(t, dir)
	wantEqual(t, "playbooks", sc.Playbooks, []Playbook{
		{Path: "playbooks/real.yml", Plays: []Play{{Name: "Real", Hosts: "web"}}},
		{Path: "site.yml", Plays: []Play{{Name: "Real", Hosts: "web"}}},
	})
	wantEqual(t, "roles", sc.Roles, []Role{{Name: "alias", Path: "roles/alias"}, {Name: "common", Path: "roles/common"}})
	wantEqual(t, "inventories", sc.Inventories, []string{})
	wantEqual(t, "findings", sc.Findings, []Finding{})
	wantEqual(t, "unreadable", sc.Unreadable, []Unreadable{
		{Path: "absolute-inside.yml", Reason: reasonOutside},
		{Path: "absolute.yml", Reason: reasonOutside},
		{Path: "dangling.yml", Reason: reasonDangling},
		{Path: "inventory/hosts", Reason: reasonOutside},
		{Path: "loop.yml", Reason: reasonLoop},
		{Path: "playbooks/escape.yml", Reason: reasonOutside},
		{Path: "roles/ext", Reason: reasonOutside},
		{Path: "up", Reason: reasonOutside},
	})
}

// The .git folder is never scanned, whatever path leads there: a link
// into it, a chain of links, a link inside a role, or a vars_files name
// that goes through a link. Links that stay out of .git are followed as
// before. Each file in .git would add a playbook, a role, a finding or an
// unreadable entry if it were read.
func TestScanLinksIntoGit(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"playbooks/real.yml":          "- name: Real\n  hosts: web\n",
		"config/settings.yml":         "ansible_private_key_file: /example/id\n",
		"roles/common/tasks/main.yml": "- ansible.builtin.ping:\n",
		"site.yml": "- name: Site\n  hosts: all\n  vars_files:\n" +
			"    - shared/settings.yml\n    - gitlink/key.yml\n    - secrets/key.yml\n",
		".git/play.yml":               "- hosts: all\n  vars_prompt:\n    - name: who\n",
		".git/key.yml":                "ansible_private_key_file: /example/id\n",
		".git/vault":                  "$ANSIBLE_VAULT;1.1;AES256\n6162\n",
		".git/broken.yml":             "a: [\n",
		".git/roles/r/tasks/main.yml": "- local_action: ansible.builtin.command make\n",
	})
	symlink(t, dir, "hook.yml", ".git/play.yml")
	symlink(t, dir, "gitlink", ".git")
	symlink(t, dir, "secrets", "gitlink")
	symlink(t, dir, "inventory/hosts", "../.git/vault")
	symlink(t, dir, "vars/broken.yml", "../playbooks/../.git/broken.yml")
	symlink(t, dir, "roles/r", "../.git/roles/r")
	symlink(t, dir, "roles/web/tasks", "../../.git/roles/r/tasks")
	// A link inside .git that leads back out is still inside .git.
	symlink(t, dir, ".git/back.yml", "../playbooks/real.yml")
	symlink(t, dir, "through.yml", ".git/back.yml")
	// Links that stay out of .git.
	symlink(t, dir, "more.yml", "playbooks/real.yml")
	symlink(t, dir, "shared", "config")
	symlink(t, dir, "roles/alias", "common")

	sc := scanOf(t, dir)
	wantEqual(t, "playbooks", sc.Playbooks, []Playbook{
		{Path: "more.yml", Plays: []Play{{Name: "Real", Hosts: "web"}}},
		{Path: "playbooks/real.yml", Plays: []Play{{Name: "Real", Hosts: "web"}}},
		{Path: "site.yml", Plays: []Play{{Name: "Site", Hosts: "all"}}},
	})
	wantEqual(t, "roles", sc.Roles, []Role{{Name: "alias", Path: "roles/alias"}, {Name: "common", Path: "roles/common"}})
	wantEqual(t, "inventories", sc.Inventories, []string{})
	wantEqual(t, "findings", sc.Findings, []Finding{
		{Kind: FindingSSHKeyFile, Path: "shared/settings.yml", Message: msgSSHKeyVars},
	})
	wantEqual(t, "unreadable", sc.Unreadable, []Unreadable{
		{Path: "gitlink", Reason: reasonGit},
		{Path: "hook.yml", Reason: reasonGit},
		{Path: "inventory/hosts", Reason: reasonGit},
		{Path: "roles/r", Reason: reasonGit},
		{Path: "roles/web/tasks", Reason: reasonGit},
		{Path: "secrets", Reason: reasonGit},
		{Path: "through.yml", Reason: reasonGit},
		{Path: "vars/broken.yml", Reason: reasonGit},
	})
}

// Every read and stat in the scan goes through realPath, which says where
// a path's links lead, or why they are not followed.
func TestScanRealPath(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"a/b/file.yml": "x: 1\n",
		".git/config":  "[core]\n",
	})
	symlink(t, dir, "file-link", "a/b/file.yml")
	symlink(t, dir, "dir-link", "a/b")
	symlink(t, dir, "chain", "dir-link")
	symlink(t, dir, "a/up", "../a/./b/")
	symlink(t, dir, "git", ".git")
	symlink(t, dir, "a/git-config", "../git/config")
	symlink(t, dir, ".git/back", "../a/b/file.yml")
	symlink(t, dir, "back", ".git/back")
	symlink(t, dir, "outside", "../x")
	symlink(t, dir, "full", "/etc/hosts")
	symlink(t, dir, "dangling", "nothing")
	symlink(t, dir, "loop", "loop")
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	w := &walker{root: root}

	for _, c := range []struct {
		path, want string
		err        error
	}{
		{"a/b/file.yml", "a/b/file.yml", nil},
		{"file-link", "a/b/file.yml", nil},
		{"chain/file.yml", "a/b/file.yml", nil},
		{"a/up/file.yml", "a/b/file.yml", nil},
		{"a/b/../b/file.yml", "a/b/file.yml", nil},
		{".", ".", nil},
		{".git/config", "", errInGit},
		{"git/config", "", errInGit},
		{"a/git-config", "", errInGit},
		{"back", "", errInGit},
		{"outside", "", errOutside},
		{"full", "", errOutside},
		{"..", "", errOutside},
		{"dangling", "", fs.ErrNotExist},
		{"loop", "", syscall.ELOOP},
	} {
		got, err := w.realPath(c.path)
		if got != c.want || !errors.Is(err, c.err) {
			t.Errorf("realPath(%q) = %q, %v; want %q, %v", c.path, got, err, c.want, c.err)
		}
	}
	for _, p := range []string{"a/git-config", "back"} {
		if _, err := w.read(p, 100); !errors.Is(err, errInGit) {
			t.Errorf("read(%q): %v, want errInGit", p, err)
		}
		if _, err := w.stat(p); !errors.Is(err, errInGit) {
			t.Errorf("stat(%q): %v, want errInGit", p, err)
		}
	}
	if data, err := w.read("chain/file.yml", 100); err != nil || string(data) != "x: 1\n" {
		t.Errorf("read through links: %q, %v", data, err)
	}
}

func TestScanMissingCheckout(t *testing.T) {
	_, err := scanTree(context.Background(), filepath.Join(t.TempDir(), "gone"))
	if !errors.Is(err, ErrCheckoutMissing) {
		t.Errorf("err %v, want ErrCheckoutMissing", err)
	}
}

func TestScanStopsWhenContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := scanTree(ctx, writeTree(t, map[string]string{"site.yml": "- hosts: all\n"})); !errors.Is(err, context.Canceled) {
		t.Errorf("err %v, want context.Canceled", err)
	}
}

// Scan reports the checkout's commit, reads without changing the checkout
// and does not sync.
func TestServiceScan(t *testing.T) {
	f := newFixture(t, 0)
	src := repotest.NewSource(t, "main")
	src.Write(t, "site.yml", "- name: Site\n  hosts: all\n")
	src.Git(t, "add", "--", "site.yml")
	src.Git(t, "commit", "--quiet", "--message", "site")
	repo := f.connect(t, input("ops", src.Dir, ""))
	src.Commit(t, "second")

	sc, err := f.svc.Scan(context.Background(), repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if sc.Commit != repo.Commit {
		t.Errorf("commit %s, want the checkout's %s", sc.Commit, repo.Commit)
	}
	wantEqual(t, "playbooks", sc.Playbooks, []Playbook{{Path: "site.yml", Plays: []Play{{Name: "Site", Hosts: "all"}}}})
	if commit, _ := f.checkoutHead(t, repo.ID); commit != repo.Commit {
		t.Errorf("checkout moved to %s", commit)
	}

	if _, err := f.svc.Scan(context.Background(), 99); !errors.Is(err, ErrNotFound) {
		t.Errorf("scan of a missing record: %v", err)
	}
	if err := os.RemoveAll(f.svc.CheckoutDir(repo.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Scan(context.Background(), repo.ID); !errors.Is(err, ErrCheckoutMissing) {
		t.Errorf("scan of a missing checkout: %v", err)
	}
}
