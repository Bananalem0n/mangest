package servers

import "strings"

// Words of a server's status (docs/api-slice-2.md, Servers, Status). They
// are not the words of a test or a check, StatusPassed and the rest, even
// where both say "failed".
const (
	ServerNotTested   = "not_tested"
	ServerReady       = "ready"
	ServerUnreachable = "unreachable"
	ServerLoginFailed = "login_failed"
	ServerSudoFailed  = "sudo_failed"
	ServerFailed      = "failed"
)

// Statuses lists every status word, in the contract's order.
var Statuses = []string{ServerReady, ServerUnreachable, ServerLoginFailed, ServerSudoFailed, ServerFailed, ServerNotTested}

// statusOf works out a server's status from its latest test, by the
// contract's table. A test that has not finished, the zero Test, is
// not_tested. The first failed check decides, as it gives the reason.
func statusOf(t Test) string {
	if t.Status == StatusPassed {
		return ServerReady
	}
	if t.Status != StatusFailed {
		return ServerNotTested
	}
	c, _ := firstFailed(t)
	switch c.Name {
	case CheckLogin:
		return loginStatus(c.Detail)
	case CheckSudo:
		return ServerSudoFailed
	}
	// A failed python check, or a failed test without a failed check,
	// which mangest cannot explain.
	return ServerFailed
}

// reasonOf is the status_reason for t: the message of its first failed
// check, or "".
func reasonOf(t Test) string {
	c, _ := firstFailed(t)
	return c.Message
}

func firstFailed(t Test) (Check, bool) {
	for _, c := range t.Checks {
		if c.Status == StatusFailed {
			return c, true
		}
	}
	return Check{}, false
}

// What SSH prints, in lower case, when a login fails. The first list is
// matched first: the host-key warning comes from a machine that answered,
// and a temporary folder that cannot be made says "Permission denied" after
// a login that worked.
var (
	notALoginTexts = []string{
		"remote host identification has changed", "host key verification failed",
		"failed to create temporary directory",
	}
	// The machine answered and turned the login down.
	refusedTexts = []string{"permission denied", "authentication failed", "too many authentication failures"}
	// The machine did not answer. macOS words a timeout "Operation timed
	// out" where Linux says "Connection timed out", and "Network is
	// unreachable" is no route at all.
	noAnswerTexts = []string{
		"connection timed out", "operation timed out", "connection refused",
		"no route to host", "network is unreachable", "could not resolve hostname",
	}
)

// loginStatus sorts the text of a failed login. Text it does not know is
// failed, never unreachable: mangest says a machine did not answer only
// when SSH said so.
func loginStatus(text string) string {
	l := strings.ToLower(text)
	switch {
	case containsAny(l, notALoginTexts...):
		return ServerFailed
	case containsAny(l, refusedTexts...):
		return ServerLoginFailed
	case containsAny(l, noAnswerTexts...):
		return ServerUnreachable
	}
	return ServerFailed
}
