package servers

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"mangest/internal/ansible"
	"mangest/internal/ansible/ansibletest"
)

func TestMain(m *testing.M) { os.Exit(ansibletest.Main(m)) }

func tester(t *testing.T) Tester {
	return Tester{
		KnownHostsFile: filepath.Join(t.TempDir(), "known_hosts"),
		Timeout:        DefaultTestTimeout,
		Now:            time.Now,
	}
}

// sshServer is the recordings' host. Its address is reserved for
// documentation, and every test that uses it puts a stand-in ansible first
// on PATH, so nothing connects to it.
func sshServer(usesSudo bool) Server {
	s, err := sshInput().Validate()
	if err != nil {
		panic(err)
	}
	s.UsesSudo = usesSudo
	return s
}

func localServer(usesSudo bool) Server {
	s, err := localInput().Validate()
	if err != nil {
		panic(err)
	}
	s.Name = ansibletest.RecordedHost
	s.UsesSudo = usesSudo
	return s
}

type wantCheck struct {
	status  string
	message string // a part of the message
	detail  string // a part of the detail
}

func checkTest(t *testing.T, got Test, status string, want ...wantCheck) {
	t.Helper()
	if got.Status != status {
		t.Errorf("test status %q, want %q", got.Status, status)
	}
	names := []string{CheckLogin, CheckPython, CheckSudo}
	if len(got.Checks) != len(want) {
		t.Fatalf("%d checks, want %d: %+v", len(got.Checks), len(want), got.Checks)
	}
	for i, w := range want {
		c := got.Checks[i]
		if c.Name != names[i] || c.Status != w.status || !strings.Contains(c.Message, w.message) || !strings.Contains(c.Detail, w.detail) {
			t.Errorf("check %d = %+v\nwant name %q, status %q, message with %q, detail with %q", i, c, names[i], w.status, w.message, w.detail)
		}
		if c.Status == StatusSkipped && (c.Message != msgSkipped || c.Detail != "") {
			t.Errorf("skipped check %s has %+v", c.Name, c)
		}
	}
	if got.TestedAt.IsZero() || got.TestedAt.Location() != time.UTC || got.TestedAt.Nanosecond() != 0 {
		t.Errorf("tested_at %v, want a whole second in UTC", got.TestedAt)
	}
}

var skippedCheck = wantCheck{status: StatusSkipped, message: msgSkipped}

// The passing path, against this machine with the real Ansible.
func TestLocalServerPasses(t *testing.T) {
	got, err := tester(t).Run(context.Background(), localServer(false))
	if err != nil {
		t.Fatal(err)
	}
	checkTest(t, got, StatusPassed,
		wantCheck{status: StatusPassed, message: "No login is needed"},
		wantCheck{status: StatusPassed, message: "Python is usable."})
}

// A local server passes whatever mangest's data folder is called, even a
// name with a double quote that ssh could not be given as a known-hosts
// path. The real Ansible runs against this machine.
func TestLocalServerPassesFromAQuotedDataFolder(t *testing.T) {
	data := filepath.Join(t.TempDir(), `data"quoted`)
	if err := os.Mkdir(data, 0o700); err != nil {
		t.Fatal(err)
	}
	tt := tester(t)
	tt.KnownHostsFile = filepath.Join(data, "known_hosts")
	got, err := tt.Run(context.Background(), localServer(false))
	if err != nil {
		t.Fatal(err)
	}
	checkTest(t, got, StatusPassed,
		wantCheck{status: StatusPassed, message: "No login is needed"},
		wantCheck{status: StatusPassed, message: "Python is usable."})
}

// Privilege escalation switched on by default from the environment reaches
// only the sudo check: the ping runs without sudo whether or not the server
// uses sudo. The real Ansible runs against this machine with a stand-in
// sudo that refuses for want of a password.
func TestBecomeOnByDefaultReachesOnlyTheSudoCheck(t *testing.T) {
	t.Run("server without sudo", func(t *testing.T) {
		sudo := ansibletest.BecomeByDefault(t, false)
		got, err := tester(t).Run(context.Background(), localServer(false))
		if err != nil {
			t.Fatal(err)
		}
		checkTest(t, got, StatusPassed,
			wantCheck{status: StatusPassed, message: "No login is needed"},
			wantCheck{status: StatusPassed, message: "Python is usable."})
		if calls := sudo.Calls(t); len(calls) != 0 {
			t.Errorf("sudo was run for a server that does not use it: %q", calls)
		}
	})
	t.Run("server with sudo", func(t *testing.T) {
		sudo := ansibletest.BecomeByDefault(t, false)
		got, err := tester(t).Run(context.Background(), localServer(true))
		if err != nil {
			t.Fatal(err)
		}
		checkTest(t, got, StatusFailed,
			wantCheck{status: StatusPassed, message: "No login is needed"},
			wantCheck{status: StatusPassed, message: "Python is usable."},
			wantCheck{status: StatusFailed, message: msgSudoPassword, detail: "sudo: a password is required"})
		if calls := sudo.Calls(t); len(calls) != 1 || !strings.Contains(calls[0], "AnsiballZ_command.py") {
			t.Errorf("sudo calls %q, want one, from the sudo check's command module", calls)
		}
	})
}

func TestUnreachableServerFailsLoginAndSkipsTheRest(t *testing.T) {
	fake := ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-refused"), ansibletest.Recorded(t, "id-root"))
	got, err := tester(t).Run(context.Background(), sshServer(true))
	if err != nil {
		t.Fatal(err)
	}
	checkTest(t, got, StatusFailed,
		wantCheck{status: StatusFailed, message: "could not connect to 192.0.2.10 on port 22", detail: "Connection refused"},
		skippedCheck, skippedCheck)
	if calls := fake.Calls(t); len(calls) != 1 {
		t.Errorf("ansible was called %d times, want once (sudo must be skipped): %q", len(calls), calls)
	}
	inv := fake.Inventory(t, "ping")
	for _, want := range []string{`"ansible_connection": "ssh"`, `"ansible_host": "192.0.2.10"`, `"ansible_user": "deploy"`, `"ansible_port": 22`, `"ansible_ssh_private_key_file": "/home/me/.ssh/id_ed25519"`} {
		if !strings.Contains(inv, want) {
			t.Errorf("inventory lacks %s:\n%s", want, inv)
		}
	}
}

// A key path with a percent sign is kept as sent, and Ansible is given it
// the way ssh reads it, where %% is one percent sign.
func TestKeyPathWithPercentReachesAnsible(t *testing.T) {
	fake := ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-refused"), ansibletest.Reply{Exit: 99})
	in := sshInput()
	in.SSHKeyPath = str("/fixture/100%-key")
	srv, ferr := in.Validate()
	if ferr != nil {
		t.Fatal(ferr)
	}
	if _, err := tester(t).Run(context.Background(), srv); err != nil {
		t.Fatal(err)
	}
	if srv.SSHKeyPath != "/fixture/100%-key" {
		t.Errorf("stored key path %q", srv.SSHKeyPath)
	}
	if inv := fake.Inventory(t, "ping"); !strings.Contains(inv, `"ansible_ssh_private_key_file": "/fixture/100%%-key"`) {
		t.Errorf("inventory does not hold the key path written for ssh:\n%s", inv)
	}
}

func TestLoginFailures(t *testing.T) {
	cases := []struct {
		recording string
		message   string
		detail    string
	}{
		{"ping-hostkey", "The server's SSH key changed since mangest first connected", "REMOTE HOST IDENTIFICATION HAS CHANGED"},
		{"ping-denied", "The server refused the login as deploy.", "Permission denied (publickey,password)"},
		{"ping-timeout", "Connecting to 192.0.2.10 on port 22 timed out.", "Operation timed out"},
		{"ping-refused", "mangest could not connect to 192.0.2.10 on port 22.", "Connection refused"},
	}
	for _, c := range cases {
		t.Run(c.recording, func(t *testing.T) {
			ansibletest.FakeAnsible(t, ansibletest.Recorded(t, c.recording), ansibletest.Reply{Exit: 99})
			got, err := tester(t).Run(context.Background(), sshServer(false))
			if err != nil {
				t.Fatal(err)
			}
			checkTest(t, got, StatusFailed,
				wantCheck{status: StatusFailed, message: c.message, detail: c.detail}, skippedCheck)
		})
	}
}

func TestNoUsablePython(t *testing.T) {
	ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-nopython"), ansibletest.Recorded(t, "id-root"))
	got, err := tester(t).Run(context.Background(), localServer(true))
	if err != nil {
		t.Fatal(err)
	}
	checkTest(t, got, StatusFailed,
		wantCheck{status: StatusPassed, message: "No login is needed"},
		wantCheck{status: StatusFailed, message: "could not use Python on this machine", detail: "The module interpreter '/nonexistent/python3' was not found."},
		skippedCheck)
}

func TestSudo(t *testing.T) {
	cases := []struct {
		recording string
		status    string
		check     wantCheck
	}{
		{"id-sudo-password", StatusFailed, wantCheck{status: StatusFailed,
			message: "sudo asked for a password. mangest only supports sudo without a password for now.",
			detail:  "sudo: a password is required"}},
		{"id-notroot", StatusFailed, wantCheck{status: StatusFailed, message: "sudo ran the command as user id 501 instead of root."}},
		{"id-root", StatusPassed, wantCheck{status: StatusPassed, message: "sudo works without a password."}},
	}
	for _, c := range cases {
		t.Run(c.recording, func(t *testing.T) {
			fake := ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), ansibletest.Recorded(t, c.recording))
			got, err := tester(t).Run(context.Background(), sshServer(true))
			if err != nil {
				t.Fatal(err)
			}
			checkTest(t, got, c.status,
				wantCheck{status: StatusPassed, message: "Logged in as deploy."},
				wantCheck{status: StatusPassed, message: "Python is usable."},
				c.check)
			calls := fake.Calls(t)
			if len(calls) != 2 || !strings.Contains(calls[1], "--module-name ansible.builtin.command --args id -u --become --become-method sudo --become-user root") {
				t.Errorf("calls %q, want ping then id -u with sudo", calls)
			}
		})
	}
}

func TestSudoMessages(t *testing.T) {
	srv := sshServer(true)
	for text, want := range map[string]string{
		"Task failed: Module failed: sudo: a password is required": msgSudoPassword,
		"Missing sudo password": msgSudoPassword,
		"deploy is not in the sudoers file.  This incident will be reported.": "deploy is not allowed to use sudo",
		"Timeout (12s) waiting for privilege escalation prompt: ":             "sudo did not answer in time.",
		"sudo: unknown user root":                                             "sudo did not work on the server.",
	} {
		if got := sudoFailure(srv, text); !strings.Contains(got, want) {
			t.Errorf("sudoFailure(%q) = %q, want it to contain %q", text, got, want)
		}
	}
	if got := connectFailure(srv, "Failed to create temporary directory. In some cases, ... Permission denied"); !strings.Contains(got, "temporary folder") {
		t.Errorf("temporary folder failure read as %q", got)
	}
	if got := connectFailure(localServer(false), "Permission denied"); !strings.Contains(got, "this machine") {
		t.Errorf("local failure read as %q", got)
	}
}

func TestAnsibleStoppedBeforeTesting(t *testing.T) {
	ansibletest.FakeAnsible(t, ansibletest.Reply{Stderr: "ERROR! Unexpected Exception: boom\n", Exit: 250}, ansibletest.Reply{})
	got, err := tester(t).Run(context.Background(), sshServer(false))
	if err != nil {
		t.Fatal(err)
	}
	checkTest(t, got, StatusFailed,
		wantCheck{status: StatusFailed, message: msgAnsibleStopped, detail: "ERROR! Unexpected Exception: boom"}, skippedCheck)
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

// A hanging ansible is stopped when the test's time is up, and the test
// ends as failed. The bound allows for the stop itself: RunModule waits at
// most 2 seconds for output to close after the kill.
func TestHangingTestEndsWithinTheLimit(t *testing.T) {
	for _, c := range []struct {
		name      string
		ping, id  ansibletest.Reply
		hangsIn   string
		wantCheck []wantCheck
	}{
		{"during login", ansibletest.Reply{Hang: true}, ansibletest.Reply{}, "ping", []wantCheck{
			{status: StatusFailed, message: "The connection test took longer than 1 second and was stopped."},
			skippedCheck, skippedCheck}},
		{"during sudo", ansibletest.Recorded(t, "ping-ok"), ansibletest.Reply{Hang: true}, "other", []wantCheck{
			{status: StatusPassed}, {status: StatusPassed},
			{status: StatusFailed, message: "The connection test took longer than 1 second and was stopped."}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake := ansibletest.FakeAnsible(t, c.ping, c.id)
			tt := tester(t)
			tt.Timeout = time.Second
			start := time.Now()
			got, err := tt.Run(context.Background(), sshServer(true))
			took := time.Since(start)
			if err != nil {
				t.Fatal(err)
			}
			if took > tt.Timeout+2*time.Second {
				t.Errorf("the test took %v with a limit of %v", took, tt.Timeout)
			}
			checkTest(t, got, StatusFailed, c.wantCheck...)
			pid := fake.Child(t, c.hangsIn)
			if pid == 0 {
				t.Fatal("the stand-in did not hang")
			}
			if !processGone(pid, 5*time.Second) {
				syscall.Kill(pid, syscall.SIGKILL)
				t.Errorf("the stand-in's child %d is still running", pid)
			}
		})
	}
}

// A local server needs no login, so login passes whatever happens to the
// ping. What went wrong is the python check's to report, and sudo is
// skipped after it.
func TestLocalFailuresKeepLoginPassed(t *testing.T) {
	noLogin := wantCheck{status: StatusPassed, message: "No login is needed"}
	for _, c := range []struct {
		name   string
		ping   ansibletest.Reply
		python wantCheck
	}{
		{"hang", ansibletest.Reply{Hang: true},
			wantCheck{status: StatusFailed, message: "The test of this machine took longer than 1 second and was stopped."}},
		{"no python", ansibletest.Recorded(t, "ping-nopython"),
			wantCheck{status: StatusFailed, message: "mangest could not use Python on this machine.", detail: "The module interpreter '/nonexistent/python3' was not found."}},
		{"ansible stopped", ansibletest.Reply{Stderr: "ERROR! Unexpected Exception: boom\n", Exit: 250},
			wantCheck{status: StatusFailed, message: msgAnsibleStopped, detail: "ERROR! Unexpected Exception: boom"}},
		// What the local connection reports when it cannot make its
		// temporary folder.
		{"unreachable", ansibletest.Reply{Stdout: `{"plays": [{"tasks": [{"hosts": {"web-1": {"unreachable": true, "msg": "Failed to create temporary directory: Permission denied"}}}]}]}`, Exit: 4},
			wantCheck{status: StatusFailed, message: "mangest could not run commands on this machine.", detail: "Failed to create temporary directory"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake := ansibletest.FakeAnsible(t, c.ping, ansibletest.Recorded(t, "id-root"))
			tt := tester(t)
			tt.Timeout = time.Second
			start := time.Now()
			got, err := tt.Run(context.Background(), localServer(true))
			if err != nil {
				t.Fatal(err)
			}
			if took := time.Since(start); took > tt.Timeout+2*time.Second {
				t.Errorf("the test took %v with a limit of %v", took, tt.Timeout)
			}
			checkTest(t, got, StatusFailed, noLogin, c.python, skippedCheck)
			if calls := fake.Calls(t); len(calls) != 1 {
				t.Errorf("calls %q, want the ping only", calls)
			}
			if pid := fake.Child(t, "ping"); pid != 0 && !processGone(pid, 5*time.Second) {
				syscall.Kill(pid, syscall.SIGKILL)
				t.Errorf("the stand-in's child %d is still running", pid)
			}
		})
	}
}

func TestTestNeedsAnsible(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	_, err := tester(t).Run(context.Background(), localServer(false))
	if !errors.Is(err, ansible.ErrNotInstalled) {
		t.Fatalf("err %v, want ErrNotInstalled", err)
	}
}

// A test cut short by its caller is not a result: it returns the cause.
func TestCallerStopsTheTest(t *testing.T) {
	ansibletest.FakeAnsible(t, ansibletest.Reply{Hang: true}, ansibletest.Reply{})
	stop := errors.New("caller went away")
	ctx, cancel := context.WithCancelCause(context.Background())
	time.AfterFunc(200*time.Millisecond, func() { cancel(stop) })
	_, err := tester(t).Run(ctx, sshServer(false))
	if !errors.Is(err, stop) {
		t.Fatalf("err %v, want the caller's cause", err)
	}
}

func TestDetailIsBounded(t *testing.T) {
	long := strings.Repeat("é", maxDetail)
	got := truncate(long, maxDetail)
	if len(got) > maxDetail || !strings.HasSuffix(got, "longer than mangest keeps]") {
		t.Errorf("truncate kept %d bytes, ending %q", len(got), got[len(got)-30:])
	}
	if !strings.HasPrefix(got, "éé") || strings.ContainsRune(got, '\uFFFD') {
		t.Error("truncate cut inside a character")
	}
}
