package revisions

import (
	"encoding/json"
	"strings"
	"testing"
)

func bindingJSON(t *testing.T, servers []boundServer, creds ...credRef) string {
	t.Helper()
	rec := record{V: 1, Servers: servers, ValueCredentials: creds}
	rec.Repository.ID, rec.Repository.Commit = 1, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func fieldOf(tg Target, name string) TargetField {
	for _, f := range tg.Fields {
		if f.Field == name {
			return f
		}
	}
	return TargetField{}
}

// Owner ruling 4C: baseline, candidate and live side by side; a server whose
// name stayed while its address moved is flagged; servers added or dropped
// since the approved revision are said; rows that differ come first. The key
// file path is never shown.
func TestCompareTargets(t *testing.T) {
	web1 := boundServer{ID: 1, Name: "web-1", Connection: "ssh", Address: "10.0.4.12", Port: 22, SSHUser: "deploy", KeyPath: "/k/deploy", KeyPathSet: true, Groups: []string{"web"}}
	web2 := boundServer{ID: 2, Name: "web-2", Connection: "ssh", Address: "10.0.4.20", Port: 22, SSHUser: "deploy", Groups: []string{"web"}}
	old := boundServer{ID: 3, Name: "old-1", Connection: "ssh", Address: "10.0.4.99", Port: 22}
	moved := web1
	moved.Address = "10.0.4.31"
	base := bindingJSON(t, []boundServer{web1, web2, old})
	cand := bindingJSON(t, []boundServer{moved, web2})
	var live Binding
	live.rec.Servers = []boundServer{moved, web2}
	got := CompareTargets(base, cand, &live)
	if len(got) != 3 {
		t.Fatalf("targets = %+v, want 3", got)
	}
	if got[0].Name != "web-1" || !strings.Contains(strings.Join(got[0].Flags, ","), "same_name_different_endpoint") {
		t.Errorf("first target = %+v, want web-1 flagged same name, different endpoint", got[0])
	}
	if a := fieldOf(got[0], "address"); a.Baseline != "10.0.4.12" || a.Candidate != "10.0.4.31" || a.Actual != "10.0.4.31" || !a.Changed {
		t.Errorf("web-1 address = %+v", a)
	}
	if got[1].Name != "old-1" || !strings.Contains(strings.Join(got[1].Flags, ","), "not_in_this_request") || fieldOf(got[1], "address").Candidate != "" {
		t.Errorf("second target = %+v, want old-1, dropped since the approved revision", got[1])
	}
	if got[2].Name != "web-2" || len(got[2].Flags) != 0 {
		t.Errorf("third target = %+v, want web-2 unchanged", got[2])
	}
	raw, _ := json.Marshal(got)
	if strings.Contains(string(raw), "/k/deploy") {
		t.Errorf("targets show the key file path: %s", raw)
	}
	// No baseline: the baseline column is empty and nothing is "added".
	first := CompareTargets("", cand, &live)
	if len(first) != 2 || fieldOf(first[0], "address").Baseline != "" || len(first[0].Flags) != 0 {
		t.Errorf("first request targets = %+v", first)
	}
}

// Identity: each credential by role, with what happened to it since the
// approved revision and since the request: replaced by another, or its
// value replaced. Never a value.
func TestCompareIdentity(t *testing.T) {
	a := boundServer{ID: 1, Name: "web-1", SSHCredential: &credRef{ID: 9, ValueVersion: 1}, BecomeCredential: &credRef{ID: 10, ValueVersion: 1}}
	b := a
	b.SSHCredential = &credRef{ID: 9, ValueVersion: 2}
	b.BecomeCredential = &credRef{ID: 11, ValueVersion: 1}
	base := bindingJSON(t, []boundServer{a})
	cand := bindingJSON(t, []boundServer{b})
	var live Binding
	c := b
	c.BecomeCredential = nil
	live.rec.Servers = []boundServer{c}
	rows := CompareIdentity(base, cand, &live)
	want := map[string][2]string{"login": {"value_replaced", "unchanged"}, "become": {"replaced", "removed"}}
	if len(rows) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	for _, r := range rows {
		if w := want[r.Role]; r.SinceBaseline != w[0] || r.SinceRequest != w[1] {
			t.Errorf("%s = %+v, want %v", r.Role, r, w)
		}
	}
}
