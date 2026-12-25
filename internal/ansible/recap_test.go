package ansible

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func recording(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "recap", name+".txt"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const longName = "db-primary-eu-west-1-replica-02"

// The recordings are real ansible-playbook output (testdata/recap/README.md).
// Host names hold "-", and one is longer than the 26 characters the summary
// pads names to.
func TestParseRecapRecorded(t *testing.T) {
	for _, tc := range []struct {
		name  string
		found bool
		want  map[string]Counts
	}{
		{"fetch-two-servers", true, map[string]Counts{
			"web-1":  {OK: 2, Changed: 1},
			longName: {OK: 2, Changed: 1},
		}},
		{"task-failed", true, map[string]Counts{
			"web-1":  {Failed: 1},
			longName: {OK: 1, Skipped: 1},
		}},
		{"no-hosts-matched", true, map[string]Counts{}},
		{"unknown-module", false, map[string]Counts{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, found := ParseRecap(recording(t, tc.name))
			if found != tc.found {
				t.Errorf("found %v, want %v", found, tc.found)
			}
			if !maps.Equal(got, tc.want) {
				t.Errorf("hosts %+v, want %+v", got, tc.want)
			}
		})
	}
}

// Output cut off part-way through a summary line, as when Ansible is
// killed, gives the hosts whose lines ended, and none of the cut one.
func TestParseRecapCutOffMidLine(t *testing.T) {
	out := recording(t, "task-failed")
	last := strings.LastIndex(out, "web-1 ")
	for _, cut := range []int{
		last + len("web-1   "),
		last + len("web-1                      : ok=0    changed=0    unreachable=0    failed=1"),
		strings.LastIndex(out, "\n") - 1, // all but the line ending
	} {
		got, found := ParseRecap(out[:cut])
		if !found {
			t.Fatalf("cut at %d: no summary found", cut)
		}
		want := map[string]Counts{longName: {OK: 1, Skipped: 1}}
		if !maps.Equal(got, want) {
			t.Errorf("cut at %d (%q): hosts %+v, want %+v", cut, out[last:cut], got, want)
		}
	}

	// Cut inside the header: no summary yet.
	header := strings.Index(out, "PLAY RECAP")
	if got, found := ParseRecap(out[:header+4]); found || len(got) != 0 {
		t.Errorf("cut in the header: found %v, hosts %+v", found, got)
	}
}

func TestParseRecapMissing(t *testing.T) {
	for _, out := range []string{"", "\n", "PLAY [x] ****\n\nTASK [y] ****\nfatal: [web-1]: FAILED! => {}\n"} {
		if got, found := ParseRecap(out); found || len(got) != 0 {
			t.Errorf("%q: found %v, hosts %+v", out, found, got)
		}
	}
}

func TestParseRecapEdges(t *testing.T) {
	line := func(host, ok string) string {
		return host + " : ok=" + ok + "    changed=0    unreachable=0    failed=0    skipped=0    rescued=0    ignored=0   \n"
	}
	t.Run("only the last summary counts", func(t *testing.T) {
		out := "PLAY RECAP ***\n" + line("old-1", "1") + "\nPLAY RECAP ***\n" + line("new-1", "2") + "\n"
		got, _ := ParseRecap(out)
		if want := map[string]Counts{"new-1": {OK: 2}}; !maps.Equal(got, want) {
			t.Errorf("hosts %+v, want %+v", got, want)
		}
	})
	t.Run("lines after the blank line are not hosts", func(t *testing.T) {
		out := "PLAY RECAP ***\n" + line("web-1", "1") + "\nPlaybook run took 0 days\n" + line("late-1", "1")
		got, _ := ParseRecap(out)
		if want := map[string]Counts{"web-1": {OK: 1}}; !maps.Equal(got, want) {
			t.Errorf("hosts %+v, want %+v", got, want)
		}
	})
	t.Run("a warning inside the block is passed over", func(t *testing.T) {
		out := "PLAY RECAP ***\n" + line("web-1", "1") + "[WARNING]: something\n" + line("web-2", "3") + "\n"
		got, _ := ParseRecap(out)
		if want := map[string]Counts{"web-1": {OK: 1}, "web-2": {OK: 3}}; !maps.Equal(got, want) {
			t.Errorf("hosts %+v, want %+v", got, want)
		}
	})
	t.Run("colour codes and carriage returns", func(t *testing.T) {
		out := "\x1b[0;33mPLAY RECAP ***\x1b[0m\r\n" + "\x1b[0;32mweb-1\x1b[0m                      : \x1b[0;32mok=12  \x1b[0m changed=0    unreachable=1    failed=0    skipped=0    rescued=0    ignored=0   \r\n\r\n"
		got, found := ParseRecap(out)
		if want := map[string]Counts{"web-1": {OK: 12, Unreachable: 1}}; !found || !maps.Equal(got, want) {
			t.Errorf("found %v, hosts %+v, want %+v", found, got, want)
		}
	})
	t.Run("counts too large for an int", func(t *testing.T) {
		out := "PLAY RECAP ***\n" + line("web-1", "99999999999999999999999") + "\n"
		got, found := ParseRecap(out)
		if !found || len(got) != 0 {
			t.Errorf("found %v, hosts %+v", found, got)
		}
	})
}

// Ansible warns of each hosts pattern that matched nothing; Recap names
// each once, in order, from the real recording and from edge lines.
func TestRecapUnmatched(t *testing.T) {
	var r Recap
	for _, l := range strings.Split(recording(t, "no-hosts-matched"), "\n") {
		r.Line(l)
	}
	if got := r.Unmatched(); !slices.Equal(got, []string{"db"}) {
		t.Errorf("unmatched %q, want [db]", got)
	}
	var none Recap
	for _, l := range strings.Split(recording(t, "fetch-two-servers"), "\n") {
		none.Line(l)
	}
	if got := none.Unmatched(); len(got) != 0 {
		t.Errorf("unmatched %q, want none", got)
	}

	var edges Recap
	for _, l := range []string{
		"[WARNING]: Could not match supplied host pattern, ignoring: web-eu",
		"\x1b[1;35m[WARNING]: Could not match supplied host pattern, ignoring: db:&prod\x1b[0m\r",
		"[WARNING]: Could not match supplied host pattern, ignoring: web-eu",
		"[WARNING]: Could not match supplied host pattern, ignoring: ",
		"  [WARNING]: Could not match supplied host pattern, ignoring: indented",
		"PLAY RECAP *********",
		"",
	} {
		edges.Line(l)
	}
	got := edges.Unmatched()
	if !slices.Equal(got, []string{"web-eu", "db:&prod"}) {
		t.Errorf("unmatched %q, want [web-eu db:&prod]", got)
	}
	got[0] = "changed"
	if edges.Unmatched()[0] != "web-eu" {
		t.Error("Unmatched returned its own slice, not a copy")
	}
}

// Fed line by line, Recap gives what ParseRecap gives for the whole text.
func TestRecapLineByLine(t *testing.T) {
	out := recording(t, "fetch-two-servers")
	var r Recap
	for _, l := range strings.SplitAfter(out, "\n") {
		if strings.HasSuffix(l, "\n") {
			r.Line(strings.TrimSuffix(l, "\n"))
		}
	}
	got, found := r.Hosts()
	want, wantFound := ParseRecap(out)
	if found != wantFound || !maps.Equal(got, want) {
		t.Errorf("line by line %v %+v, whole %v %+v", found, got, wantFound, want)
	}
	got["web-1"] = Counts{}
	if again, _ := r.Hosts(); again["web-1"] == (Counts{}) {
		t.Error("Hosts returned its own map, not a copy")
	}
}
