package ansible

import (
	"reflect"
	"testing"
)

// measuredListHosts is what ansible-core 2.21.4 printed on this machine for
// four plays, one of them matching nothing.
const measuredListHosts = `[WARNING]: Could not match supplied host pattern, ignoring: nomatch

playbook: playbooks/multi.yml

  play #1 (web:!canary): Web play	TAGS: []
    pattern: ['web:!canary']
    hosts (2):
      web-2
      web-1

  play #2 (db): DB play	TAGS: []
    pattern: ['db']
    hosts (1):
      db-1

  play #3 (all): Var play	TAGS: []
    pattern: ['all']
    hosts (4):
      db-1
      web-2
      canary-1
      web-1

  play #4 (nomatch): nomatch	TAGS: []
    pattern: ['nomatch']
    hosts (0):
`

// Acceptance: the parser reads the measured output into plays and
// host names, a play with no hosts and a warning before it included.
func TestParseListHosts(t *testing.T) {
	got, err := ParseListHosts(measuredListHosts)
	if err != nil {
		t.Fatal(err)
	}
	want := []PlayHosts{
		{Pattern: "web:!canary", Hosts: []string{"web-2", "web-1"}},
		{Pattern: "db", Hosts: []string{"db-1"}},
		{Pattern: "all", Hosts: []string{"db-1", "web-2", "canary-1", "web-1"}},
		{Pattern: "nomatch", Hosts: []string{}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
	if _, err := ParseListHosts("  play #1 (web): x\tTAGS: []\n    pattern: ['web']\n    hosts (2):\n      web-1\n"); err == nil {
		t.Error("a count that does not match the hosts listed was accepted")
	}
}
