package sandbox

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"mangest/internal/ansible"
)

var readSSHHostKey = base64.StdEncoding.EncodeToString([]byte("made-up host key for read tests"))

func TestReadSSHUnitSpec(t *testing.T) {
	key := "/run/credentials/mangest-run@00123.service/run_ssh"
	for op, tail := range map[string][]string{
		"ssh_ping":  {"--module-name", "ansible.builtin.ping"},
		"ssh_setup": {"--module-name", "ansible.builtin.setup", "--args", ansible.SetupArgs},
		"ssh_sudo":  {"--module-name", "ansible.builtin.command", "--args", "id -u", "--become", "--become-method", "sudo", "--become-user", "root"},
	} {
		b, err := json.Marshal(Spec{Read: &readSpec{Op: op, Instance: "00123"}})
		if err != nil {
			t.Fatal(err)
		}
		argv, env, err := decodeSpec(b)
		want := append([]string{"/usr/bin/ansible", "*", "--inventory", "/work/ro/inventory.json", "--private-key", key}, tail...)
		if err != nil || !slices.Equal(argv, want) {
			t.Fatalf("%s: argv %q, %v", op, argv, err)
		}
		seen := map[string]bool{}
		for _, v := range env {
			k, _, _ := strings.Cut(v, "=")
			if seen[k] {
				t.Errorf("%s: %s is set twice; syscall.Exec keeps both", op, k)
			}
			seen[k] = true
		}
		for _, k := range []string{"ANSIBLE_REMOTE_TEMP", "ANSIBLE_VAULT_PASSWORD_FILE"} {
			if seen[k] {
				t.Errorf("%s: %s is set", op, k)
			}
		}
		for _, v := range []string{"ANSIBLE_CONFIG=/work/ro/ansible.cfg",
			"ANSIBLE_BECOME=" + strconv.FormatBool(op == "ssh_sudo"), "ANSIBLE_HOST_KEY_CHECKING=True",
			"ANSIBLE_INVENTORY_ENABLED=yaml", "ANSIBLE_CALLBACKS_ENABLED=json", "ANSIBLE_LOG_PATH=/dev/null",
			"ANSIBLE_ASK_PASS=False", "ANSIBLE_BECOME_ASK_PASS=False", "HOME=/tmp/home", "ANSIBLE_LOCAL_TEMP=/tmp/ansible"} {
			if !slices.Contains(env, v) {
				t.Errorf("%s: env lacks %s", op, v)
			}
		}
		var ssh string
		for _, v := range env {
			if s, ok := strings.CutPrefix(v, "ANSIBLE_SSH_ARGS="); ok {
				ssh = s
			}
		}
		for _, o := range []string{"StrictHostKeyChecking=yes", `UserKnownHostsFile="/work/ro/known_hosts"`, "GlobalKnownHostsFile=/dev/null",
			"KnownHostsCommand=none", "UpdateHostKeys=no", "IdentitiesOnly=yes", "BatchMode=yes"} {
			if !strings.Contains(ssh, o) {
				t.Errorf("%s: ssh args %q lack %s", op, ssh, o)
			}
		}
	}
}

func TestReadSSHSpecRejectsOpenOrMixed(t *testing.T) {
	ssh := func(i string) *readSpec { return &readSpec{Op: "ssh_ping", Instance: i} }
	for _, s := range []Spec{
		{Read: ssh("")},
		{Read: ssh("1")},
		{Read: ssh("123")},
		{Read: ssh("00")},
		{Read: ssh("00a1")},
		{Read: ssh("00/../1")},
		{Read: ssh("001 ")},
		{Read: &readSpec{Op: "ssh_ping", Instance: "001", File: "hosts.ini"}},
		{Read: &readSpec{Op: "ssh_ping", Instance: "001", Other: true}},
		{Read: &readSpec{Op: "ssh_ping", Instance: "001", Play: "p.yml"}},
		{Read: &readSpec{Op: "ssh_ping", Instance: "001", Overlay: true}},
		{Read: ssh("001"), Config: true},
		{Read: ssh("001"), SSH: true},
		{Read: ssh("001"), CredentialRun: 1, SecretVars: true},
		{Read: ssh("001"), Playbook: "p.yml"},
		{Read: &readSpec{Op: "ssh_command", Instance: "001"}},
		{Read: &readSpec{Op: "ssh_shell", Instance: "001"}},
		{Read: &readSpec{Op: "ping", Instance: "001", File: "hosts.ini"}},
		{Read: &readSpec{Op: "setup", Instance: "001", File: "hosts.ini"}},
		{Read: &readSpec{Op: "inventory", Instance: "001", File: "hosts.ini"}},
		{Read: &readSpec{Op: "targets", Instance: "001", Play: "p.yml"}},
	} {
		b, _ := json.Marshal(s)
		if _, _, err := decodeSpec(b); err == nil {
			t.Errorf("accepted %s", b)
		}
	}
	b, _ := json.Marshal(Spec{Read: ssh("001")})
	for _, key := range []string{`"args":["-a","rm -rf /"],`, `"private_key":"/etc/shadow",`, `"op":"ssh_sudo",`} {
		raw := strings.Replace(string(b), `"op":`, key+`"op":`, 1)
		if _, _, err := decodeSpec([]byte(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}

func TestReadSSHModuleRefusesBeforeUnit(t *testing.T) {
	data := t.TempDir()
	reads := &Reads{DataDir: data, Manager: &Systemd{GroupID: os.Getgid(), Control: func(context.Context, ...string) (string, error) {
		t.Fatal("unexpected unit")
		return "", nil
	}}}
	host := ansible.Host{Name: "web-1", Connection: ansible.ConnectionSSH, Address: "192.0.2.10", User: "deploy", Port: 22}
	known := []byte("192.0.2.10 ssh-ed25519 " + readSSHHostKey + "\n")
	const key = "synthetic key text, not a key"
	ping := ansible.ModuleCall{Host: host, Module: "ansible.builtin.ping"}
	sudo := ansible.ModuleCall{Host: host, Module: "ansible.builtin.command", Args: ansible.SudoCheckArgs, Become: true}
	with := func(c ansible.ModuleCall, f func(*ansible.ModuleCall)) ansible.ModuleCall { f(&c); return c }
	type tc struct {
		name  string
		call  ansible.ModuleCall
		key   string
		known []byte
		want  error
	}
	cases := []tc{
		{"repository file", with(ping, func(c *ansible.ModuleCall) { c.File = &ansible.FileInventory{Dir: data, Path: "hosts.ini"} }), key, known, ErrReadCredentials},
		{"local", with(ping, func(c *ansible.ModuleCall) { c.Host.Connection = ansible.ConnectionLocal }), key, known, ErrReadCredentials},
		{"key path", with(ping, func(c *ansible.ModuleCall) { c.Host.KeyFile = "/home/me/.ssh/id_ed25519" }), key, known, ErrReadCredentials},
		{"groups", with(ping, func(c *ansible.ModuleCall) { c.Host.Groups = []string{"web"} }), key, known, ErrReadCredentials},
		{"sudo password", with(sudo, func(c *ansible.ModuleCall) { c.BecomePasswordFile = "/tmp/pass" }), key, known, ErrReadCredentials},
		{"no key", ping, "", known, ErrReadCredentials},
		{"key with NUL", ping, "a\x00b", known, ErrReadCredentials},
		{"key too large", ping, strings.Repeat("k", maxReadKey+1), known, ErrReadCredentials},
		{"option user", with(ping, func(c *ansible.ModuleCall) { c.Host.User = "-oProxyCommand=x" }), key, known, ErrReadCredentials},
		{"no user", with(ping, func(c *ansible.ModuleCall) { c.Host.User = "" }), key, known, ErrReadCredentials},
		{"option address", with(ping, func(c *ansible.ModuleCall) { c.Host.Address = "-oProxyCommand=x" }), key, known, ErrReadCredentials},
		{"spaced address", with(ping, func(c *ansible.ModuleCall) { c.Host.Address = "192.0.2.10 x" }), key, known, ErrReadCredentials},
		{"option name", with(ping, func(c *ansible.ModuleCall) { c.Host.Name = "-x" }), key, known, ErrReadCredentials},
		{"port 0", with(ping, func(c *ansible.ModuleCall) { c.Host.Port = 0 }), key, known, ErrReadCredentials},
		{"port too large", with(ping, func(c *ansible.ModuleCall) { c.Host.Port = 65536 }), key, known, ErrReadCredentials},
		{"no host key", ping, key, nil, ErrReadCredentials},
		{"other host's key", ping, key, []byte("192.0.2.11 ssh-ed25519 " + readSSHHostKey + "\n"), ErrReadCredentials},
		{"other port's key", ping, key, []byte("[192.0.2.10]:2222 ssh-ed25519 " + readSSHHostKey + "\n"), ErrReadCredentials},
		{"two keys", ping, key, append(append([]byte{}, known...), known...), ErrReadCredentials},
		{"marker", ping, key, []byte("@cert-authority 192.0.2.10 ssh-ed25519 " + readSSHHostKey + "\n"), ErrReadCredentials},
		{"pattern", ping, key, []byte("* ssh-ed25519 " + readSSHHostKey + "\n"), ErrReadCredentials},
		{"host list", ping, key, []byte("192.0.2.10,192.0.2.11 ssh-ed25519 " + readSSHHostKey + "\n"), ErrReadCredentials},
		{"no newline", ping, key, []byte("192.0.2.10 ssh-ed25519 " + readSSHHostKey), ErrReadCredentials},
		{"comment", ping, key, []byte("192.0.2.10 ssh-ed25519 " + readSSHHostKey + " me@there\n"), ErrReadCredentials},
		{"bad base64", ping, key, []byte("192.0.2.10 ssh-ed25519 !!!\n"), ErrReadCredentials},
		{"ping arguments", with(ping, func(c *ansible.ModuleCall) { c.Args = "data=crash" }), key, known, ErrReadIsolation},
		{"ping with sudo", with(ping, func(c *ansible.ModuleCall) { c.Become = true }), key, known, ErrReadIsolation},
		{"setup with sudo", ansible.ModuleCall{Host: host, Module: "ansible.builtin.setup", Args: ansible.SetupArgs, Become: true}, key, known, ErrReadIsolation},
		{"setup other facts", ansible.ModuleCall{Host: host, Module: "ansible.builtin.setup", Args: "filter=*"}, key, known, ErrReadIsolation},
		{"id without sudo", with(sudo, func(c *ansible.ModuleCall) { c.Become = false }), key, known, ErrReadIsolation},
		{"other command", with(sudo, func(c *ansible.ModuleCall) { c.Args = "cat /etc/shadow" }), key, known, ErrReadIsolation},
		{"shell", with(sudo, func(c *ansible.ModuleCall) { c.Module = "ansible.builtin.shell" }), key, known, ErrReadIsolation},
		{"raw", ansible.ModuleCall{Host: host, Module: "ansible.builtin.raw", Args: "id"}, key, known, ErrReadIsolation},
	}
	for _, c := range cases {
		_, err := reads.SSHModule(t.Context(), c.call, c.key, c.known)
		if !errors.Is(err, c.want) || !errors.Is(err, ErrReadIsolation) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
	if _, err := os.Lstat(filepath.Join(data, "runs")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused check reserved a scratch instance: %v", err)
	}
}

// A key must never reach a credential-free read, and an ssh check never a
// repository.
func TestReadRunPairsKeysWithSSHChecks(t *testing.T) {
	data := t.TempDir()
	reads := &Reads{DataDir: data, Manager: &Systemd{GroupID: os.Getgid(), Control: func(context.Context, ...string) (string, error) {
		t.Fatal("unexpected unit")
		return "", nil
	}}}
	none := func(string, string) error { t.Fatal("unexpected inputs"); return nil }
	for _, c := range []struct {
		src, key string
		spec     Spec
	}{
		{data, "key", Spec{Read: &readSpec{Op: "inventory", File: "hosts.ini"}}},
		{data, "key", Spec{Read: &readSpec{Op: "ping", File: "hosts.ini"}}},
		{"", "", Spec{Read: &readSpec{Op: "ssh_ping"}}},
		{data, "key", Spec{Read: &readSpec{Op: "ssh_ping"}}},
		{"", "key", Spec{Read: &readSpec{Op: "ssh_ping", Instance: "001"}}},
		{"", "key", Spec{}},
		{data, "", Spec{Read: &readSpec{Op: "ssh_keyscan", Host: "192.0.2.10", Port: 22}}},
		{"", "key", Spec{Read: &readSpec{Op: "ssh_keyscan", Host: "192.0.2.10", Port: 22}}},
		{"", "", Spec{Read: &readSpec{Op: "ssh_keyscan", Instance: "001", Host: "192.0.2.10", Port: 22}}},
	} {
		if _, _, err := reads.run(t.Context(), 0, c.src, c.spec, none, c.key); !errors.Is(err, ErrReadIsolation) {
			t.Errorf("%+v: %v", c, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(data, "runs")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused read reserved a scratch instance: %v", err)
	}
}

func TestReadSSHKeyscanSpecValidation(t *testing.T) {
	b, err := json.Marshal(Spec{Read: &readSpec{Op: "ssh_keyscan", Host: "192.0.2.10", Port: 2222}})
	if err != nil {
		t.Fatal(err)
	}
	argv, env, err := decodeSpec(b)
	want := []string{"/usr/bin/ssh-keyscan", "-p", "2222", "-T", "10", "--", "192.0.2.10"}
	if err != nil || !slices.Equal(argv, want) {
		t.Fatalf("argv = %q, %v; want %q", argv, err, want)
	}
	if len(env) == 0 {
		t.Fatal("empty env")
	}
	for _, bad := range []Spec{
		{Read: &readSpec{Op: "ssh_keyscan", Host: "", Port: 22}},
		{Read: &readSpec{Op: "ssh_keyscan", Host: "-oProxyCommand=x", Port: 22}},
		{Read: &readSpec{Op: "ssh_keyscan", Host: "192.0.2.10 x", Port: 22}},
		{Read: &readSpec{Op: "ssh_keyscan", Host: "192.0.2.10", Port: 0}},
		{Read: &readSpec{Op: "ssh_keyscan", Host: "192.0.2.10", Port: 65536}},
		{Read: &readSpec{Op: "ssh_keyscan", Host: "192.0.2.10", Port: 22, Instance: "001"}},
		{Read: &readSpec{Op: "ssh_keyscan", Host: "192.0.2.10", Port: 22, File: "hosts.ini"}},
		{Read: &readSpec{Op: "ssh_keyscan", Host: "192.0.2.10", Port: 22, Other: true}},
		{Read: &readSpec{Op: "ssh_keyscan", Host: "192.0.2.10", Port: 22, Play: "p.yml"}},
		{Read: &readSpec{Op: "ssh_keyscan", Host: "192.0.2.10", Port: 22, Overlay: true}},
		{Read: &readSpec{Op: "ssh_keyscan", Host: "192.0.2.10", Port: 22}, Config: true},
		{Read: &readSpec{Op: "ssh_ping", Instance: "001", Host: "192.0.2.10", Port: 22}},
	} {
		raw, _ := json.Marshal(bad)
		if _, _, err := decodeSpec(raw); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	data := t.TempDir()
	reads := &Reads{DataDir: data, Manager: &Systemd{GroupID: os.Getgid(), Control: func(context.Context, ...string) (string, error) {
		t.Fatal("unexpected unit")
		return "", nil
	}}}
	for _, tc := range []struct {
		host string
		port int
	}{
		{"", 22},
		{"-oProxyCommand=x", 22},
		{"192.0.2.10", 0},
		{"192.0.2.10", 65536},
	} {
		if _, err := reads.SSHKeyscan(t.Context(), tc.host, tc.port); !errors.Is(err, ErrReadIsolation) {
			t.Errorf("SSHKeyscan(%q, %d): %v", tc.host, tc.port, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(data, "runs")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused keyscan reserved a scratch instance: %v", err)
	}
}
