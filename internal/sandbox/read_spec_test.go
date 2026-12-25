package sandbox

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestReadUnitSpec(t *testing.T) {
	for _, tc := range []struct {
		spec string
		argv []string
	}{
		{`{"op":"inventory","file":"hosts.ini"}`, []string{"/usr/bin/ansible-inventory", "--list", "--inventory", "/work/src/hosts.ini"}},
		{`{"op":"targets","file":"hosts.ini","other":true,"play":"p.yml"}`, []string{"/usr/bin/ansible-playbook", "--inventory", "/work/ro/other/hosts.ini", "--list-hosts", "--", "p.yml"}},
		{`{"op":"ping","file":"hosts.ini"}`, []string{"/usr/bin/ansible", "*", "--inventory", "/work/src/hosts.ini", "--limit", "@/work/ro/limit", "--module-name", "ansible.builtin.ping"}},
	} {
		var spec Spec
		if err := json.Unmarshal([]byte(`{"read":`+tc.spec+`}`), &spec); err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(spec)
		argv, env, err := decodeSpec(b)
		if err != nil || !slices.Equal(argv, tc.argv) || !slices.Contains(env, "HOME=/tmp/home") {
			t.Fatal(tc.spec, argv, err)
		}
	}
}
func TestReadSpecRejectsMixedOrOpenCommands(t *testing.T) {
	for _, s := range []Spec{
		{Read: &readSpec{Op: "command", File: "hosts"}},
		{Read: &readSpec{Op: "inventory", File: "../hosts"}},
		{Read: &readSpec{Op: "inventory", File: "/etc/hosts"}},
		{Read: &readSpec{Op: "inventory", File: "hosts,extra"}},
		{Read: &readSpec{Op: "inventory", File: "hosts", Overlay: true}},
		{Read: &readSpec{Op: "ping", File: "hosts", Other: true}},
		{Read: &readSpec{Op: "setup", File: "hosts", Play: "play.yml"}},
		{Read: &readSpec{Op: "targets", Play: "p.yml", Other: true}},
		{Read: &readSpec{Op: "targets", Play: "a/../p.yml"}},
		{Read: &readSpec{Op: "targets", Play: "p.yml"}, Playbook: "p.yml"},
		{Read: &readSpec{Op: "targets", Play: "p.yml"}, SSH: true},
	} {
		b, _ := json.Marshal(s)
		if _, _, err := decodeSpec(b); err == nil {
			t.Errorf("accepted %s", b)
		}
	}
	b, _ := json.Marshal(Spec{Read: &readSpec{Op: "setup", File: "hosts"}})
	for _, key := range []string{`"argv":["sh"],`, `"env":["PATH=bad"],`, `"op":"ping",`} {
		raw := strings.Replace(string(b), `"op":`, key+`"op":`, 1)
		if _, _, err := decodeSpec([]byte(raw)); err == nil {
			t.Fatal(raw)
		}
	}
}
