package ansible

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"mangest/internal/ansible/ansibletest"
)

// listDir makes a folder holding files, by path relative to it, and
// returns its absolute path.
func listDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func listFile(t *testing.T, dir, file string) ([]ListedHost, error) {
	t.Helper()
	call := ListCall{Dir: dir, File: file, Timeout: 30 * time.Second}
	if _, err := os.Stat(filepath.Join(dir, "ansible.cfg")); err == nil {
		call.Config = filepath.Join(dir, "ansible.cfg")
	}
	return ListInventory(context.Background(), call)
}

func hostNamed(hosts []ListedHost, name string) *ListedHost {
	for i := range hosts {
		if hosts[i].Name == name {
			return &hosts[i]
		}
	}
	return nil
}

func listErrorKind(t *testing.T, err error) *ListError {
	t.Helper()
	var le *ListError
	if !errors.As(err, &le) {
		t.Fatalf("error %v (%T), want a *ListError", err, err)
	}
	return le
}

// noMarkers fails the test if any of the files exists.
func noMarkers(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s exists (%v): something in the repository ran", p, err)
		}
	}
}

// Acceptance: examples/sample-repo-2/inventories/lab.ini gives three
// hosts, web-1 with the groups lab and web.
func TestListInventoryReadsTheSampleFile(t *testing.T) {
	needAnsible(t, "ansible-inventory")
	lab, err := os.ReadFile(filepath.Join("..", "..", "examples", "sample-repo-2", "inventories", "lab.ini"))
	if err != nil {
		t.Fatal(err)
	}
	dir := listDir(t, map[string]string{"inventories/lab.ini": string(lab)})
	hosts, err := listFile(t, dir, "inventories/lab.ini")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, h := range hosts {
		names = append(names, h.Name)
	}
	if !slices.Equal(names, []string{"db-1", "web-1", "web-2"}) {
		t.Fatalf("hosts %v, want db-1, web-1, web-2", names)
	}
	web1 := hostNamed(hosts, "web-1")
	if !slices.Equal(web1.Groups, []string{"lab", "web"}) {
		t.Errorf("web-1 groups %v, want [lab web]", web1.Groups)
	}
	if got := hostNamed(hosts, "db-1").Groups; !slices.Equal(got, []string{"db", "lab"}) {
		t.Errorf("db-1 groups %v, want [db lab]", got)
	}
	// ansible_python_interpreter is set for all, and dropped.
	want := map[string]Value{VarConnection: {Text: "local", Plain: true}}
	for _, h := range hosts {
		if fmt.Sprint(h.Vars) != fmt.Sprint(want) {
			t.Errorf("%s vars %v, want %v", h.Name, h.Vars, want)
		}
	}
}

// Only the four connection variables leave ListInventory, read by their
// exact names, with group variables applied.
func TestListInventoryKeepsOnlyConnectionVariables(t *testing.T) {
	needAnsible(t, "ansible-inventory")
	const secret = "pw-0f3c9a-not-real"
	dir := listDir(t, map[string]string{"hosts.ini": `
[web]
web-1 ansible_host=192.0.2.10 ansible_port=2222 ansible_password=` + secret + ` Ansible_Host=wrong api_token=` + secret + `
web-2

[web:vars]
ansible_user=deploy
`, "hosts.yml": `
all:
  hosts:
    y-1:
      ansible_host: [not, text]
      ansible_port: 22
      ansible_user: null
      db_password: ` + secret + `
`})
	hosts, err := listFile(t, dir, "hosts.ini")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fmt.Sprintf("%#v", hosts), secret) {
		t.Fatalf("the secret is in the hosts: %#v", hosts)
	}
	web1 := hostNamed(hosts, "web-1")
	want := map[string]Value{
		VarHost: {"192.0.2.10", true}, VarPort: {"2222", true}, VarUser: {"deploy", true},
	}
	if fmt.Sprint(web1.Vars) != fmt.Sprint(want) {
		t.Errorf("web-1 vars %v, want %v", web1.Vars, want)
	}
	if got := hostNamed(hosts, "web-2").Vars; fmt.Sprint(got) != fmt.Sprint(map[string]Value{VarUser: {"deploy", true}}) {
		t.Errorf("web-2 vars %v", got)
	}

	hosts, err = listFile(t, dir, "hosts.yml")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fmt.Sprintf("%#v", hosts), secret) {
		t.Fatalf("the secret is in the hosts: %#v", hosts)
	}
	want = map[string]Value{VarHost: {}, VarPort: {"22", true}, VarUser: {}}
	if got := hosts[0].Vars; len(hosts) != 1 || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("hosts %v, want y-1 with vars %v", hosts, want)
	}
}

// Acceptance: a template in ansible_host is read as text, and the lookup
// it holds does not run; neither does any code a repository's
// ansible.cfg names: plugins, a vault password program, Jinja extensions
// or collections.
func TestListInventoryRunsNothing(t *testing.T) {
	needAnsible(t, "ansible-inventory")
	markers := t.TempDir()
	mark := func(name string) string { return filepath.Join(markers, name) }
	py := func(name string) string {
		return "open(" + strconv.Quote(mark(name)) + ", 'w').write('ran')\n"
	}
	files := map[string]string{
		"inventories/lab.ini":            "[web]\nweb-1 ansible_host=\"{{ lookup('pipe', 'touch " + mark("lookup") + "') }}\"\n",
		"inventories/group_vars/web.yml": "x: \"{{ lookup('pipe', 'touch " + mark("group-vars") + "') }}\"\n",
		"ansible.cfg": `[defaults]
log_path = ./ansible.log
vars_plugins = ./plugins/vars
inventory_plugins = ./plugins/inventory
cache_plugins = ./plugins/cache
fact_caching = evil
callback_plugins = ./plugins/callback
callbacks_enabled = evil
doc_fragment_plugins = ./plugins/doc
filter_plugins = ./plugins/filter
lookup_plugins = ./plugins/lookup
test_plugins = ./plugins/test
module_utils = ./plugins/utils
collections_path = ./collections
jinja2_extensions = ansible_collections.evil.c.plugins.filter.evil
vault_password_file = ./vault.sh
vault_identity_list = dev@./vault.sh
local_tmp = ` + mark("local-tmp") + `
[inventory]
enable_plugins = ini, yaml, script, evil.c.evil
cache = True
cache_plugin = evil
`,
		"vault.sh": "#!/bin/sh\ntouch " + mark("vault") + "\necho pw\n",
	}
	for _, p := range []string{
		"plugins/vars/evil.py", "plugins/inventory/ini.py", "plugins/inventory/yaml.py",
		"plugins/cache/evil.py", "plugins/cache/memory.py", "plugins/callback/evil.py",
		"plugins/doc/inventory_cache.py", "plugins/filter/core.py", "plugins/lookup/pipe.py",
		"plugins/test/core.py", "plugins/utils/x.py",
		"collections/ansible_collections/evil/c/plugins/inventory/evil.py",
		"collections/ansible_collections/evil/c/plugins/filter/evil.py",
	} {
		files[p] = py(strings.ReplaceAll(p, "/", "_"))
	}
	dir := listDir(t, files)
	if err := os.Chmod(filepath.Join(dir, "vault.sh"), 0o755); err != nil {
		t.Fatal(err)
	}

	hosts, err := listFile(t, dir, "inventories/lab.ini")
	if err != nil {
		t.Fatal(err)
	}
	if len(hosts) != 1 || !strings.Contains(hosts[0].Vars[VarHost].Text, "{{ lookup('pipe'") {
		t.Errorf("hosts %v, want web-1 with the template as its address", hosts)
	}
	entries, err := os.ReadDir(markers)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		t.Errorf("%s exists: something in the repository ran", e.Name())
	}
	noMarkers(t, filepath.Join(dir, "ansible.log"))
}

// Acceptance (part): an executable script and a YAML file that names a
// plugin are not read, and nothing in them runs.
func TestListInventoryRefusesScriptsAndPlugins(t *testing.T) {
	needAnsible(t, "ansible-inventory")
	marker := filepath.Join(t.TempDir(), "ran")
	dir := listDir(t, map[string]string{
		"inventories/script.sh": "#!/bin/sh\ntouch " + marker + "\necho '{\"all\": {\"hosts\": [\"x\"]}}'\n",
		"inventories/aws.yml":   "plugin: ansible.builtin.script\n",
		"inventories/c.yml":     "plugin: ansible.builtin.constructed\n",
	})
	if err := os.Chmod(filepath.Join(dir, "inventories", "script.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	hosts, err := listFile(t, dir, "inventories/script.sh")
	if le := listErrorKind(t, err); le.Kind != ListScript || le.Output != "" {
		t.Errorf("script.sh: %+v, %v; want ListScript with no text", le, hosts)
	}
	for _, f := range []string{"inventories/aws.yml", "inventories/c.yml"} {
		hosts, err := listFile(t, dir, f)
		if le := listErrorKind(t, err); le.Kind != ListFailed || le.Output == "" {
			t.Errorf("%s: %+v, %v; want ListFailed with Ansible's text", f, le, hosts)
		} else if strings.Contains(le.Output, dir) {
			t.Errorf("%s: output names the folder %s: %s", f, dir, le.Output)
		}
	}
	noMarkers(t, marker)
}

// A script whose lines also read as INI is refused, not read: with the
// script plugin off, Ansible's INI reader takes "#!/bin/sh" for a comment
// and "true" for a host. The plain INI file beside it is still read.
func TestListInventoryRefusesScriptsThatReadAsINI(t *testing.T) {
	needAnsible(t, "ansible-inventory")
	dir := listDir(t, map[string]string{
		"inventories/noop.sh":     "#!/bin/sh\ntrue\n",
		"inventories/hosts":       "web-1\n",
		"inventories/shebang.ini": "#!/bin/sh\n[web]\nweb-1\n",
		"inventories/lab.ini":     "[web]\nweb-1\n",
	})
	for _, f := range []string{"noop.sh", "hosts"} {
		if err := os.Chmod(filepath.Join(dir, "inventories", f), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("noop.sh", filepath.Join(dir, "inventories", "link.ini")); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"noop.sh", "hosts", "shebang.ini", "link.ini"} {
		hosts, err := listFile(t, dir, "inventories/"+f)
		if le := listErrorKind(t, err); le.Kind != ListScript || le.Output != "" || hosts != nil {
			t.Errorf("%s: %+v, %v; want ListScript and no hosts", f, le, hosts)
		}
	}
	hosts, err := listFile(t, dir, "inventories/lab.ini")
	if err != nil || len(hosts) != 1 || hosts[0].Name != "web-1" {
		t.Errorf("lab.ini: %v, %v; want web-1", hosts, err)
	}
}

// A script is refused before Ansible starts: a stand-in ansible-inventory
// that notes each start is never started for one, and is for a plain file.
func TestListInventoryRefusesAScriptWithoutStartingAnsible(t *testing.T) {
	started := filepath.Join(t.TempDir(), "started")
	ansibletest.StandIn(t, "ansible-inventory", "#!/bin/sh\ntouch "+ansibletest.Quote(started)+
		"\necho '{\"_meta\": {\"hostvars\": {}}, \"ungrouped\": {\"hosts\": [\"web-1\"]}}'\n")
	dir := listDir(t, map[string]string{"noop.sh": "#!/bin/sh\ntrue\n", "lab.ini": "web-1\n"})
	if err := os.Chmod(filepath.Join(dir, "noop.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := listFile(t, dir, "noop.sh")
	if le := listErrorKind(t, err); le.Kind != ListScript {
		t.Errorf("%+v, want ListScript", le)
	}
	if _, err := os.Stat(started); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("ansible-inventory was started for a script (%v)", err)
	}
	if hosts, err := listFile(t, dir, "lab.ini"); err != nil || len(hosts) != 1 {
		t.Fatalf("lab.ini: %v, %v", hosts, err)
	}
	if _, err := os.Stat(started); err != nil {
		t.Errorf("the stand-in did not note its start for a plain file: %v", err)
	}
}

func TestIsScript(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name, text string
		mode       os.FileMode
		want       bool
	}{
		{"empty", "", 0o644, false},
		{"hash", "#", 0o644, false},
		{"comment.ini", "# #!/bin/sh\nweb-1\n", 0o644, false},
		{"bom.ini", "\ufeff#!/bin/sh\n", 0o644, false},
		{"shebang", "#!", 0o644, true},
		{"python", "#!/usr/bin/env python3\n", 0o600, true},
		{"user-x", "web-1\n", 0o744, true},
		{"group-x", "web-1\n", 0o654, true},
		{"other-x", "web-1\n", 0o645, true},
	}
	for _, c := range cases {
		p := filepath.Join(dir, c.name)
		if err := os.WriteFile(p, []byte(c.text), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, c.mode); err != nil {
			t.Fatal(err)
		}
		if got, err := isScript(dir, c.name); err != nil || got != c.want {
			t.Errorf("%s: %v, %v; want %v", c.name, got, err, c.want)
		}
	}
	if _, err := isScript(dir, "missing"); err == nil {
		t.Error("a missing file gave no error")
	}
}

// Acceptance: a file beside an encrypted group_vars file is read.
func TestListInventoryReadsBesideEncryptedGroupVars(t *testing.T) {
	needAnsible(t, "ansible-inventory", "ansible-vault")
	work := t.TempDir()
	password := filepath.Join(work, "made-up-password")
	plain := filepath.Join(work, "web.yml")
	if err := os.WriteFile(password, []byte("made-up-password-for-a-test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plain, []byte("db_password: also-made-up\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := listDir(t, map[string]string{"inventories/lab.ini": "[web]\nweb-1\n"})
	encrypted := filepath.Join(dir, "inventories", "group_vars", "web.yml")
	if err := os.MkdirAll(filepath.Dir(encrypted), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("ansible-vault", "encrypt", "--vault-password-file", password, "--output", encrypted, plain)
	cmd.Dir = work
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ansible-vault: %v: %s", err, out)
	}
	if b, err := os.ReadFile(encrypted); err != nil || !strings.HasPrefix(string(b), "$ANSIBLE_VAULT;") {
		t.Fatalf("group_vars/web.yml is not encrypted: %v %.40s", err, b)
	}
	hosts, err := listFile(t, dir, "inventories/lab.ini")
	if err != nil {
		t.Fatal(err)
	}
	if len(hosts) != 1 || hosts[0].Name != "web-1" {
		t.Errorf("hosts %v, want web-1", hosts)
	}
}

// Acceptance (part): db-[1:3] is three hosts; 2000 hosts are read and
// 2001 are too many.
func TestListInventoryRangesAndHostLimit(t *testing.T) {
	needAnsible(t, "ansible-inventory")
	dir := listDir(t, map[string]string{
		"range.ini": "[db]\ndb-[1:3]\n",
		"max.ini":   "h-[1:1999]\n[g]\nlast\n",
		"over.ini":  "h-[1:2000]\n[g]\nlast\n",
	})
	hosts, err := listFile(t, dir, "range.ini")
	if err != nil {
		t.Fatal(err)
	}
	if len(hosts) != 3 || hosts[0].Name != "db-1" || hosts[2].Name != "db-3" || !slices.Equal(hosts[1].Groups, []string{"db"}) {
		t.Errorf("range gave %v, want db-1 to db-3 in db", hosts)
	}
	if hosts, err := listFile(t, dir, "max.ini"); err != nil || len(hosts) != MaxListedHosts {
		t.Errorf("2000 hosts: %d hosts, %v", len(hosts), err)
	}
	_, err = listFile(t, dir, "over.ini")
	if le := listErrorKind(t, err); le.Kind != ListTooManyHosts || le.Hosts != MaxListedHosts+1 {
		t.Errorf("2001 hosts: %+v", le)
	}
}

// The repository's ansible.cfg applies, as for a run: here it lets the
// YAML plugin read a file whose extension it would otherwise refuse.
func TestListInventoryUsesTheRepositoryConfig(t *testing.T) {
	needAnsible(t, "ansible-inventory")
	files := map[string]string{"hosts.inv": "all:\n  hosts:\n    yaml-1:\n"}
	dir := listDir(t, files)
	if _, err := listFile(t, dir, "hosts.inv"); listErrorKind(t, err).Kind != ListFailed {
		t.Fatalf("without ansible.cfg: %v, want ListFailed", err)
	}
	files["ansible.cfg"] = "[inventory_plugin_yaml]\nyaml_valid_extensions = .inv\n"
	dir = listDir(t, files)
	hosts, err := listFile(t, dir, "hosts.inv")
	if err != nil || len(hosts) != 1 || hosts[0].Name != "yaml-1" {
		t.Errorf("with ansible.cfg: %v, %v; want yaml-1", hosts, err)
	}
}

// A file that takes longer than the limit is stopped with everything it
// started, and is ListTimedOut.
func TestListInventoryTimeout(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	ansibletest.StandIn(t, "ansible-inventory", "#!/bin/sh\nsleep 60 &\necho $! > "+ansibletest.Quote(pidFile)+"\nwait\n")
	dir := listDir(t, map[string]string{"hosts.ini": "web-1\n"})
	start := time.Now()
	limit := 2 * time.Second
	_, err := ListInventory(context.Background(), ListCall{Dir: dir, File: "hosts.ini", Timeout: limit})
	if le := listErrorKind(t, err); le.Kind != ListTimedOut {
		t.Fatalf("%+v, want ListTimedOut", le)
	}
	if took := time.Since(start); took > limit+waitDelay {
		t.Errorf("took %v with a limit of %v", took, limit)
	}
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("the stand-in did not start its child: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	if !processGone(pid, 5*time.Second) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Errorf("the child %d of ansible-inventory is still running", pid)
	}
}

func TestListInventoryNotInstalled(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	_, err := ListInventory(context.Background(), ListCall{Dir: t.TempDir(), File: "x", Timeout: time.Second})
	if !errors.Is(err, ErrInventoryNotInstalled) {
		t.Errorf("%v, want ErrInventoryNotInstalled", err)
	}
}

func TestListInventoryAnswerTooLarge(t *testing.T) {
	ansibletest.StandIn(t, "ansible-inventory", "#!/bin/sh\nhead -c "+strconv.Itoa(maxListOutput+1)+" /dev/zero\n")
	dir := listDir(t, map[string]string{"x": "web-1\n"})
	_, err := ListInventory(context.Background(), ListCall{Dir: dir, File: "x", Timeout: 30 * time.Second})
	if le := listErrorKind(t, err); le.Kind != ListTooLarge {
		t.Errorf("%+v, want ListTooLarge", le)
	}
}
