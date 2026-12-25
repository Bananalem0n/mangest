package runs

import (
	"os"
	"strings"
	"testing"

	"mangest/internal/ansible"
	"mangest/internal/ansible/ansibletest"
	"mangest/internal/repos/repotest"
)

// TestMain keeps git off the user's settings and credentials, and every
// test off SSH and sudo: see repotest.IsolateGit and ansibletest.Main.
func TestMain(m *testing.M) {
	if err := repotest.IsolateGit(); err != nil {
		os.Stderr.WriteString("runs: " + err.Error() + "\n")
		os.Exit(1)
	}
	os.Exit(ansibletest.Main(m))
}

func TestDecide(t *testing.T) {
	web := chosen{ID: 1, Name: "web-1", Groups: []string{"web"}}
	db := chosen{ID: 2, Name: "db-1", Groups: []string{"db", "eu"}}
	bare := chosen{ID: 3, Name: "bare-1"}
	for _, tc := range []struct {
		name     string
		servers  []chosen
		hosts    map[string]ansible.Counts
		exit     int
		pbHosts  []string
		status   string
		reason   string
		results  []string
		messages []string
	}{
		{"succeeded", []chosen{web, db}, map[string]ansible.Counts{
			"web-1": {OK: 2, Changed: 1}, "db-1": {OK: 1},
		}, 0, []string{"all"}, StatusSucceeded, "", []string{ResultChanged, ResultOK},
			[]string{"web-1 and db-1"}},
		{"succeeded with a server left out", []chosen{web, db}, map[string]ansible.Counts{
			"web-1": {OK: 1},
		}, 0, []string{"web"}, StatusSucceeded, "", []string{ResultOK, ResultNotTargeted},
			[]string{"web-1", "did not run on db-1"}},
		{"failed task", []chosen{web, db}, map[string]ansible.Counts{
			"web-1": {Failed: 1}, "db-1": {OK: 1, Skipped: 1},
		}, 2, []string{"all"}, StatusFailed, ReasonServerFailed, []string{ResultFailed, ResultOK},
			[]string{"A task failed on web-1"}},
		{"unreachable", []chosen{web, db}, map[string]ansible.Counts{
			"web-1": {OK: 1, Changed: 1}, "db-1": {Unreachable: 1},
		}, 4, []string{"all"}, StatusFailed, ReasonServerFailed, []string{ResultChanged, ResultUnreachable},
			[]string{"db-1 could not be reached"}},
		{"unreachable wins over failed on one server", []chosen{web}, map[string]ansible.Counts{
			"web-1": {Failed: 1, Unreachable: 1},
		}, 4, nil, StatusFailed, ReasonServerFailed, []string{ResultUnreachable},
			[]string{"web-1 could not be reached"}},
		{"failed and unreachable", []chosen{web, db, bare}, map[string]ansible.Counts{
			"web-1": {Failed: 1}, "db-1": {Unreachable: 1}, "bare-1": {Failed: 2},
		}, 4, nil, StatusFailed, ReasonServerFailed, []string{ResultFailed, ResultUnreachable, ResultFailed},
			[]string{"A task failed on web-1 and bare-1, and db-1 could not be reached"}},
		{"a failed server even with exit 0", []chosen{web}, map[string]ansible.Counts{
			"web-1": {Failed: 1},
		}, 0, nil, StatusFailed, ReasonServerFailed, []string{ResultFailed}, nil},
		{"no servers targeted", []chosen{db, bare}, map[string]ansible.Counts{},
			0, []string{"web", "web", " "}, StatusFailed, ReasonNoServersTargeted,
			[]string{ResultNotTargeted, ResultNotTargeted},
			[]string{"for web,", "db-1 is in the groups db and eu", "bare-1 is in no group", "Choose a server in web"}},
		{"no servers targeted, several plays", []chosen{web}, nil,
			0, []string{"db", "app:&eu"}, StatusFailed, ReasonNoServersTargeted, []string{ResultNotTargeted},
			[]string{"for db and app:&eu", "web-1 is in the group web", "in db or app:&eu"}},
		{"no servers targeted, hosts unknown", []chosen{web}, nil,
			0, nil, StatusFailed, ReasonNoServersTargeted, []string{ResultNotTargeted},
			[]string{"web-1 is in the group web"}},
		{"a summary naming only other hosts", []chosen{web}, map[string]ansible.Counts{"added-by-play": {OK: 1}},
			0, []string{"all"}, StatusFailed, ReasonNoServersTargeted, []string{ResultNotTargeted}, nil},
		{"ansible error", []chosen{web}, nil, 4, []string{"all"},
			StatusFailed, ReasonAnsibleError, []string{ResultNotTargeted}, []string{"stopped with an error"}},
		{"ansible error after some servers ran", []chosen{web, db}, map[string]ansible.Counts{"web-1": {OK: 1}},
			1, nil, StatusFailed, ReasonAnsibleError, []string{ResultOK, ResultNotTargeted}, nil},
		{"stopped by a signal", []chosen{web}, nil, -1, nil,
			StatusFailed, ReasonAnsibleError, []string{ResultNotTargeted}, []string{"was stopped"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oc := decide(tc.servers, tc.hosts, tc.exit, tc.pbHosts)
			if oc.Status != tc.status || oc.Reason != tc.reason {
				t.Errorf("status %q reason %q, want %q %q", oc.Status, oc.Reason, tc.status, tc.reason)
			}
			if len(oc.Results) != len(tc.servers) {
				t.Fatalf("%d results for %d servers", len(oc.Results), len(tc.servers))
			}
			for i, r := range oc.Results {
				s := tc.servers[i]
				if r.ServerID != s.ID || r.ServerName != s.Name || r.Status != tc.results[i] {
					t.Errorf("result %d: %+v, want server %d %s %s", i, r, s.ID, s.Name, tc.results[i])
				}
				if want := tc.hosts[s.Name]; r.Counts != want {
					t.Errorf("result %d counts %+v, want %+v", i, r.Counts, want)
				}
			}
			if oc.Message == "" {
				t.Error("no message")
			}
			for _, m := range tc.messages {
				if !strings.Contains(oc.Message, m) {
					t.Errorf("message %q lacks %q", oc.Message, m)
				}
			}
		})
	}
}

func TestJoin(t *testing.T) {
	for _, tc := range []struct {
		in   []string
		want string
	}{{nil, ""}, {[]string{"a"}, "a"}, {[]string{"a", "b"}, "a and b"}, {[]string{"a", "b", "c"}, "a, b and c"}} {
		if got := joinAnd(tc.in); got != tc.want {
			t.Errorf("%q: %q, want %q", tc.in, got, tc.want)
		}
	}
}
