// Package ansibletest helps tests that start Ansible. It keeps them off
// SSH and out of the user's home folder, and provides a stand-in ansible
// program that prints recorded output.
package ansibletest

import (
	"embed"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

//go:embed recorded/*.json
var recorded embed.FS

// RecordedHost is the host name in every recording.
const RecordedHost = "web-1"

// Main runs a package's tests, for TestMain. Before they start it puts
// stand-ins for ssh, scp, sftp and sudo first on PATH that refuse to run
// and note that they were called, and points Ansible's own settings for
// those programs at the same stand-ins, so no test can open an SSH
// connection or use sudo on this machine, even by mistake or through an
// inherited setting. It drops every ANSIBLE_ variable the tests inherited
// and gives Ansible an empty config file in place of ansible.cfg,
// ~/.ansible.cfg and /etc/ansible/ansible.cfg, so tests see Ansible's
// defaults and nothing else. It also points Ansible's own folders at a
// temporary folder instead of ~/.ansible, and hides the SSH agent.
// Afterwards it fails the run if anything called a guarded program.
func Main(m *testing.M) int {
	dir, err := os.MkdirTemp("", "mangest-ansibletest-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, "ansibletest:", err)
		return 1
	}
	defer os.RemoveAll(dir)
	code, err := isolate(m, dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ansibletest:", err)
		return 1
	}
	return code
}

// executableEnv names, for each guarded program, the settings Ansible uses
// to find it. Ansible looks on PATH only when they are unset, so a stand-in
// on PATH alone does not win over an inherited one. For sudo, the last of
// the two settings Ansible finds wins, so both are set.
var executableEnv = map[string][]string{
	"ssh":  {"ANSIBLE_SSH_EXECUTABLE"},
	"scp":  {"ANSIBLE_SCP_EXECUTABLE"},
	"sftp": {"ANSIBLE_SFTP_EXECUTABLE"},
	"sudo": {"ANSIBLE_BECOME_EXE", "ANSIBLE_SUDO_EXE"},
}

// Blocked is what a guard Main installs prints before it refuses to run.
const Blocked = "blocked: tests may not open SSH connections or use sudo"

func isolate(m *testing.M, dir string) (int, error) {
	bin := filepath.Join(dir, "guards")
	log := filepath.Join(dir, "guard-calls.log")
	if err := os.Mkdir(bin, 0o700); err != nil {
		return 0, err
	}
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "ANSIBLE_") {
			if err := os.Unsetenv(name); err != nil {
				return 0, err
			}
		}
	}
	env := map[string]string{}
	for tool, settings := range executableEnv {
		script := "#!/bin/sh\n" +
			"printf '%s %s\\n' " + Quote(tool) + ` "$*" >> ` + Quote(log) + "\n" +
			"echo " + Quote(tool+": "+Blocked) + " >&2\n" +
			"exit 255\n"
		path := filepath.Join(bin, tool)
		if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
			return 0, err
		}
		for _, s := range settings {
			env[s] = path
		}
	}
	config := filepath.Join(dir, "ansible.cfg")
	if err := os.WriteFile(config, nil, 0o600); err != nil {
		return 0, err
	}
	home := filepath.Join(dir, "ansible-home")
	remote := filepath.Join(dir, "ansible-remote-tmp")
	for _, d := range []string{home, remote} {
		if err := os.Mkdir(d, 0o700); err != nil {
			return 0, err
		}
	}
	env["PATH"] = bin + string(os.PathListSeparator) + os.Getenv("PATH")
	env["ANSIBLE_CONFIG"] = config
	env["ANSIBLE_HOME"] = home
	env["ANSIBLE_LOCAL_TEMP"] = filepath.Join(home, "tmp")
	env["ANSIBLE_REMOTE_TEMP"] = remote
	for k, v := range env {
		if err := os.Setenv(k, v); err != nil {
			return 0, err
		}
	}
	if err := os.Unsetenv("SSH_AUTH_SOCK"); err != nil {
		return 0, err
	}

	code := m.Run()

	if calls, err := os.ReadFile(log); err == nil && len(calls) > 0 {
		fmt.Fprintf(os.Stderr, "FAIL: a test started ssh or sudo, which tests may not do:\n%s", calls)
		return 1, nil
	}
	return code, nil
}

// Quote quotes s for a POSIX shell.
func Quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// StandIn writes an executable named name with the given shell script into
// a new temporary folder, and puts that folder first on PATH until the test
// ends. A stand-in ssh, scp, sftp or sudo also becomes the program Ansible's
// settings for it name. It returns the folder.
func StandIn(t testing.TB, name, script string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, setting := range executableEnv[name] {
		t.Setenv(setting, path)
	}
	return dir
}

// Sudo is a stand-in sudo that notes each call and refuses, the way sudo
// refuses when it would have to ask for a password.
type Sudo struct {
	log string
}

// BecomeByDefault turns Ansible's privilege escalation on by default until
// the test ends, the way become = True under [privilege_escalation] in an
// ansible.cfg does. With config false it sets ANSIBLE_BECOME=True; with
// config true it writes such an ansible.cfg and points ANSIBLE_CONFIG at
// it. Either way Ansible's sudo is a stand-in, so nothing is run as root.
func BecomeByDefault(t testing.TB, config bool) *Sudo {
	t.Helper()
	s := &Sudo{log: filepath.Join(t.TempDir(), "sudo-calls.log")}
	StandIn(t, "sudo", "#!/bin/sh\n"+
		`printf '%s\n' "$*" >> `+Quote(s.log)+"\n"+
		"echo 'sudo: a password is required' >&2\n"+
		"exit 1\n")
	if !config {
		t.Setenv("ANSIBLE_BECOME", "True")
		return s
	}
	cfg := filepath.Join(t.TempDir(), "ansible.cfg")
	if err := os.WriteFile(cfg, []byte("[privilege_escalation]\nbecome = True\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANSIBLE_CONFIG", cfg)
	return s
}

// Calls lists the arguments of each call the stand-in sudo received.
func (s *Sudo) Calls(t testing.TB) []string {
	t.Helper()
	b, err := os.ReadFile(s.log)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

// Reply is what the stand-in ansible prints for one kind of call.
type Reply struct {
	Stdout string
	Stderr string
	Exit   int
	// Hang makes the stand-in start a child that sleeps for ten minutes
	// and wait for it, printing nothing.
	Hang bool
}

// Recorded returns a recording from the recorded folder (see its README),
// with the exit status Ansible gave it.
func Recorded(t testing.TB, name string) Reply {
	t.Helper()
	b, err := recorded.ReadFile("recorded/" + name + ".json")
	if err != nil {
		t.Fatalf("no recording %s: %v", name, err)
	}
	exits := map[string]int{
		"ping-ok": 0, "ping-nopython": 2,
		"ping-refused": 4, "ping-denied": 4, "ping-hostkey": 4, "ping-timeout": 4,
		"ping-timeout-linux": 4, "ping-noroute": 4, "ping-noname": 4, "ping-denied-publickey": 4,
		"ping-toomany": 4, "ping-reset": 4,
		"id-root": 0, "id-notroot": 0, "id-sudo-password": 2,
	}
	exit, ok := exits[name]
	if !ok {
		t.Fatalf("recording %s has no exit status listed", name)
	}
	return Reply{Stdout: string(b), Exit: exit}
}

// Fake is a stand-in ansible program first on PATH.
type Fake struct {
	Dir string
}

// FakeAnsible puts a stand-in ansible first on PATH until the test ends. It
// answers a call of the ping module with ping, and any other call with
// other. It notes each call's arguments, keeps a copy of the inventory it
// was given, and, for a Reply that hangs, the process id of the child it
// started.
func FakeAnsible(t testing.TB, ping, other Reply) *Fake {
	t.Helper()
	dir := t.TempDir()
	for name, r := range map[string]Reply{"ping": ping, "other": other} {
		files := map[string]string{
			name + ".stdout": r.Stdout,
			name + ".stderr": r.Stderr,
			name + ".exit":   strconv.Itoa(r.Exit) + "\n",
		}
		if r.Hang {
			files[name+".hang"] = ""
		}
		for f, content := range files {
			if err := os.WriteFile(filepath.Join(dir, f), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	script := `#!/bin/sh
[ "$1" = ` + Quote(warmArg) + ` ] && exit 0
d=` + Quote(dir) + `
case " $* " in
*" ansible.builtin.ping "*) r=ping ;;
*) r=other ;;
esac
# A hanging reply starts its child first, so a short time limit still
# finds it running.
if [ -f "$d/$r.hang" ]; then
  sleep 600 &
  echo $! > "$d/$r.child"
fi
printf '%s\n' "$*" >> "$d/calls.log"
prev=
for a in "$@"; do
  if [ "$prev" = "--inventory" ]; then cp "$a" "$d/inventory-$r.json"; fi
  prev=$a
done
if [ -f "$d/$r.hang" ]; then
  wait
fi
cat "$d/$r.stdout"
cat "$d/$r.stderr" >&2
exit "$(cat "$d/$r.exit")"
`
	bin := StandIn(t, "ansible", script)
	// macOS checks a new program the first time it runs, which can take
	// most of a second. Pay that now, outside the time a test measures.
	if out, err := exec.Command(filepath.Join(bin, "ansible"), warmArg).CombinedOutput(); err != nil {
		t.Fatalf("start the stand-in ansible: %v\n%s", err, out)
	}
	// StandIn made its own folder for the program; the replies stay here.
	return &Fake{Dir: dir}
}

// warmArg makes the stand-in exit at once without noting a call.
const warmArg = "--mangest-test-warm-up"

// Calls lists the arguments of each call the stand-in received, in order.
func (f *Fake) Calls(t testing.TB) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.Dir, "calls.log"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

// Inventory returns the inventory the stand-in was given for the ping call
// ("ping") or another call ("other").
func (f *Fake) Inventory(t testing.TB, call string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.Dir, "inventory-"+call+".json"))
	if err != nil {
		t.Fatalf("the stand-in got no inventory for the %s call: %v", call, err)
	}
	return string(b)
}

// Child returns the process id of the child a hanging reply started, or 0
// if none was started.
func (f *Fake) Child(t testing.TB, call string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.Dir, call+".child"))
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatalf("child pid %q: %v", b, err)
	}
	return pid
}
