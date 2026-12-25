package servers

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"mangest/internal/ansible"
	"mangest/internal/ansible/ansibletest"
)

// The detail of a test with a followed file copies nothing of Ansible's
// text, only names the failures it knows. Each recording gets a marker
// where a repository's value could be, and the marker never comes out.
func TestFileDetailCopiesNothing(t *testing.T) {
	const marker = "marker-from-the-repository"
	want := map[string]string{
		"ping-denied":   "ssh: Permission denied.",
		"ping-refused":  "ssh: Connection refused.",
		"ping-hostkey":  "ssh: Remote host identification has changed.",
		"ping-timeout":  "ssh: Operation timed out.",
		"ping-noroute":  "ssh: No route to host.",
		"ping-toomany":  "ssh: Too many authentication failures.",
		"ping-reset":    "ssh: Connection reset by the server.",
		"ping-nopython": "",
	}
	for _, name := range []string{"ping-denied", "ping-denied-publickey", "ping-hostkey", "ping-noname", "ping-nopython",
		"ping-noroute", "ping-refused", "ping-reset", "ping-timeout", "ping-timeout-linux", "ping-toomany",
		"id-notroot", "id-sudo-password"} {
		rec := ansibletest.Recorded(t, name)
		text := strings.ReplaceAll(rec.Stdout+rec.Stderr, ansibletest.RecordedHost, marker) + "\n" + marker
		got := fileDetail(text)
		if strings.Contains(got, marker) {
			t.Errorf("%s: detail %q holds the marker", name, got)
		}
		if !strings.HasSuffix(got, fileDetailNote) {
			t.Errorf("%s: detail %q does not say why Ansible's text is left out", name, got)
		}
		if w := want[name]; w != "" && !strings.Contains(got, w+"\n") {
			t.Errorf("%s: detail %q lacks %q", name, got, w)
		}
	}
	if got := fileDetail(""); got != "" {
		t.Errorf("no text: detail %q", got)
	}
}

func TestFileDetailCore216(t *testing.T) {
	const ping = `localhost | FAILED! => {
    "changed": false,
    "module_stderr": "/bin/sh: 1: /nonexistent/mangest-test-python: not found\n",
    "module_stdout": "",
    "msg": "The module failed to execute correctly, you probably need to set the interpreter.\nSee stdout/stderr for the exact error",
    "rc": 127
}`
	var result struct {
		Msg          string
		ModuleStderr string `json:"module_stderr"`
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(ping, "localhost | FAILED! => ")), &result); err != nil {
		t.Fatal(err)
	}
	host := &ansible.HostResult{Msg: result.Msg, ModuleStderr: result.ModuleStderr}
	for _, res := range []ansible.ModuleResult{{Output: ping}, {Host: host}} {
		_, got := detailOf(res, &ansible.FileInventory{})
		if got != "Ansible: The module interpreter was not found.\n"+fileDetailNote {
			t.Errorf("unexpected detail %q", got)
		}
	}
	for _, text := range []string{result.Msg, result.ModuleStderr} {
		if got := fileDetail(text); got != fileDetailNote {
			t.Errorf("incomplete evidence: %q", got)
		}
	}
}

// loginPhrases are the phrases loginStatus sorts a failed login by.
func loginPhrases() []string {
	return slices.Concat(notALoginTexts, refusedTexts, noAnswerTexts)
}

// A server's status comes from the detail of its failed login, when it is
// tested and again on each start, so the detail of a test with a followed
// file must sort as Ansible's text does. Every phrase loginStatus looks for
// is written out by the line of its own find and by no other line.
func TestFileDetailKeepsEveryPhraseTheStatusNeeds(t *testing.T) {
	finds := map[string]bool{}
	for _, d := range fileDetails {
		finds[d.find] = true
		say := strings.ToLower(d.say)
		if !strings.Contains(say, d.find) {
			t.Errorf("line %q does not say %q, which it is written for", d.say, d.find)
		}
		for _, p := range loginPhrases() {
			if p != d.find && strings.Contains(say, p) {
				t.Errorf("line %q for %q also says %q, which the text may not hold", d.say, d.find, p)
			}
		}
	}
	for _, p := range loginPhrases() {
		if !finds[p] {
			t.Errorf("loginStatus looks for %q, but no line of a file test's detail keeps it", p)
		}
		if strings.Contains(strings.ToLower(fileDetailNote), p) {
			t.Errorf("the note says %q", p)
		}
	}
}

// Whatever SSH said, alone or with something else, the detail of a test
// with a followed file gives the status the text gives.
func TestFileDetailSortsAsTheText(t *testing.T) {
	const marker = "marker-from-the-repository"
	// Texts an earlier version sorted as failed, with the rest of
	// TestLoginStatusSortsSSHText's.
	for _, c := range []struct{ text, want string }{
		{"Authentication failed.", ServerLoginFailed},
		{"ssh: connect to host a port 22: Network is unreachable", ServerUnreachable},
		{"ssh: connect to host a port 22: Connection refused", ServerUnreachable},
		{"ssh: connect to host a port 22: Operation timed out", ServerUnreachable},
		{"ssh: connect to host a port 22: Connection timed out", ServerUnreachable},
		{"ssh: Could not resolve hostname a: nodename nor servname provided, or not known", ServerUnreachable},
		{"deploy@a: Permission denied (publickey,keyboard-interactive).", ServerLoginFailed},
		{"Received disconnect from a port 22:2: Too many authentication failures", ServerLoginFailed},
		{"No ED25519 host key is known for a and you have requested strict checking.\nHost key verification failed.", ServerFailed},
		{"Failed to create temporary directory. mkdir: cannot create directory '/x': Permission denied", ServerFailed},
		{"kex_exchange_identification: Connection closed by remote host", ServerFailed},
		{"something mangest has never seen", ServerFailed},
	} {
		text := marker + " " + c.text + " " + marker
		got := fileDetail(text)
		if s := loginStatus(got); s != c.want {
			t.Errorf("%q: detail %q sorts as %s, want %s", c.text, got, s, c.want)
		}
		if strings.Contains(got, marker) {
			t.Errorf("%q: detail %q holds the marker", c.text, got)
		}
	}

	// Every phrase either list knows, in Ansible's case, and every two of
	// them together, as one text can hold a warning and the failure.
	var phrases []string
	for _, d := range fileDetails {
		phrases = append(phrases, d.find)
	}
	upper := func(s string) string { return strings.ToUpper(s[:1]) + s[1:] }
	for _, a := range phrases {
		for _, b := range append([]string{""}, phrases...) {
			text := "Failed to connect to the host via ssh: " + marker + ": " + upper(a) + "\n" + marker + " " + b
			if s, want := loginStatus(fileDetail(text)), loginStatus(text); s != want {
				t.Errorf("%q and %q: the detail sorts as %s, the text as %s", a, b, s, want)
			}
		}
	}
}

// End to end: a test with a followed file gives the server the status the
// text gives, for each of the contract's results, and keeps none of the
// text. The status is the same once the stored test is read back, as on
// the next start.
func TestFileTestStatuses(t *testing.T) {
	const marker = "marker-from-the-repository"
	refused := ansibletest.Recorded(t, "ping-refused")
	withText := func(text string) ansibletest.Reply {
		r := refused
		r.Stdout = strings.Replace(r.Stdout, "Connection refused", text, 1)
		if r.Stdout == refused.Stdout {
			t.Fatal("the recording has no text to replace")
		}
		return r
	}
	for _, c := range []struct {
		name  string
		reply ansibletest.Reply
		want  string
	}{
		{"authentication failed", withText("Authentication failed. " + marker), ServerLoginFailed},
		{"network unreachable", withText("Network is unreachable " + marker), ServerUnreachable},
		{"refused", withText("Connection refused " + marker), ServerUnreachable},
		{"denied", ansibletest.Recorded(t, "ping-denied"), ServerLoginFailed},
		{"too many", ansibletest.Recorded(t, "ping-toomany"), ServerLoginFailed},
		{"timeout", ansibletest.Recorded(t, "ping-timeout"), ServerUnreachable},
		{"timeout linux", ansibletest.Recorded(t, "ping-timeout-linux"), ServerUnreachable},
		{"no route", ansibletest.Recorded(t, "ping-noroute"), ServerUnreachable},
		{"no name", ansibletest.Recorded(t, "ping-noname"), ServerUnreachable},
		{"host key", ansibletest.Recorded(t, "ping-hostkey"), ServerFailed},
		{"reset", ansibletest.Recorded(t, "ping-reset"), ServerFailed},
		{"temporary folder", withText("Failed to create temporary directory. mkdir: Permission denied " + marker), ServerFailed},
	} {
		t.Run(c.name, func(t *testing.T) {
			ansibletest.FakeAnsible(t, c.reply, ansibletest.Recorded(t, "id-root"))
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "hosts.ini"), []byte(ansibletest.RecordedHost+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			test, err := tester(t).RunWith(context.Background(), sshServer(false), &ansible.FileInventory{Dir: dir, Path: "hosts.ini"})
			if err != nil {
				t.Fatal(err)
			}
			if got := statusOf(test); got != c.want {
				t.Errorf("status %s, want %s; checks %+v", got, c.want, test.Checks)
			}
			b, err := json.Marshal(test)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(b), marker) {
				t.Errorf("the test holds the marker: %s", b)
			}
			var stored Test
			if err := json.Unmarshal(b, &stored); err != nil {
				t.Fatal(err)
			}
			if got := statusOf(stored); got != c.want {
				t.Errorf("status read back %s, want %s", got, c.want)
			}
		})
	}
}
