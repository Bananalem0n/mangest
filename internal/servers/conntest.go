package servers

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"mangest/internal/ansible"
)

// Check names, in the order a test runs them.
const (
	CheckLogin  = "login"
	CheckPython = "python"
	CheckSudo   = "sudo"
)

// Check and test statuses.
const (
	StatusPassed  = "passed"
	StatusFailed  = "failed"
	StatusSkipped = "skipped"
)

// DefaultTestTimeout is the contract's limit on one connection test.
const DefaultTestTimeout = 30 * time.Second

// Test is the result of a connection test.
type Test struct {
	Status   string    `json:"status"`
	TestedAt time.Time `json:"tested_at"`
	Checks   []Check   `json:"checks"`
}

// Check is one step of a connection test. Message is for people; Detail is
// Ansible's own text, or for a server from a followed file only the known
// failures it named (fileDetail).
type Check struct {
	Name    string `json:"name"`
	Status  string `json:"status"`
	Message string `json:"message"`
	Detail  string `json:"detail"`
}

// maxDetail bounds the Ansible text kept in one check. It is shown to a
// person and stored with the server, and a few kilobytes says what went
// wrong.
const maxDetail = 8 << 10

// errTestTimedOut is the cause of a test's context when its time is up.
var errTestTimedOut = errors.New("the connection test ran out of time")

// Tester runs connection tests.
type Tester struct {
	module func(context.Context, ansible.ModuleCall) (ansible.ModuleResult, error)
	// KnownHostsFile is the absolute path of the known-hosts file ssh
	// checks host keys against.
	KnownHostsFile string
	// BecomePasswordFile, when non-empty, passes --become-password-file.
	BecomePasswordFile string
	// Timeout bounds the whole test.
	Timeout time.Duration
	// Now gives the time a test ends.
	Now func() time.Time
}

// Run tests srv: whether mangest can log in, whether Python is usable, and,
// when srv uses sudo, whether sudo works without a password. A check that
// fails is part of the returned test, not an error. Run returns an error
// only when the test could not be done: Ansible is missing
// (ansible.ErrNotInstalled), it could not be started, or ctx ended.
func (t Tester) Run(ctx context.Context, srv Server) (Test, error) {
	return t.RunWith(ctx, srv, nil)
}

// RunWith is Run, with Ansible given file, a repository's own inventory
// file, limited to srv, instead of the inventory mangest writes for srv.
// A nil file is Run.
func (t Tester) RunWith(ctx context.Context, srv Server, file *ansible.FileInventory) (Test, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, t.Timeout, errTestTimedOut)
	defer cancel()

	checks := make([]Check, 0, 3)
	login, python, err := t.ping(ctx, srv, file)
	if err != nil {
		return Test{}, err
	}
	checks = append(checks, login, python)
	if srv.UsesSudo {
		sudo := skipped(CheckSudo)
		if python.Status == StatusPassed {
			if sudo, err = t.sudo(ctx, srv, file); err != nil {
				return Test{}, err
			}
		}
		checks = append(checks, sudo)
	}
	return t.finish(checks), nil
}

// finish makes a test of checks, failed if one of them failed.
func (t Tester) finish(checks []Check) Test {
	test := Test{Status: StatusPassed, TestedAt: t.Now().UTC().Truncate(time.Second), Checks: checks}
	for _, c := range checks {
		if c.Status == StatusFailed {
			test.Status = StatusFailed
		}
	}
	return test
}

func (t Tester) runModule(ctx context.Context, c ansible.ModuleCall) (ansible.ModuleResult, error) {
	if t.module != nil {
		return t.module(ctx, c)
	}
	return ansible.RunModule(ctx, c)
}

// ping runs Ansible's ping module, which logs in and runs a little Python.
// It gives the login and python checks.
func (t Tester) ping(ctx context.Context, srv Server, file *ansible.FileInventory) (login, python Check, err error) {
	login, python = Check{Name: CheckLogin}, skipped(CheckPython)
	res, err := t.runModule(ctx, ansible.ModuleCall{
		Host:           srv.AnsibleHost(),
		Module:         "ansible.builtin.ping",
		KnownHostsFile: t.KnownHostsFile,
		File:           file,
	})
	timedOut, err := t.stopped(ctx, err)
	if err != nil {
		return login, python, err
	}
	// text is what went wrong, to tell the cases apart; detail is what is
	// kept of it.
	text, detail := detailOf(res, file)
	h := res.Host
	if srv.Connection == ConnectionLocal {
		// No login happens, so whatever went wrong went wrong running
		// Python on this machine.
		login = passed(CheckLogin, loginMessage(srv))
		switch {
		case timedOut:
			python = failed(CheckPython, t.timedOutMessage(srv), detail)
		case h == nil:
			python = failed(CheckPython, msgAnsibleStopped, detail)
		case h.Unreachable:
			python = failed(CheckPython, connectFailure(srv, text), detail)
		case h.Failed || h.Ping != "pong":
			python = failed(CheckPython, msgNoPythonHere, detail)
		default:
			python = passed(CheckPython, "Python is usable.")
		}
		return login, python, nil
	}
	switch {
	case timedOut:
		login = failed(CheckLogin, t.timedOutMessage(srv), detail)
	case h == nil:
		login = failed(CheckLogin, msgAnsibleStopped, detail)
	case h.Unreachable:
		login = failed(CheckLogin, connectFailure(srv, text), detail)
	case h.Failed || h.Ping != "pong":
		// It logged in and started the module, so the login worked.
		login = passed(CheckLogin, loginMessage(srv))
		python = failed(CheckPython, msgNoPython, detail)
	default:
		login = passed(CheckLogin, loginMessage(srv))
		python = passed(CheckPython, "Python is usable.")
	}
	return login, python, nil
}

// sudo runs "id -u" as root through sudo and expects 0.
func (t Tester) sudo(ctx context.Context, srv Server, file *ansible.FileInventory) (Check, error) {
	res, err := t.runModule(ctx, ansible.ModuleCall{
		Host:               srv.AnsibleHost(),
		Module:             "ansible.builtin.command",
		Args:               "id -u",
		Become:             true,
		BecomePasswordFile: t.BecomePasswordFile,
		KnownHostsFile:     t.KnownHostsFile,
		File:               file,
	})
	timedOut, err := t.stopped(ctx, err)
	if err != nil {
		return Check{}, err
	}
	text, detail := detailOf(res, file)
	switch h := res.Host; {
	case timedOut:
		return failed(CheckSudo, t.timedOutMessage(srv), detail), nil
	case h == nil:
		return failed(CheckSudo, msgAnsibleStopped, detail), nil
	case h.Unreachable:
		return failed(CheckSudo, connectFailure(srv, text), detail), nil
	case h.Failed:
		return failed(CheckSudo, sudoFailure(srv, text), detail), nil
	}
	uid := strings.TrimSpace(res.Host.Stdout)
	if uid == "0" {
		return passed(CheckSudo, "sudo works without a password."), nil
	}
	msg := "sudo did not run the command as root. Check the server's sudo settings."
	if uid != "" && strings.Trim(uid, "0123456789") == "" && len(uid) <= 10 {
		msg = fmt.Sprintf("sudo ran the command as user id %s instead of root. Check the server's sudo settings.", uid)
	}
	return failed(CheckSudo, msg, detail), nil
}

// stopped sorts RunModule's error: the test's own time running out is a
// failed check, and anything else ends the test.
func (t Tester) stopped(ctx context.Context, err error) (timedOut bool, _ error) {
	switch {
	case err == nil:
		return false, nil
	case isTestTimedOut(ctx, err):
		return true, nil
	}
	return false, err
}

func isTestTimedOut(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, errTestTimedOut) ||
		(ctx.Err() != nil && errors.Is(err, ctx.Err()) && errors.Is(context.Cause(ctx), errTestTimedOut))
}

func (t Tester) timedOutMessage(srv Server) string {
	if srv.Connection == ConnectionLocal {
		return fmt.Sprintf("The test of this machine took longer than %s and was stopped. Run it again, and if it is stopped again, check what keeps this machine busy.", seconds(t.Timeout))
	}
	return fmt.Sprintf("The connection test took longer than %s and was stopped. Check that the server is on and reachable, then run the test again.", seconds(t.Timeout))
}

func seconds(d time.Duration) string {
	if d < time.Second {
		return d.String()
	}
	n := int(d.Round(time.Second) / time.Second)
	if n == 1 {
		return "1 second"
	}
	return fmt.Sprintf("%d seconds", n)
}

func loginMessage(srv Server) string {
	if srv.Connection == ConnectionLocal {
		return "No login is needed: this is the machine mangest runs on."
	}
	return fmt.Sprintf("Logged in as %s.", srv.SSHUser)
}

const (
	msgSkipped        = "Skipped because an earlier check failed."
	msgNoPython       = "mangest reached the server but could not use Python on it. Install Python 3 on the server, then run the test again."
	msgNoPythonHere   = "mangest could not use Python on this machine. Install Python 3 here, then run the test again."
	msgAnsibleStopped = "Ansible stopped before it could test the server. The detail shows what it printed."
	msgSudoPassword   = "sudo asked for a password. mangest only supports sudo without a password for now."
	// msgHostKeyRefused is the login check's message when ssh refused the
	// server over its host key. Retest then scans it once (ruling D14).
	msgHostKeyRefused = "The server's SSH key changed since mangest first connected, so mangest did not log in. Ask whoever runs the server whether it was rebuilt before you trust it again."
)

// connectFailure turns the text of a failed connection into a plain
// message: the host key changed, the login was refused, the connection
// timed out, or the server could not be reached.
func connectFailure(srv Server, text string) string {
	l := strings.ToLower(text)
	where := fmt.Sprintf("%s on port %d", srv.Address, srv.SSHPort)
	switch {
	case srv.Connection == ConnectionLocal:
		return "mangest could not run commands on this machine. The detail shows what went wrong."
	case containsAny(l, "remote host identification has changed", "host key verification failed",
		"has changed and you have requested strict checking"):
		return msgHostKeyRefused
	case containsAny(l, "failed to create temporary directory"):
		return fmt.Sprintf("mangest logged in as %s but could not create a temporary folder on the server. Check that the user's home folder exists, can be written to and has free space.", srv.SSHUser)
	case containsAny(l, "permission denied", "authentication failed", "too many authentication failures", "no supported authentication methods"):
		return fmt.Sprintf("The server refused the login as %s. Check the SSH user and the key file, and that the server accepts that key.", srv.SSHUser)
	case containsAny(l, "timed out", "timeout"):
		return fmt.Sprintf("Connecting to %s timed out. Check the address and port, and that no firewall blocks the connection.", where)
	}
	return fmt.Sprintf("mangest could not connect to %s. Check the address and port, and that the server is on and accepts SSH connections.", where)
}

// sudoFailure turns the text of a failed sudo into a plain message.
func sudoFailure(srv Server, text string) string {
	l := strings.ToLower(text)
	who := "The user mangest runs as"
	if srv.Connection == ConnectionSSH {
		who = srv.SSHUser
	}
	switch {
	case containsAny(l, "not in the sudoers", "is not allowed to", "may not run sudo"):
		return fmt.Sprintf("%s is not allowed to use sudo on the server. Allow it sudo without a password, or mark the server as not using sudo.", who)
	case containsAny(l, "password is required", "missing sudo password", "incorrect sudo password",
		"sudo password", "a terminal is required", "no tty present"):
		return msgSudoPassword
	case containsAny(l, "timed out", "timeout"):
		return "sudo did not answer in time. Check that sudo works without a password on the server."
	}
	return "sudo did not work on the server. The detail shows what it said."
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// detailOf returns Ansible's text for one module run, the host's result or
// what Ansible printed when there is none, and the detail kept of it: the
// text itself for a server mangest writes the inventory of, and for one
// tested with a followed file only fileDetail's words.
func detailOf(res ansible.ModuleResult, file *ansible.FileInventory) (text, detail string) {
	text = res.Host.Text()
	if text == "" {
		text = strings.TrimSpace(res.Output)
	}
	if file != nil {
		return text, fileDetail(text)
	}
	return text, truncate(text, maxDetail)
}

// Ansible's text for a host from a repository's file can quote any
// variable the repository sets for it: the interpreter's path, a password,
// a line of the file. Only ansible_host, ansible_port, ansible_user and
// ansible_connection may be stored, logged or returned (docs/api-slice-2.md,
// "How a file is read"), and no rule can find the others in free text. So
// the detail of such a test copies none of it: it names the known failures
// the text holds, each written out from fileDetails, and says why the rest
// is not shown.
//
// A server's status is worked out again from the stored detail on every
// start (refreshStatuses), so the detail must sort as the text did. Each
// phrase loginStatus looks for is therefore a find here, written out in a
// line that holds the same phrase and no other of them
// (TestFileDetailSortsAsTheText).
var fileDetails = []struct{ find, say string }{
	{"remote host identification has changed", "ssh: Remote host identification has changed."},
	{"host key verification failed", "ssh: Host key verification failed."},
	{"failed to create temporary directory", "Ansible: Failed to create temporary directory on the server."},
	{"permission denied", "ssh: Permission denied."},
	{"authentication failed", "ssh: Authentication failed."},
	{"too many authentication failures", "ssh: Too many authentication failures."},
	{"no supported authentication methods", "ssh: No supported authentication methods available."},
	{"connection timed out", "ssh: Connection timed out."},
	{"operation timed out", "ssh: Operation timed out."},
	{"connection refused", "ssh: Connection refused."},
	{"no route to host", "ssh: No route to host."},
	{"network is unreachable", "ssh: Network is unreachable."},
	{"could not resolve hostname", "ssh: Could not resolve hostname."},
	{"connection closed", "ssh: Connection closed by the server."},
	{"connection reset", "ssh: Connection reset by the server."},
	{"module interpreter", "Ansible: The module interpreter was not found."},
	{"waiting for privilege escalation prompt", "Ansible: Timeout waiting for privilege escalation prompt."},
	{"not in the sudoers", "sudo: The user is not in the sudoers file."},
	{"is not allowed to", "sudo: The user is not allowed to run the command."},
	{"a password is required", "sudo: A password is required."},
	{"missing sudo password", "Ansible: Missing sudo password."},
	{"a terminal is required", "sudo: A terminal is required."},
}

const fileDetailNote = "mangest does not keep Ansible's own text for a server from an inventory file, because it can show values the repository sets for the host."

func fileDetail(text string) string {
	if text == "" {
		return ""
	}
	l := strings.ToLower(text)
	var lines []string
	for _, d := range fileDetails {
		if strings.Contains(l, d.find) {
			lines = append(lines, d.say)
		}
	}
	// Core 2.16 suggests setting the interpreter even for other module
	// failures. Only report it missing when the shell confirms that too.
	if !strings.Contains(l, "module interpreter") && strings.Contains(l, ": not found") &&
		strings.Contains(l, "the module failed to execute correctly, you probably need to set the interpreter.") {
		lines = append(lines, "Ansible: The module interpreter was not found.")
	}
	return strings.Join(append(lines, fileDetailNote), "\n")
}

// truncate cuts s to at most n bytes on a character boundary, marking the
// cut.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	const mark = "\n[cut: the rest is longer than mangest keeps]"
	cut := n - len(mark)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + mark
}

func passed(name, msg string) Check {
	return Check{Name: name, Status: StatusPassed, Message: msg}
}

func failed(name, msg, detail string) Check {
	return Check{Name: name, Status: StatusFailed, Message: msg, Detail: detail}
}

func skipped(name string) Check {
	return Check{Name: name, Status: StatusSkipped, Message: msgSkipped}
}
