package ansible

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"mangest/internal/ansible/ansibletest"
)

func TestMain(m *testing.M) { os.Exit(ansibletest.Main(m)) }

func needAnsible(t *testing.T, tools ...string) {
	t.Helper()
	for _, tool := range append([]string{"ansible"}, tools...) {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s is not on PATH. mangest needs Ansible, and this test runs it against this machine", tool)
		}
	}
}

func TestUnitInventoryOnlyOverridesLocalTemp(t *testing.T) {
	hosts := []Host{
		{Name: "here", Connection: ConnectionLocal},
		{Name: "away", Connection: ConnectionSSH, Address: "192.0.2.10", Port: 22, KeyFile: "/nonexistent/fixture"},
	}
	for name, build := range map[string]func([]Host) ([]byte, error){"direct": Inventory, "unit": UnitInventory} {
		data, err := build(hosts)
		if err != nil {
			t.Fatal(err)
		}
		var inv struct {
			All struct{ Hosts map[string]map[string]any }
		}
		if err := json.Unmarshal(data, &inv); err != nil {
			t.Fatal(err)
		}
		for _, host := range hosts {
			vars := inv.All.Hosts[host.Name]
			if vars["ansible_connection"] != host.Connection {
				t.Errorf("%s: wrong connection for %s", name, host.Name)
			}
			_, set := vars["ansible_remote_tmp"]
			if set != (name == "unit" && host.Connection == ConnectionLocal) {
				t.Errorf("%s: %s ansible_remote_tmp set = %t", name, host.Name, set)
			}
		}
	}
}

func TestInventoryIsReadByAnsible(t *testing.T) {
	needAnsible(t, "ansible-inventory")
	inv, err := Inventory([]Host{
		{Name: "this-machine", Connection: ConnectionLocal, Groups: []string{"demo", "web"}},
		{Name: "web-2", Connection: ConnectionSSH, Address: "192.0.2.10", User: "deploy", Port: 2222,
			KeyFile: "/keys/100% id $x with space", Groups: []string{"web"}},
		{Name: "db-1", Connection: ConnectionSSH, Address: "db.example.test", User: "ops", Port: 22, KeyFile: "/k"},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "inventory.json")
	if err := os.WriteFile(path, inv, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("ansible-inventory", "--inventory", path, "--list")
	cmd.Env = append(os.Environ(), "ANSIBLE_INVENTORY_ENABLED=yaml", "ANSIBLE_NOCOLOR=1")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("ansible-inventory: %v\n%s", err, inv)
	}
	var list struct {
		Meta struct {
			HostVars map[string]map[string]any `json:"hostvars"`
		} `json:"_meta"`
		Web  struct{ Hosts []string } `json:"web"`
		Demo struct{ Hosts []string } `json:"demo"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		t.Fatalf("decode %s: %v", out, err)
	}
	local := list.Meta.HostVars["this-machine"]
	if local["ansible_connection"] != "local" || local["ansible_python_interpreter"] != "auto_silent" {
		t.Errorf("this-machine vars %v", local)
	}
	ssh := list.Meta.HostVars["web-2"]
	// The key path as ssh reads it: %% is one percent sign.
	want := map[string]any{
		"ansible_connection": "ssh", "ansible_host": "192.0.2.10", "ansible_user": "deploy",
		"ansible_port": float64(2222), "ansible_ssh_private_key_file": "/keys/100%% id $x with space",
	}
	for k, v := range want {
		if ssh[k] != v {
			t.Errorf("web-2 %s = %v, want %v", k, ssh[k], v)
		}
	}
	if got := strings.Join(list.Web.Hosts, ","); got != "this-machine,web-2" {
		t.Errorf("group web holds %q", got)
	}
	if got := strings.Join(list.Demo.Hosts, ","); got != "this-machine" {
		t.Errorf("group demo holds %q", got)
	}
	if _, ok := list.Meta.HostVars["db-1"]; !ok {
		t.Error("db-1, in no group, is missing")
	}
}

func TestInventoryRefusesBadHosts(t *testing.T) {
	ssh := func(key string) []Host {
		return []Host{{Name: "a", Connection: ConnectionSSH, Address: "192.0.2.10", User: "deploy", Port: 22, KeyFile: key}}
	}
	for name, hosts := range map[string][]Host{
		"no name":                 {{Connection: ConnectionLocal}},
		"twice":                   {{Name: "a", Connection: ConnectionLocal}, {Name: "a", Connection: ConnectionLocal}},
		"bad connection":          {{Name: "a", Connection: "winrm"}},
		"empty connecton":         {{Name: "a"}},
		"no key file":             ssh(""),
		"relative key file":       ssh("keys/id"),
		"key file with quote":     ssh(`/keys/a"b`),
		"key file with backslash": ssh(`/keys/a\b`),
		"key file with ${":        ssh("/keys/${HOME}"),
		"key file with {{":        ssh("/keys/{{ x }}"),
		"key file with {%":        ssh("/keys/{% x %}"),
		"key file with {#":        ssh("/keys/{# x #}"),
		"key file with newline":   ssh("/keys/a\nb"),
	} {
		if _, err := Inventory(hosts); err == nil {
			t.Errorf("%s: Inventory accepted it", name)
		}
	}
}

func knownHostsIn(t *testing.T) string {
	return filepath.Join(t.TempDir(), "known_hosts")
}

func TestRunModulePingsThisMachine(t *testing.T) {
	needAnsible(t)
	res, err := RunModule(context.Background(), ModuleCall{
		Host:           Host{Name: "this-machine", Connection: ConnectionLocal},
		Module:         "ansible.builtin.ping",
		KnownHostsFile: knownHostsIn(t),
	})
	if err != nil {
		t.Fatalf("RunModule: %v (output %s)", err, res.Output)
	}
	if res.ExitCode != 0 || res.Host == nil || res.Host.Ping != "pong" || res.Host.Failed || res.Host.Unreachable {
		t.Fatalf("result %+v, host %+v", res, res.Host)
	}
}

// The stand-in reports what it was started with: whether standard input is
// a terminal, how many bytes it held, whether a controlling terminal can be
// opened, and the settings mangest relies on.
func TestRunModuleHasNoTerminalAndEmptyInput(t *testing.T) {
	report := filepath.Join(t.TempDir(), "report")
	ansibletest.StandIn(t, "ansible", `#!/bin/sh
if [ -t 0 ]; then t=yes; else t=no; fi
n=$(cat | wc -c | tr -d ' ')
if (: </dev/tty) 2>/dev/null; then tty=yes; else tty=no; fi
{
  echo "stdin_terminal=$t"
  echo "stdin_bytes=$n"
  echo "dev_tty=$tty"
  echo "callback=$ANSIBLE_STDOUT_CALLBACK"
  echo "load_callbacks=$ANSIBLE_LOAD_CALLBACK_PLUGINS"
  echo "nocolor=$ANSIBLE_NOCOLOR"
  echo "host_key_checking=$ANSIBLE_HOST_KEY_CHECKING"
  echo "inventory_enabled=$ANSIBLE_INVENTORY_ENABLED"
  echo "args=$*"
} > `+ansibletest.Quote(report)+`
`)
	res, err := RunModule(context.Background(), ModuleCall{
		Host:           Host{Name: "web-1", Connection: ConnectionLocal},
		Module:         "ansible.builtin.command",
		Args:           "id -u",
		Become:         true,
		KnownHostsFile: knownHostsIn(t),
	})
	if err != nil {
		t.Fatalf("RunModule: %v", err)
	}
	if res.Host != nil {
		t.Errorf("a stand-in that printed nothing gave a result: %+v", res.Host)
	}
	b, err := os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	for _, want := range []string{
		"stdin_terminal=no\n", "stdin_bytes=0\n", "dev_tty=no\n",
		"callback=json\n", "load_callbacks=1\n", "nocolor=1\n",
		"host_key_checking=True\n", "inventory_enabled=yaml\n",
		" --module-name ansible.builtin.command --args id -u --become --become-method sudo --become-user root\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("report lacks %q:\n%s", want, got)
		}
	}
	if !strings.HasPrefix(strings.SplitN(got, "args=", 2)[1], "all --inventory /") {
		t.Errorf("args do not start with the host pattern and an absolute inventory path:\n%s", got)
	}
}

// Privilege escalation is set for every call, on or off, so an ansible.cfg
// or an environment that switches it on by default cannot reach a call
// that does not ask for it.
func TestRunModuleSetsBecomeEitherWay(t *testing.T) {
	report := filepath.Join(t.TempDir(), "report")
	ansibletest.StandIn(t, "ansible", `#!/bin/sh
printf 'become=%s args=%s\n' "$ANSIBLE_BECOME" "$*" > `+ansibletest.Quote(report)+`
`)
	t.Setenv("ANSIBLE_BECOME", "True")
	for _, become := range []bool{false, true} {
		_, err := RunModule(context.Background(), ModuleCall{
			Host:           Host{Name: "web-1", Connection: ConnectionLocal},
			Module:         "ansible.builtin.ping",
			Become:         become,
			KnownHostsFile: knownHostsIn(t),
		})
		if err != nil {
			t.Fatalf("RunModule: %v", err)
		}
		b, err := os.ReadFile(report)
		if err != nil {
			t.Fatal(err)
		}
		got := string(b)
		wantEnv := "become=" + strconv.FormatBool(become) + " "
		if !strings.HasPrefix(got, wantEnv) || strings.Contains(got, "--become") != become {
			t.Errorf("Become %v: the stand-in got %q", become, got)
		}
	}
}

// Ansible's privilege escalation switched on by default, from the
// environment or an ansible.cfg, does not reach a call that does not ask
// for it: a ping through sudo would test sudo instead of Python. This runs
// the real Ansible against this machine with a stand-in sudo, which a call
// that does ask for privilege escalation reaches.
func TestRunModuleBecomesOnlyWhenAsked(t *testing.T) {
	needAnsible(t)
	for name, config := range map[string]bool{"environment": false, "ansible.cfg": true} {
		t.Run(name, func(t *testing.T) {
			sudo := ansibletest.BecomeByDefault(t, config)
			call := ModuleCall{
				Host:           Host{Name: "this-machine", Connection: ConnectionLocal},
				Module:         "ansible.builtin.ping",
				KnownHostsFile: knownHostsIn(t),
			}
			res, err := RunModule(context.Background(), call)
			if err != nil {
				t.Fatalf("RunModule: %v (output %s)", err, res.Output)
			}
			if res.ExitCode != 0 || res.Host == nil || res.Host.Ping != "pong" {
				t.Errorf("ping that did not ask for sudo: result %+v, host %+v", res, res.Host)
			}
			if calls := sudo.Calls(t); len(calls) != 0 {
				t.Errorf("a ping that did not ask for sudo ran it: %q", calls)
			}

			call.Become = true
			res, err = RunModule(context.Background(), call)
			if err != nil {
				t.Fatalf("RunModule: %v (output %s)", err, res.Output)
			}
			if res.Host != nil && res.Host.Ping == "pong" {
				t.Errorf("ping that asked for sudo passed past a sudo that refuses: %+v", res.Host)
			}
			if calls := sudo.Calls(t); len(calls) == 0 {
				t.Error("a ping that asked for sudo never reached the stand-in sudo")
			}
		})
	}
}

func TestRunModuleWithoutAnsible(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	_, err := RunModule(context.Background(), ModuleCall{
		Host: Host{Name: "a", Connection: ConnectionLocal}, Module: "ansible.builtin.ping", KnownHostsFile: knownHostsIn(t),
	})
	if !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("err %v, want ErrNotInstalled", err)
	}
}

func processGone(pid int, within time.Duration) bool {
	deadline := time.Now().Add(within)
	for {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestRunModuleStopsAHangingAnsibleAndItsChildren(t *testing.T) {
	fake := ansibletest.FakeAnsible(t, ansibletest.Reply{Hang: true}, ansibletest.Reply{})
	limit := time.Second
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()

	start := time.Now()
	res, err := RunModule(ctx, ModuleCall{
		Host: Host{Name: "web-1", Connection: ConnectionLocal}, Module: "ansible.builtin.ping", KnownHostsFile: knownHostsIn(t),
	})
	took := time.Since(start)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err %v, want the context's deadline", err)
	}
	if res.ExitCode != -1 || res.Host != nil {
		t.Errorf("result %+v, want no exit status and no host result", res)
	}
	if took > limit+waitDelay {
		t.Errorf("RunModule took %v with a limit of %v", took, limit)
	}
	pid := fake.Child(t, "ping")
	if pid == 0 {
		t.Fatal("the stand-in did not start its child")
	}
	if !processGone(pid, 5*time.Second) {
		syscall.Kill(pid, syscall.SIGKILL)
		t.Errorf("the stand-in's child %d is still running", pid)
	}
}

// A real Ansible run against an ssh host, with a stand-in ssh that notes
// its arguments and refuses the connection. It shows the ssh options reach
// ssh, and opens no connection.
func TestSSHOptionsReachSSH(t *testing.T) {
	needAnsible(t)
	// An inherited setting naming another ssh must not win over the
	// stand-in: Ansible would run that program instead.
	t.Setenv("ANSIBLE_SSH_EXECUTABLE", "/usr/bin/false")
	argv := filepath.Join(t.TempDir(), "argv")
	standIn := filepath.Join(ansibletest.StandIn(t, "ssh", `#!/bin/sh
printf '%s\n' "$@" > `+ansibletest.Quote(argv)+`
echo "ssh: connect to host 192.0.2.10 port 2222: Connection refused" >&2
exit 255
`), "ssh")
	if p, err := exec.LookPath("ssh"); err != nil || p != standIn {
		t.Fatalf("ssh resolves to %q (%v), not the stand-in; stopping before anything connects", p, err)
	}
	if p := os.Getenv("ANSIBLE_SSH_EXECUTABLE"); p != standIn {
		t.Fatalf("Ansible's ssh is %q, not the stand-in; stopping before anything connects", p)
	}
	// A data folder path and a key path with a space, a quote and a
	// percent sign.
	knownHosts := filepath.Join(t.TempDir(), "my data's 100%", "known_hosts")
	key := filepath.Join(t.TempDir(), "100% it's $x", "id_ed25519")

	res, err := RunModule(context.Background(), ModuleCall{
		Host:   Host{Name: "web-1", Connection: ConnectionSSH, Address: "192.0.2.10", User: "deploy", Port: 2222, KeyFile: key},
		Module: "ansible.builtin.ping", KnownHostsFile: knownHosts,
	})
	if err != nil {
		t.Fatalf("RunModule: %v", err)
	}
	if res.Host == nil || !res.Host.Unreachable || !strings.Contains(res.Host.Msg, "Connection refused") {
		t.Fatalf("host result %+v, output %s", res.Host, res.Output)
	}
	b, err := os.ReadFile(argv)
	if err != nil {
		t.Fatalf("the stand-in ssh was not called: %v", err)
	}
	args := strings.Split(string(b), "\n")
	has := func(want string) bool {
		for _, a := range args {
			if a == want {
				return true
			}
		}
		return false
	}
	for _, want := range []string{
		"StrictHostKeyChecking=yes",
		`UserKnownHostsFile="` + strings.ReplaceAll(knownHosts, "%", "%%") + `"`,
		"BatchMode=yes",
		"IdentitiesOnly=yes",
		`IdentityFile="` + strings.ReplaceAll(key, "%", "%%") + `"`,
		`User="deploy"`,
		"Port=2222",
		"192.0.2.10",
	} {
		if !has(want) {
			t.Errorf("ssh was not given %q:\n%s", want, b)
		}
	}
	if strings.Contains(string(b), ".ssh/known_hosts") || strings.Contains(string(b), "StrictHostKeyChecking=no") {
		t.Errorf("ssh was pointed at the user's known hosts or told not to check:\n%s", b)
	}
}

// Known-hosts paths SSHArgs refuses: ssh would read another file, or
// Ansible a template.
var knownHostsSSHCannotTake = []string{"known_hosts", "/a\"b/known_hosts", `/a\b/known_hosts`, "/a\nb/known_hosts", "/a/${HOME}/known_hosts", "/a/{{x}}/known_hosts"}

func TestSSHArgsRefusesPathsSSHCannotTake(t *testing.T) {
	for _, p := range knownHostsSSHCannotTake {
		if _, err := SSHArgs(p); err == nil {
			t.Errorf("SSHArgs(%q) accepted it", p)
		}
	}
}

// The known-hosts path is for ssh only. A local call runs whatever mangest's
// data folder is called and gets no ssh options; an ssh call with a path
// ssh cannot take is refused before Ansible starts.
func TestKnownHostsPathMattersForSSHOnly(t *testing.T) {
	report := filepath.Join(t.TempDir(), "report")
	ansibletest.StandIn(t, "ansible", `#!/bin/sh
printf 'ssh_args=%s\n' "${ANSIBLE_SSH_ARGS-unset}" >> `+ansibletest.Quote(report)+`
`)
	for _, knownHosts := range knownHostsSSHCannotTake {
		os.Remove(report)
		_, err := RunModule(context.Background(), ModuleCall{
			Host:   Host{Name: "this-machine", Connection: ConnectionLocal},
			Module: "ansible.builtin.ping", KnownHostsFile: knownHosts,
		})
		if err != nil {
			t.Errorf("local call with known-hosts path %q: %v", knownHosts, err)
		}
		if b, err := os.ReadFile(report); err != nil || string(b) != "ssh_args=unset\n" {
			t.Errorf("local call with known-hosts path %q: the stand-in reported %q (%v), want one run with no ssh options", knownHosts, b, err)
		}

		os.Remove(report)
		_, err = RunModule(context.Background(), ModuleCall{
			Host:   Host{Name: "web-1", Connection: ConnectionSSH, Address: "192.0.2.10", User: "deploy", Port: 22, KeyFile: "/keys/id"},
			Module: "ansible.builtin.ping", KnownHostsFile: knownHosts,
		})
		if err == nil || !strings.Contains(err.Error(), "known-hosts file") {
			t.Errorf("ssh call with known-hosts path %q: err %v, want the path refused", knownHosts, err)
		}
		if _, statErr := os.Stat(report); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("ssh call with known-hosts path %q started Ansible", knownHosts)
		}
	}
}

// The real Ansible pings this machine with mangest's data folder named
// with a double quote, which ssh could not be given.
func TestRunModulePingsThisMachineFromAQuotedDataFolder(t *testing.T) {
	needAnsible(t)
	data := filepath.Join(t.TempDir(), `data"quoted`)
	if err := os.Mkdir(data, 0o700); err != nil {
		t.Fatal(err)
	}
	res, err := RunModule(context.Background(), ModuleCall{
		Host:           Host{Name: "this-machine", Connection: ConnectionLocal},
		Module:         "ansible.builtin.ping",
		KnownHostsFile: filepath.Join(data, "known_hosts"),
	})
	if err != nil {
		t.Fatalf("RunModule: %v (output %s)", err, res.Output)
	}
	if res.ExitCode != 0 || res.Host == nil || res.Host.Ping != "pong" {
		t.Fatalf("result %+v, host %+v", res, res.Host)
	}
}

// Main has pointed Ansible's own settings for ssh, scp, sftp and sudo at
// the stand-ins that refuse to run, whatever the environment held before,
// and left Ansible no other setting from the environment or a config file.
func TestMainGuardsAndIsolatesAnsible(t *testing.T) {
	guarded := []string{"ANSIBLE_SSH_EXECUTABLE", "ANSIBLE_SCP_EXECUTABLE", "ANSIBLE_SFTP_EXECUTABLE", "ANSIBLE_BECOME_EXE", "ANSIBLE_SUDO_EXE"}
	for _, setting := range guarded {
		p := os.Getenv(setting)
		b, err := os.ReadFile(p)
		if !filepath.IsAbs(p) || err != nil || !strings.Contains(string(b), ansibletest.Blocked) {
			t.Errorf("%s = %q (%v), not a stand-in that refuses to run", setting, p, err)
		}
	}
	for _, tool := range []string{"ssh", "sudo"} {
		p, err := exec.LookPath(tool)
		b, _ := os.ReadFile(p)
		if err != nil || !strings.Contains(string(b), ansibletest.Blocked) {
			t.Errorf("%s on PATH is %q (%v), not a stand-in that refuses to run", tool, p, err)
		}
	}
	if _, ok := os.LookupEnv("SSH_AUTH_SOCK"); ok {
		t.Error("SSH_AUTH_SOCK is set during tests")
	}
	allowed := map[string]bool{"ANSIBLE_CONFIG": true, "ANSIBLE_HOME": true, "ANSIBLE_LOCAL_TEMP": true, "ANSIBLE_REMOTE_TEMP": true}
	for _, s := range guarded {
		allowed[s] = true
	}
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "ANSIBLE_") && !allowed[name] {
			t.Errorf("%s is inherited by the tests", kv)
		}
	}
	if b, err := os.ReadFile(os.Getenv("ANSIBLE_CONFIG")); err != nil || len(b) != 0 {
		t.Errorf("ANSIBLE_CONFIG = %q (%v) holds %q, want an empty file", os.Getenv("ANSIBLE_CONFIG"), err, b)
	}
}

func TestParseHostResult(t *testing.T) {
	ok := `{"plays": [{"tasks": [{"hosts": {"web-1": {"ping": "pong", "rc": 0}}}]}]}`
	cases := []struct {
		name, stdout string
		want         *HostResult
	}{
		{"plain", ok, &HostResult{Ping: "pong", RC: new(0)}},
		{"after a warning", "[WARNING]: something {odd}\n" + ok, &HostResult{Ping: "pong", RC: new(0)}},
		{"other host", strings.Replace(ok, "web-1", "web-2", 1), nil},
		{"cut off", ok[:40], nil},
		{"no json", "ERROR! no inventory\n", nil},
		{"empty", "", nil},
		{"list msg", `{"plays": [{"tasks": [{"hosts": {"web-1": {"failed": true, "msg": ["a", 1]}}}]}]}`,
			&HostResult{Failed: true, Msg: `["a",1]`}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := parseHostResult([]byte(c.stdout), "web-1")
			if (got == nil) != (c.want == nil) {
				t.Fatalf("got %+v, want %+v", got, c.want)
			}
			if got == nil {
				return
			}
			if got.Ping != c.want.Ping || got.Failed != c.want.Failed || got.Msg != c.want.Msg ||
				(got.RC == nil) != (c.want.RC == nil) || (got.RC != nil && *got.RC != *c.want.RC) {
				t.Errorf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestHostResultText(t *testing.T) {
	h := &HostResult{
		Msg:          "Task failed: Module failed: sudo: a password is required",
		ModuleStderr: "sudo: a password is required\n",
		Stderr:       "",
	}
	if got := h.Text(); got != h.Msg {
		t.Errorf("Text() = %q, want the message once", got)
	}
	h = &HostResult{Msg: "The module interpreter '/x' was not found.", ModuleStderr: "/bin/sh: /x: No such file or directory\n"}
	if got, want := h.Text(), "The module interpreter '/x' was not found.\n/bin/sh: /x: No such file or directory"; got != want {
		t.Errorf("Text() = %q, want %q", got, want)
	}
}

func TestBoundedBufferKeepsTheStart(t *testing.T) {
	var b boundedBuffer
	chunk := strings.Repeat("x", maxOutput/2+1)
	for range 3 {
		if n, err := b.Write([]byte(chunk)); n != len(chunk) || err != nil {
			t.Fatalf("Write = %d, %v", n, err)
		}
	}
	if len(b.Bytes()) != maxOutput {
		t.Errorf("kept %d bytes, want %d", len(b.Bytes()), maxOutput)
	}
}
