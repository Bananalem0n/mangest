package sandbox

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestUnitSpec(t *testing.T) {
	s := Spec{Playbook: "dir/p.yml", Tags: []string{"safe"}, Config: true, Check: true, SSH: true}
	raw, _ := json.Marshal(s)
	args, env, err := decodeSpec(raw)
	want := []string{"/usr/bin/ansible-playbook", "--inventory", "/work/ro/inventory.json",
		"--extra-vars", "@/work/ro/args.json", "--check", "--tags=safe", "--", "dir/p.yml"}
	if err != nil || !slices.Equal(args, want) || !slices.Contains(env, "HOME=/tmp/home") ||
		!slices.Contains(env, "ANSIBLE_CONFIG=/work/src/ansible.cfg") || !strings.Contains(strings.Join(env, " "), "/work/ro/known_hosts") {
		t.Fatal(args, env, err)
	}
	for _, bad := range []Spec{{Playbook: "../p"}, {Playbook: "/bin/sh"}, {Playbook: "x/../p"}, {Playbook: "p", Tags: []string{"bad,tag"}}} {
		b, _ := json.Marshal(bad)
		if _, _, err := decodeSpec(b); err == nil {
			t.Fatal("accepted invalid command")
		}
	}
	for _, bad := range []string{`{"playbook":"p","env":["X=1"]}`, `{"playbook":"p","playbook":"q"}`, string(raw) + `{}`, strings.Repeat("a", 1<<20)} {
		if _, _, err := decodeSpec([]byte(bad)); err == nil {
			t.Fatal("accepted bad spec")
		}
	}
}
