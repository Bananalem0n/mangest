package runs

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"mangest/internal/ansible"
)

// hidden passes text through h in pieces of size bytes, then flushes it.
func hidden(h *valueHider, text string, size int) string {
	var b strings.Builder
	for len(text) > 0 {
		n := min(size, len(text))
		b.Write(h.write([]byte(text[:n])))
		text = text[n:]
	}
	b.Write(h.flush())
	return b.String()
}

// Acceptance (part): the inventory's secret values become ******** in the
// output, however Ansible's writes cut them.
func TestValueHider(t *testing.T) {
	values := []string{"made-up-value-123", "made-up", "pa\"ss-wörd", "secret-1", "secret-12", "feed\fhere-1"}
	for _, tc := range []struct{ in, want string }{
		{"ok: [web-1] => {\n    \"msg\": \"token is made-up-value-123\"\n}\n",
			"ok: [web-1] => {\n    \"msg\": \"token is ********\"\n}\n"},
		// The longer value wins where both start.
		{"made-up-value-123 made-up made-up-value-12", "******** ******** ********-value-12"},
		{"secret-12 secret-1 secret-13", "******** ******** ********3"},
		// As printed in a JSON string, non-ASCII escaped or not, and as it
		// is. Ansible's stdout callback leaves non-ASCII as it is.
		{`"msg": "pa\"ss-w\u00f6rd"`, `"msg": "********"`},
		{`"msg": "pa\"ss-wörd"`, `"msg": "********"`},
		{`"form": "feed\fhere-1"`, `"form": "********"`},
		{"pa\"ss-wörd\n", "********\n"},
		// The start of a value at the end of the output is kept.
		{"made-up-val", "********-val"},
		{"secret-", "secret-"},
		{"nothing to hide\n", "nothing to hide\n"},
		{"", ""},
	} {
		for size := 1; size <= len(tc.in)+1; size++ {
			if got := hidden(newValueHider(values), tc.in, size); got != tc.want {
				t.Errorf("%q in pieces of %d: %q, want %q", tc.in, size, got, tc.want)
				break
			}
		}
	}
	if h := newValueHider(nil); h != nil || hidden(h, "made-up-value-123", 3) != "made-up-value-123" {
		t.Error("a run without secrets hides something")
	}
	if h := newValueHider([]string{""}); h != nil {
		t.Error("an empty value makes a hider")
	}
}

// The output hides keys first, then the inventory's values, and the log
// gets neither, not even between two writes.
func TestOutputHidesInventoryValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "output.log")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	o := &output{log: f, grew: &signal{}, values: newValueHider([]string{"made-up-value-123"})}
	for _, part := range []string{"api_token=made-up-", "value-123\nrest\n", "made-up-val"} {
		if _, err := o.Write([]byte(part)); err != nil {
			t.Fatal(err)
		}
		if b, err := os.ReadFile(path); err != nil || strings.Contains(string(b), "made-up-") {
			t.Errorf("between the writes, output.log holds %q (%v)", b, err)
		}
	}
	if err := o.close(); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "api_token=********\nrest\nmade-up-val" {
		t.Errorf("output.log %q (%v)", b, err)
	}
}

// A secret value can be any text, even a word of Ansible's summary or a
// server's name. The summary is read as Ansible wrote it, so hiding the
// value changes no result, and what is read is hidden before it is shown:
// the log, the hosts the playbook asked for, and the tasks that ran for
// real.
func TestOutputReadsTheSummaryBeforeHidingValues(t *testing.T) {
	const text = "TASK [say failed] ***\nok: [web-1]\n" +
		"[WARNING]: Could not match supplied host pattern, ignoring: failed_hosts\n" +
		"PLAY RECAP ***\n" +
		"web-1                      : ok=1    changed=0    unreachable=0    failed=0    skipped=0    rescued=0    ignored=0   \n" +
		"db-1                       : ok=2    changed=1    unreachable=0    failed=0    skipped=0    rescued=0    ignored=0   \n"
	for size := 1; size <= len(text); size++ {
		path := filepath.Join(t.TempDir(), "output.log")
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		o := &output{log: f, grew: &signal{}, tasks: &ansible.RealTasks{},
			values: newValueHider([]string{"failed", "web-1"})}
		for rest := text; rest != ""; {
			n := min(size, len(rest))
			if _, err := o.Write([]byte(rest[:n])); err != nil {
				t.Fatal(err)
			}
			rest = rest[n:]
		}
		if err := o.close(); err != nil {
			t.Fatal(err)
		}
		hosts, found := o.recap.Hosts()
		want := map[string]ansible.Counts{"web-1": {OK: 1}, "db-1": {OK: 2, Changed: 1}}
		if !found || !maps.Equal(hosts, want) {
			t.Fatalf("in pieces of %d: summary %v (found %v), want %v", size, hosts, found, want)
		}
		oc := decide([]chosen{{ID: 1, Name: "web-1"}, {ID: 2, Name: "db-1"}}, hosts, 0, []string{"all"})
		if oc.Status != StatusSucceeded {
			t.Fatalf("in pieces of %d: the run %s, want it to succeed: %+v", size, oc.Status, oc)
		}
		if got := o.hideText(o.recap.Unmatched()); !slices.Equal(got, []string{"********_hosts"}) {
			t.Errorf("in pieces of %d: hosts asked for %q, want them hidden", size, got)
		}
		if got := o.hideText(o.tasks.Names()); !slices.Equal(got, []string{"say ********"}) {
			t.Errorf("in pieces of %d: tasks that ran %q, want them hidden", size, got)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := string(b); strings.Contains(got, "failed") || strings.Contains(got, "web-1") ||
			!strings.Contains(got, "ok: [********]\n") || !strings.Contains(got, "\n********                      : ok=1 ") {
			t.Fatalf("in pieces of %d: output.log holds a value:\n%s", size, got)
		}
	}
	if got := (&output{}).hideText([]string{"failed"}); !slices.Equal(got, []string{"failed"}) {
		t.Errorf("a run without secrets hides %q", got)
	}
}

func TestValueHiderHide(t *testing.T) {
	h := newValueHider([]string{"made-up-value-123", "made-up", "pa\"ss-wörd"})
	for _, tc := range []struct{ in, want string }{
		{"made-up-value-123 made-up made-up-val", "******** ******** ********-val"},
		{`"pa\"ss-w\u00f6rd" pa"ss-wörd`, `"********" ********`},
		{"nothing", "nothing"},
		{"", ""},
	} {
		if got := h.hide(tc.in); got != tc.want {
			t.Errorf("hide(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if got := hidden(newValueHider([]string{"made-up-value-123", "made-up", "pa\"ss-wörd"}), tc.in, 1); got != tc.want {
			t.Errorf("write hides %q as %q, hide as %q", tc.in, got, tc.want)
		}
	}
}

// Acceptance: a run cancelled part-way marks as stopped the servers
// Ansible's summary did not name, and keeps the others' results.
func TestStoppedOutcomeMarksUnnamedServers(t *testing.T) {
	servers := []chosen{{ID: 1, Name: "web-1"}, {ID: 2, Name: "db-1"}, {ID: 3, Name: "web-3"}}
	summary := map[string]ansible.Counts{"web-1": {OK: 2, Changed: 1}, "web-3": {Failed: 1}}
	for _, reason := range []string{ReasonCancelled, ReasonTimedOut, ReasonRestarted} {
		oc := stoppedOutcome(decide(servers, summary, 130, []string{"all"}), reason, 60)
		want := []string{ResultChanged, ResultStopped, ResultFailed}
		for i, r := range oc.Results {
			if r.Status != want[i] {
				t.Errorf("%s: %s is %s, want %s", reason, r.ServerName, r.Status, want[i])
			}
		}
	}
	// A run that ends by itself leaves an unnamed server not_targeted.
	oc := decide(servers, summary, 2, []string{"all"})
	if oc.Results[1].Status != ResultNotTargeted {
		t.Errorf("db-1 is %s in a run that ended by itself", oc.Results[1].Status)
	}
}
