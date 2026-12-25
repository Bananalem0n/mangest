package ansible

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"mangest/internal/ansible/ansibletest"
)

func TestLimitName(t *testing.T) {
	for name, want := range map[string]bool{
		"web-1": true, "db.example.test": true, "a_b": true, "9": true,
		"--version": false, "-web": false, ".web": false, "": false, "web 1": false,
		"web,db": false, "web*": false, "web:db": false, "!web": false, "&web": false,
		"web[1]": false, "@web": false, "~web": false, "web\n": false,
		strings.Repeat("a", 253): true, strings.Repeat("a", 254): false,
	} {
		if got := LimitName(name); got != want {
			t.Errorf("LimitName(%q) = %v, want %v", name, got, want)
		}
	}
}

// Acceptance (part): the limit is a file of names, one a line.
func TestWriteLimit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "limit.txt")
	if err := WriteLimit(path, []string{"web-1", "db-1"}); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "web-1\ndb-1\n" {
		t.Errorf("limit file %q, %v", b, err)
	}
	for _, hosts := range [][]string{nil, {"web-1", "--version"}, {"web-1,db-1"}, {"web*"}} {
		other := filepath.Join(dir, "other.txt")
		if err := WriteLimit(other, hosts); err == nil {
			t.Errorf("WriteLimit(%q) wrote a limit", hosts)
		}
		if _, err := os.Lstat(other); err == nil {
			t.Errorf("WriteLimit(%q) left a file", hosts)
		}
	}
}

// Acceptance (part): with a followed file, the playbook gets the file, the
// overlay, the settings after the run's own extra vars, and --limit @file.
// No name is an argument of its own.
func TestPlaybookArgsFromFile(t *testing.T) {
	call := PlaybookCall{Playbook: "playbooks/show-greeting.yml", Inventory: "/run/src/inventories/lab.ini",
		Overlay: "/run/overlay.yml", Settings: "/run/settings.json", Limit: "/run/limit.txt", ExtraVars: "/run/args.json"}
	want := []string{"--inventory", "/run/src/inventories/lab.ini", "--inventory", "/run/overlay.yml",
		"--extra-vars", "@/run/args.json", "--extra-vars", "@/run/settings.json",
		"--limit", "@/run/limit.txt", "--", "playbooks/show-greeting.yml"}
	if got := call.args(); !slices.Equal(got, want) {
		t.Errorf("args %q, want %q", got, want)
	}
	call.Overlay, call.Settings = "", ""
	want = slices.Delete(slices.Delete(want, 6, 8), 2, 4)
	if got := call.args(); !slices.Equal(got, want) {
		t.Errorf("without an overlay: args %q, want %q", got, want)
	}
	env, err := call.env()
	if err != nil {
		t.Fatal(err)
	}
	for _, kv := range []string{"ANSIBLE_INVENTORY_ENABLED=ansible.builtin.ini,ansible.builtin.yaml",
		"ANSIBLE_INVENTORY_UNPARSED_FAILED=True", "ANSIBLE_INVENTORY_ANY_UNPARSED_IS_FAILED=True",
		"ANSIBLE_LOG_PATH=" + os.DevNull, "ANSIBLE_CALLBACKS_ENABLED=ansible.builtin.default",
		"ANSIBLE_CALLBACK_RESULT_FORMAT=json"} {
		if !slices.Contains(env, kv) {
			t.Errorf("env lacks %s: %q", kv, env)
		}
	}
	if slices.Contains(env, "ANSIBLE_INVENTORY_ENABLED=yaml") {
		t.Errorf("env enables the yaml plugin alone: %q", env)
	}
	if slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, "ANSIBLE_VAULT_") }) {
		t.Errorf("env names a vault file with no VaultFile: %q", env)
	}
	call.VaultFile = "/run/unusable-vault-password"
	if env, err = call.env(); err != nil {
		t.Fatal(err)
	}
	for _, kv := range []string{"ANSIBLE_VAULT_PASSWORD_FILE=/run/unusable-vault-password",
		"ANSIBLE_VAULT_IDENTITY_LIST=mangest@/run/unusable-vault-password"} {
		if !slices.Contains(env, kv) {
			t.Errorf("env lacks %s: %q", kv, env)
		}
	}
}

// encrypt writes plain to path encrypted with ansible-vault and password.
func encrypt(t *testing.T, path, password, plain string) {
	t.Helper()
	work := t.TempDir()
	pass, in := filepath.Join(work, "password"), filepath.Join(work, "plain.yml")
	if err := os.WriteFile(pass, []byte(password+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(in, []byte(plain), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("ansible-vault", "encrypt", "--vault-password-file", pass, "--output", path, in)
	cmd.Dir = work
	// Only the password given here, whatever this machine's settings say.
	cmd.Env = append(os.Environ(), "ANSIBLE_VAULT_IDENTITY_LIST=", "ANSIBLE_VAULT_PASSWORD_FILE=")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ansible-vault: %v: %s", err, out)
	}
}

// A run from a followed file opens no encrypted file, even when the
// repository's ansible.cfg or mangest's environment names a password file
// that opens it: InventorySecrets cannot read such a file, so its values
// could not be hidden.
func TestPlaybookVaultFileReplacesTheRepositorys(t *testing.T) {
	needAnsible(t, "ansible-playbook", "ansible-vault")
	const password, value = "made-up-password-for-a-test", "vaulted-value-123"
	repo := writeRepo(t, map[string]string{
		"ansible.cfg":         "[defaults]\nvault_password_file = vault-pass.txt\n",
		"vault-pass.txt":      password + "\n",
		"inventories/lab.ini": "[web]\nweb-1 ansible_connection=local ansible_python_interpreter=auto_silent\n",
		"site.yml":            "- hosts: all\n  gather_facts: false\n  tasks:\n    - ansible.builtin.debug:\n        var: api_token\n",
	})
	encrypt(t, filepath.Join(repo, "inventories", "group_vars", "web.yml"), password, "api_token: "+value+"\n")
	call := writeRunFiles(t, PlaybookCall{Dir: repo, Playbook: "site.yml", Inventory: filepath.Join(repo, "inventories", "lab.ini"),
		Config: filepath.Join(repo, "ansible.cfg")}, "web-1")
	// Without VaultFile the repository's password opens the file: the
	// test can see a leak.
	if code, text := runPlaybook(t, call); code != 0 || !strings.Contains(text, value) {
		t.Fatalf("without VaultFile: exit %d, want 0 and the value:\n%s", code, text)
	}
	call.VaultFile = filepath.Join(t.TempDir(), "unusable-vault-password")
	if err := WriteVaultFile(call.VaultFile); err != nil {
		t.Fatal(err)
	}
	if code, text := runPlaybook(t, call); code == 0 || strings.Contains(text, value) {
		t.Errorf("with VaultFile (ansible.cfg): exit %d, want an error and no value:\n%s", code, text)
	}
	pass := filepath.Join(t.TempDir(), "machine-password")
	if err := os.WriteFile(pass, []byte(password+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	call.Config = ""
	t.Setenv("ANSIBLE_VAULT_PASSWORD_FILE", pass)
	t.Setenv("ANSIBLE_VAULT_IDENTITY_LIST", "machine@"+pass)
	if code, text := runPlaybook(t, call); code == 0 || strings.Contains(text, value) {
		t.Errorf("with VaultFile (environment): exit %d, want an error and no value:\n%s", code, text)
	}
}

func TestWriteVaultFile(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	for _, p := range []string{a, b} {
		if err := WriteVaultFile(p); err != nil {
			t.Fatal(err)
		}
	}
	ta, err := os.ReadFile(a)
	if err != nil {
		t.Fatal(err)
	}
	tb, err := os.ReadFile(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(ta) != 65 || string(ta) == string(tb) {
		t.Errorf("passwords %q and %q: want 64 random hex digits each", ta, tb)
	}
	info, err := os.Stat(a)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v: Ansible runs a password file that can run", info.Mode())
	}
	if err := WriteVaultFile(filepath.Join(dir, "x,y")); err == nil {
		t.Error("a path with \",\" was taken: Ansible splits the identity list on it")
	}
}

// writeRunFiles writes a run's own files for a playbook from a followed
// file into a new folder: empty extra vars, and a limit to hosts. It
// returns the call with those set.
func writeRunFiles(t *testing.T, call PlaybookCall, hosts ...string) PlaybookCall {
	t.Helper()
	dir := t.TempDir()
	vars, err := ExtraVars(map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	call.ExtraVars = filepath.Join(dir, "args.json")
	if err := os.WriteFile(call.ExtraVars, vars, 0o600); err != nil {
		t.Fatal(err)
	}
	call.Limit = filepath.Join(dir, "limit.txt")
	if err := WriteLimit(call.Limit, hosts); err != nil {
		t.Fatal(err)
	}
	return call
}

// runPlaybook runs call to its end and returns its exit status and output.
func runPlaybook(t *testing.T, call PlaybookCall) (int, string) {
	t.Helper()
	var out syncBuffer
	p, err := StartPlaybook(context.Background(), call, &out)
	if err != nil {
		t.Fatal(err)
	}
	code, err := p.Wait()
	if err != nil {
		t.Fatalf("Wait: %v\n%s", err, out.String())
	}
	return code, out.String()
}

// Ansible's log, and the callbacks that write each result to a file, get a
// run's output before mangest hides the inventory's secrets in it. A run
// from a followed file writes neither, whether the repository's
// ansible.cfg or mangest's environment turns them on, and the output still
// comes back to mangest.
func TestPlaybookFromFileWritesNoLogOrResultFile(t *testing.T) {
	needAnsible(t, "ansible-playbook")
	const value = "made-up-value-123"
	for _, where := range []string{"ansible.cfg", "environment"} {
		t.Run(where, func(t *testing.T) {
			out := t.TempDir()
			repo := writeRepo(t, map[string]string{
				"ansible.cfg": "[defaults]\n" +
					"log_path = " + filepath.Join(out, "from-cfg.log") + "\n" +
					"callbacks_enabled = ansible.builtin.tree, ansible.builtin.junit\n" +
					"\n[callback_tree]\ndirectory = " + filepath.Join(out, "tree") + "\n" +
					"\n[callback_junit]\noutput_dir = " + filepath.Join(out, "junit") + "\n",
				"inventories/lab.ini": "[web]\nweb-1 api_token=" + value + "\nweb-2\n\n" +
					"[all:vars]\nansible_connection=local\nansible_python_interpreter=auto_silent\n",
				"site.yml": `- hosts: all
  gather_facts: false
  tasks:
    - ansible.builtin.debug:
        var: api_token
    - ansible.builtin.command: "false"
`,
			})
			call := PlaybookCall{Dir: repo, Playbook: "site.yml", Inventory: filepath.Join(repo, "inventories", "lab.ini")}
			if where == "ansible.cfg" {
				call.Config = filepath.Join(repo, "ansible.cfg")
			} else {
				t.Setenv("ANSIBLE_LOG_PATH", filepath.Join(out, "from-env.log"))
				t.Setenv("ANSIBLE_CALLBACKS_ENABLED", "ansible.builtin.tree,ansible.builtin.junit")
				t.Setenv("ANSIBLE_CALLBACK_TREE_DIR", filepath.Join(out, "tree-env"))
				t.Setenv("JUNIT_OUTPUT_DIR", filepath.Join(out, "junit-env"))
			}
			code, text := runPlaybook(t, writeRunFiles(t, call, "web-1"))
			// The value is in the output, so a log or a result file of it
			// would hold it.
			if code != 2 || !strings.Contains(text, value) || strings.Contains(text, "web-2") {
				t.Fatalf("exit %d, want 2 with the value printed for web-1 alone:\n%s", code, text)
			}
			if strings.Contains(strings.ToLower(text), "callback") {
				t.Errorf("Ansible warned about its callbacks:\n%s", text)
			}
			var written []string
			err := filepath.WalkDir(out, func(p string, d os.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if p != out {
					b, _ := os.ReadFile(p)
					written = append(written, p+": "+string(b))
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(written) > 0 {
				t.Errorf("Ansible wrote what it did outside mangest's reach:\n%s", strings.Join(written, "\n"))
			}
		})
	}
}

// The user and key a followed file's source sets replace the
// repository's for the run's servers, even those in host_vars and
// group_vars beside the file, and under either name Ansible's ssh reads
// them by. A stand-in ssh notes its arguments and refuses the connection,
// so nothing connects.
func TestPlaybookSettingsReplaceTheRepositorys(t *testing.T) {
	needAnsible(t, "ansible-playbook")
	argv := filepath.Join(t.TempDir(), "argv")
	ansibletest.StandIn(t, "ssh", `#!/bin/sh
printf '%s\n' "$@" >> `+ansibletest.Quote(argv)+`
echo "ssh: connect to host 192.0.2.10 port 22: Connection refused" >&2
exit 255
`)
	repo := writeRepo(t, map[string]string{
		"inventories/lab.ini": "[web]\nweb-1 ansible_host=192.0.2.10 ansible_user=from_file\n",
		"inventories/host_vars/web-1.yml": "ansible_user: from_host_vars\nansible_ssh_user: from_host_vars_ssh\n" +
			"ansible_ssh_private_key_file: /repo/host_vars_key\nansible_private_key_file: /repo/host_vars_key2\n",
		"inventories/group_vars/web.yml": "ansible_user: from_group_vars\nansible_ssh_private_key_file: /repo/group_vars_key\n",
		"site.yml": `- hosts: all
  gather_facts: false
  remote_user: from_play
  tasks:
    - ansible.builtin.ping:
`,
	})
	key := filepath.Join(t.TempDir(), "mine", "id_ed25519")
	work := t.TempDir()
	call := writeRunFiles(t, PlaybookCall{Dir: repo, Playbook: "site.yml", Inventory: filepath.Join(repo, "inventories", "lab.ini"),
		Overlay: filepath.Join(work, "overlay.yml"), Settings: filepath.Join(work, "settings.json"),
		SSH: true, KnownHostsFile: filepath.Join(work, "known_hosts")}, "web-1")
	if err := WriteOverlay(call.Overlay, []string{"web-1"}, "from_source", key); err != nil {
		t.Fatal(err)
	}
	if err := WriteSettings(call.Settings, "from_source", key); err != nil {
		t.Fatal(err)
	}
	if code, text := runPlaybook(t, call); code != 4 {
		t.Fatalf("exit %d, want 4 (unreachable):\n%s", code, text)
	}
	b, err := os.ReadFile(argv)
	if err != nil {
		t.Fatalf("the stand-in ssh was not called: %v", err)
	}
	got := string(b)
	for _, want := range []string{`User="from_source"`, `IdentityFile="` + key + `"`, "192.0.2.10"} {
		if !strings.Contains(got, want+"\n") {
			t.Errorf("ssh was not given %q:\n%s", want, got)
		}
	}
	for _, bad := range []string{"from_file", "from_host_vars", "from_group_vars", "from_play", "/repo/"} {
		if strings.Contains(got, bad) {
			t.Errorf("ssh was given %s, a value from the repository:\n%s", bad, got)
		}
	}
}

func TestWriteSettings(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	if err := WriteSettings(path, "deploy{{ x }}", ""); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ansible_user", "ansible_ssh_user"} {
		if unsafeText(got[name]) != "deploy{{ x }}" {
			t.Errorf("%s is %#v, want the user marked unsafe", name, got[name])
		}
	}
	if len(got) != 2 {
		t.Errorf("settings %s name a key file it was not given", b)
	}
	for _, bad := range []struct{ user, key string }{{"", ""}, {"de\nploy", ""}, {"deploy", "relative/key"}} {
		if err := WriteSettings(filepath.Join(dir, "bad.json"), bad.user, bad.key); err == nil {
			t.Errorf("WriteSettings(%q, %q) wrote settings", bad.user, bad.key)
		}
	}
}

// hostVars is what ansible-inventory gives host, reading the inventories
// with only the ini and yaml plugins, as a run does.
func hostVars(t *testing.T, dir, host string, inventories ...string) map[string]any {
	t.Helper()
	args := []string{"--host", host}
	for _, inv := range inventories {
		args = append(args, "--inventory", inv)
	}
	cmd := exec.Command("ansible-inventory", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "ANSIBLE_INVENTORY_ENABLED=ansible.builtin.ini,ansible.builtin.yaml",
		"ANSIBLE_INVENTORY_UNPARSED_FAILED=True", "ANSIBLE_INVENTORY_ANY_UNPARSED_IS_FAILED=True")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("ansible-inventory --host %s: %v", host, err)
	}
	var vars map[string]any
	if err := json.Unmarshal(out, &vars); err != nil {
		t.Fatalf("decode %s: %v", out, err)
	}
	return vars
}

// Acceptance: a followed file whose source sets ssh_user: Ansible sees
// that user for the chosen servers, through the overlay file, and only for
// them.
func TestWriteOverlayIsReadByAnsible(t *testing.T) {
	needAnsible(t, "ansible-inventory")
	lab, err := os.ReadFile(filepath.Join("..", "..", "examples", "sample-repo-2", "inventories", "lab.ini"))
	if err != nil {
		t.Fatal(err)
	}
	dir := listDir(t, map[string]string{"inventories/lab.ini": string(lab)})
	overlay := filepath.Join(dir, "overlay.yml")
	const user = "deploy'{{ x }}"
	if err := WriteOverlay(overlay, []string{"web-1", "db-1"}, user, "/keys/lab key"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(overlay)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(strings.TrimSpace(string(b)), "{") || !strings.Contains(string(b), "\nall:\n") {
		t.Errorf("overlay is not block YAML:\n%s", b)
	}
	for _, host := range []string{"web-1", "db-1"} {
		vars := hostVars(t, dir, host, "inventories/lab.ini", overlay)
		if got := unsafeText(vars["ansible_user"]); got != user {
			t.Errorf("%s: ansible_user %#v, want %q", host, vars["ansible_user"], user)
		}
		if got := unsafeText(vars["ansible_ssh_private_key_file"]); got != "/keys/lab key" {
			t.Errorf("%s: ansible_ssh_private_key_file %#v", host, vars["ansible_ssh_private_key_file"])
		}
		if vars["ansible_connection"] != "local" {
			t.Errorf("%s: the file's own variables were lost: %v", host, vars)
		}
	}
	if vars := hostVars(t, dir, "web-2", "inventories/lab.ini", overlay); vars["ansible_user"] != nil {
		t.Errorf("web-2, not chosen, got ansible_user %v", vars["ansible_user"])
	}

	onlyUser := filepath.Join(dir, "user.yml")
	if err := WriteOverlay(onlyUser, []string{"web-1"}, "deploy", ""); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(onlyUser); strings.Contains(string(b), "private_key") {
		t.Errorf("overlay names a key file it was not given:\n%s", b)
	}
	for _, bad := range []struct {
		path, user, key string
		hosts           []string
	}{
		{filepath.Join(dir, "o.json"), "deploy", "", []string{"web-1"}},
		{filepath.Join(dir, "o.yml"), "", "", []string{"web-1"}},
		{filepath.Join(dir, "o.yml"), "de\nploy", "", []string{"web-1"}},
		{filepath.Join(dir, "o.yml"), "deploy", "relative/key", []string{"web-1"}},
		{filepath.Join(dir, "o.yml"), "deploy", "", []string{"--version"}},
	} {
		if err := WriteOverlay(bad.path, bad.hosts, bad.user, bad.key); err == nil {
			t.Errorf("WriteOverlay(%q, %q, %q, %q) wrote an overlay", bad.path, bad.hosts, bad.user, bad.key)
		}
	}
}

// unsafeText is a value ansible-inventory printed, plain or marked unsafe.
func unsafeText(v any) string {
	if m, ok := v.(map[string]any); ok {
		v = m["__ansible_unsafe"]
	}
	s, _ := v.(string)
	return s
}

// Acceptance (part): the values of the inventory's secret-named
// variables, from the file and the group_vars beside it, nested ones too.
func TestInventorySecrets(t *testing.T) {
	needAnsible(t, "ansible-inventory")
	dir := listDir(t, map[string]string{
		"inventories/hosts.ini": "[web]\nweb-1 api_token=made-up-value-123 short_pass=abc greeting=hello-there\n" +
			"web-2 DB_PASSWORD='with space 1'\n\n[all:vars]\nansible_connection=local\n",
		"inventories/group_vars/web.yml": "db_secret: !unsafe 'p{{ass}}word-9'\n" +
			"app:\n  my_secret: nested-secret-1\n  plain: visible-value\n" +
			"TOKEN_LIST:\n  - list-token-1\n  - 1234567\n" +
			"my_api_key: key-value-77\nnot_hidden: something-plain\n",
		"inventories/host_vars/web-2.yml": "passphrase: host-vars-phrase\n",
	})
	secrets, err := InventorySecrets(context.Background(), ListCall{Dir: dir, File: "inventories/hosts.ini", Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"1234567", "host-vars-phrase", "key-value-77", "list-token-1", "made-up-value-123",
		"nested-secret-1", "p{{ass}}word-9", "with space 1"}
	if !slices.Equal(secrets, want) {
		t.Errorf("secrets %q, want %q", secrets, want)
	}
}

// A run's Ansible reads the group_vars and host_vars beside the
// inventory, beside the playbook and beside each play the playbook
// imports, with any playbook_vars_root; with all, beside its roles too.
// So every file of every such folder in the copy is read, each on its
// own: a value another file outranks is found too, and so is one for a
// host or group the file does not have yet (add_host, group_by), or for
// a group with no host. A file Ansible cannot read is left out, and the
// rest are still read. A vars plugin in the repository is not imported.
func TestInventorySecretsEveryVarsFolder(t *testing.T) {
	needAnsible(t, "ansible-inventory")
	marker := filepath.Join(t.TempDir(), "imported")
	dir := listDir(t, map[string]string{
		"inventories/lab.ini":                       "[web]\nweb-1 api_token=made-up-value-123\nweb-2\n\n[empty]\n\n[empty:vars]\nempty_token=empty-group-1\n",
		"inventories/group_vars/web.yml":            "web_secret: inventory-folder-1\n",
		"inventories/group_vars/web/more.yml":       "web_password: inventory-dir-1\n",
		"inventories/group_vars/os_Darwin":          "group_by_token: no-extension-1\n",
		"inventories/group_vars/README.md":          "# Notes\n\nnot: [yaml\n",
		"inventories/host_vars/web-9.example.com":   "host_secret: fqdn-host-1\n",
		"inventories/host_vars/web-9/deep/x.vars":   "deep_pass: odd-extension-1\n",
		"inventories/host_vars/web-9/.hidden.yml":   "hidden_pass: hidden-skipped-1\n",
		"inventories/host_vars/web-9/old.yml~":      "old_pass: backup-skipped-1\n",
		"inventories/host_vars/web-9/a.d/x.yml":     "dotted_pass: dotted-folder-skipped-1\n",
		"playbooks/site.yml":                        "- hosts: all\n  tasks: []\n- import_playbook: ../imported/more.yml\n",
		"playbooks/group_vars/all.yml":              "service_token: playbook-folder-1\n",
		"playbooks/group_vars/web.yml":              "web_secret: playbook-folder-wins\n",
		"playbooks/host_vars/web-2.yml":             "db_password: playbook-host-2\n",
		"playbooks/vars_plugins/repo_vars.py":       "open(" + strconv.Quote(marker) + ", 'w').close()\n",
		"imported/more.yml":                         "- hosts: web\n  tasks: []\n",
		"imported/group_vars/web.yml":               "api_token: imported-play-1\n",
		"roles/app/group_vars/all.yml":              "role_token: role-folder-1\n",
		"roles/app/tasks/group_vars/web/token.json": `{"task_token": "task-folder-1"}`,
	})
	secrets, err := InventorySecrets(context.Background(), ListCall{Dir: dir, File: "inventories/lab.ini", Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"empty-group-1", "fqdn-host-1", "imported-play-1", "inventory-dir-1", "inventory-folder-1",
		"made-up-value-123", "no-extension-1", "odd-extension-1", "playbook-folder-1", "playbook-folder-wins",
		"playbook-host-2", "role-folder-1", "task-folder-1"}
	if !slices.Equal(secrets, want) {
		t.Errorf("secrets %q, want %q", secrets, want)
	}
	if _, err := os.Stat(marker); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the repository's vars plugin was imported (%v)", err)
	}
}

// An encrypted file cannot be read without its password, and a run
// from a followed file has none (WriteVaultFile): it is left out, and the
// other files, in the same folder for the same group too, are still read.
// So is a file that holds one encrypted value.
func TestInventorySecretsBesideEncryptedFiles(t *testing.T) {
	needAnsible(t, "ansible-inventory", "ansible-vault")
	dir := listDir(t, map[string]string{
		"inventories/lab.ini":                 "[web]\nweb-1 api_token=made-up-value-123\n",
		"inventories/group_vars/all.yml":      "db_password: beside-vault-1\n",
		"inventories/group_vars/db/plain.yml": "db_secret: in-vault-folder-1\n",
		"inventories/host_vars/web-1.yml": "inline: !vault |\n" +
			"  $ANSIBLE_VAULT;1.1;AES256\n" +
			"  62313365396662343061393464336163383764373764613633653634306231386433626436623361\n" +
			"  6134333665353966363534333632666535333761666131620a663537646436643839353931376365\n" +
			"  37636134323063353632646566306565316431623537396433336230666566653035636331303035\n" +
			"  3439383539363234370a613730663566656131346362316437316336343364303536333435353966\n" +
			"  6566\n" +
			"inline_neighbour_token: beside-inline-1\n",
	})
	encrypt(t, filepath.Join(dir, "inventories", "group_vars", "web.yml"), "made-up-password-for-a-test", "web_password: vaulted-1\n")
	encrypt(t, filepath.Join(dir, "inventories", "group_vars", "db", "vault.yml"), "made-up-password-for-a-test", "vault_db_password: vaulted-2\n")
	secrets, err := InventorySecrets(context.Background(), ListCall{Dir: dir, File: "inventories/lab.ini", Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"beside-inline-1", "beside-vault-1", "in-vault-folder-1", "made-up-value-123"}; !slices.Equal(secrets, want) {
		t.Errorf("secrets %q, want %q", secrets, want)
	}
}

// A folder that is a link is read where it leads, as Ansible reads it. A
// link to a folder inside the copy adds nothing new. A link to a folder
// outside it is refused: a play imported through it would read the
// group_vars there.
func TestInventorySecretsLinks(t *testing.T) {
	needAnsible(t, "ansible-inventory")
	outside := listDir(t, map[string]string{"group_vars/web.yml": "api_token: outside-folder-1\n", "site.yml": "- hosts: all\n  tasks: []\n"})
	dir := listDir(t, map[string]string{"inventories/lab.ini": "[web]\nweb-1\n", "playbooks/group_vars/all.yml": "app_secret: inside-1\n"})
	for link, target := range map[string]string{"inventories/group_vars": filepath.Join(outside, "group_vars"), "again": "playbooks", "broken": "nowhere"} {
		if err := os.Symlink(target, filepath.Join(dir, filepath.FromSlash(link))); err != nil {
			t.Fatal(err)
		}
	}
	call := ListCall{Dir: dir, File: "inventories/lab.ini", Timeout: time.Minute}
	secrets, err := InventorySecrets(context.Background(), call)
	if want := []string{"inside-1", "outside-folder-1"}; err != nil || !slices.Equal(secrets, want) {
		t.Errorf("secrets %q (%v), want %q", secrets, err, want)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "playbooks", "shared")); err != nil {
		t.Fatal(err)
	}
	_, err = InventorySecrets(context.Background(), call)
	if ol, ok := errors.AsType[*OutsideLinkError](err); !ok || ol.Path != "playbooks/shared" {
		t.Errorf("err %v, want an *OutsideLinkError for playbooks/shared", err)
	}
}

// A repository's ansible.cfg can limit the plugin that reads group_vars
// and host_vars to one stage of a run, task or inventory; a run then
// still reads the files, at that stage. Whatever the stage and
// run_vars_plugins say, the files are read for their secrets. Found in
// review with stage = task.
func TestInventorySecretsAnyStage(t *testing.T) {
	needAnsible(t, "ansible-inventory")
	for _, stage := range []string{"task", "inventory", "all", ""} {
		for _, run := range []string{"demand", "start"} {
			cfg := "[defaults]\nrun_vars_plugins = " + run + "\n"
			if stage != "" {
				cfg += "\n[vars_host_group_vars]\nstage = " + stage + "\n"
			}
			dir := listDir(t, map[string]string{
				"ansible.cfg":                    cfg,
				"inventories/lab.ini":            "[web]\nweb-1\n",
				"inventories/group_vars/web.yml": "api_token: staged-value-1\n",
				"playbooks/host_vars/web-1.yml":  "db_password: staged-value-2\n",
			})
			secrets, err := InventorySecrets(context.Background(), ListCall{Dir: dir, File: "inventories/lab.ini",
				Config: filepath.Join(dir, "ansible.cfg"), Timeout: time.Minute})
			if want := []string{"staged-value-1", "staged-value-2"}; err != nil || !slices.Equal(secrets, want) {
				t.Errorf("stage %q, run_vars_plugins %s: secrets %q (%v), want %q", stage, run, secrets, err, want)
			}
		}
	}
}

// Ansible reads a group's folder of files to any depth, so the read has
// no depth past which it skips a file. A link that loops ends. A
// group_vars folder inside a folder a group's files skip, such as one
// named x.d, is read too: it is the one beside a playbook in x.d. Found
// in review with a file 34 folders down.
func TestInventorySecretsDeepFolders(t *testing.T) {
	needAnsible(t, "ansible-inventory")
	deep := "inventories/group_vars/web/" + strings.Repeat("d/", 64) + "token.yml"
	dir := listDir(t, map[string]string{
		"inventories/lab.ini": "[web]\nweb-1\n",
		deep:                  "api_token: sixty-four-down-1\n",
		"inventories/group_vars/web/x.d/play.yml":         "- hosts: all\n  tasks: []\n",
		"inventories/group_vars/web/x.d/group_vars/all":   "nested_secret: beside-a-play-1\n",
		"inventories/group_vars/web/x.d/skipped/more.yml": "skipped_secret: not-read-1\n",
	})
	if err := os.Symlink("..", filepath.Join(dir, "inventories", "group_vars", "web", "loop")); err != nil {
		t.Fatal(err)
	}
	secrets, err := InventorySecrets(context.Background(), ListCall{Dir: dir, File: "inventories/lab.ini", Timeout: time.Minute})
	if want := []string{"beside-a-play-1", "sixty-four-down-1"}; err != nil || !slices.Equal(secrets, want) {
		t.Errorf("secrets %q (%v), want %q", secrets, err, want)
	}
}

// A folder of a group's files that cannot be listed fails the read:
// Ansible may still open a file in it by name, so its values could not be
// hidden. So does one reached through a link, which the read follows
// where Ansible does.
func TestInventorySecretsUnreadableFolder(t *testing.T) {
	needAnsible(t, "ansible-inventory")
	for _, tc := range []struct{ folder, link string }{
		{folder: "inventories/group_vars"},
		{folder: "inventories/group_vars/web"},
		{folder: "inventories/group_vars", link: "inventories/group_vars"},
		{folder: "inventories/group_vars/web", link: "inventories/group_vars/web"},
	} {
		dir := listDir(t, map[string]string{
			"inventories/lab.ini":              "[web]\nweb-1\n",
			"inventories/group_vars/web/a.yml": "api_token: unlisted-value-1\n",
		})
		p := filepath.Join(dir, filepath.FromSlash(tc.folder))
		if tc.link != "" {
			// The folder moves out of the copy, and a link takes its place.
			moved := filepath.Join(t.TempDir(), "moved")
			if err := os.Rename(p, moved); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(moved, filepath.Join(dir, filepath.FromSlash(tc.link))); err != nil {
				t.Fatal(err)
			}
			p = moved
		}
		// Search, not read: a file can be opened by its name, and the
		// folder cannot be listed.
		if err := os.Chmod(p, 0o311); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(p, 0o755) })
		if _, err := os.ReadDir(p); err == nil {
			t.Skip("this user can list a folder it may not read")
		}
		secrets, err := InventorySecrets(context.Background(), ListCall{Dir: dir, File: "inventories/lab.ini", Timeout: time.Minute})
		if err == nil {
			t.Errorf("%s (link %q) cannot be listed, and the read gave %q with no error", tc.folder, tc.link, secrets)
		}
	}
}

// Ansible opens group_vars and host_vars by name through the file
// system. A volume that folds case, as a Mac's does by default, finds
// Group_Vars, HOST_VARS, hoﬆ_vars ("ﬆ" folds to "st") or group_varſ for
// those names, so a run reads them, and so does the read of its secrets.
// A volume that does not fold case finds none of them, and neither the
// run nor the read takes their values. group_vars.old is never one of
// them. Found in review with Group_Vars.
func TestInventorySecretsFolderNameAsTheVolumeFindsIt(t *testing.T) {
	needAnsible(t, "ansible-inventory")
	folders := []struct{ folder, opens, value string }{
		{"playbooks/Group_Vars", "group_vars", "mixed-case-1"},
		{"inventories/HOST_VARS", "host_vars", "upper-case-2"},
		{"shared/hoﬆ_vars", "host_vars", "folded-ligature-3"},
		{"shared/group_varſ", "group_vars", "folded-long-s-4"},
	}
	files := map[string]string{
		"inventories/lab.ini":              "[web]\nweb-1\n",
		"inventories/group_vars/all.yml":   "app_token: exact-name-0\n",
		"playbooks/group_vars.old/web.yml": "old_token: never-read-5\n",
	}
	for _, f := range folders {
		files[f.folder+"/web-1.yml"] = "api_token: " + f.value + "\n"
	}
	dir := listDir(t, files)
	want := []string{"exact-name-0"}
	for _, f := range folders {
		// What Ansible opens: the name, through this volume.
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(filepath.Dir(f.folder)), f.opens)); err == nil {
			want = append(want, f.value)
		}
	}
	slices.Sort(want)
	t.Logf("this volume finds %d of the %d folders", len(want)-1, len(folders))
	secrets, err := InventorySecrets(context.Background(), ListCall{Dir: dir, File: "inventories/lab.ini", Timeout: time.Minute})
	if err != nil || !slices.Equal(secrets, want) {
		t.Errorf("secrets %q (%v), want %q", secrets, err, want)
	}
}

func TestSecretName(t *testing.T) {
	for name, want := range map[string]bool{
		"api_token": true, "DB_PASSWORD": true, "passphrase": true, "my_secret": true, "service_api_key": true,
		"greeting": false, "ansible_user": false, "apikey": false, "key": false,
	} {
		if got := SecretName(name); got != want {
			t.Errorf("SecretName(%q) = %v, want %v", name, got, want)
		}
	}
}
