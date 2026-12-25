package sandbox

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// A followed file runs with the same files a direct run is given: the
// repository's file, the limit, the overlay and settings, and a vault
// password that opens nothing, all at fixed unit paths.
func TestUnitSpecFile(t *testing.T) {
	s := Spec{Playbook: "p.yml", SSH: true, File: "inventory/hosts.yml"}
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	args, env, err := decodeSpec(raw)
	want := []string{"/usr/bin/ansible-playbook", "--inventory", "/work/src/inventory/hosts.yml", "--inventory", "/work/ro/overlay.yml",
		"--extra-vars", "@/work/ro/args.json", "--extra-vars", "@/work/ro/settings.json", "--limit", "@/work/ro/limit", "--", "p.yml"}
	if err != nil || !slices.Equal(args, want) {
		t.Fatal(args, err)
	}
	for _, v := range []string{"ANSIBLE_INVENTORY_ENABLED=ansible.builtin.ini,ansible.builtin.yaml", "ANSIBLE_INVENTORY_ANY_UNPARSED_IS_FAILED=True",
		"ANSIBLE_VAULT_PASSWORD_FILE=/work/ro/vault-password", "ANSIBLE_VAULT_IDENTITY_LIST=mangest@/work/ro/vault-password", "ANSIBLE_HOST_KEY_CHECKING=True",
		"ANSIBLE_CALLBACKS_ENABLED=ansible.builtin.default", "ANSIBLE_CALLBACK_RESULT_FORMAT=json", "ANSIBLE_LOG_PATH=/dev/null"} {
		if !slices.Contains(env, v) {
			t.Error("missing", v)
		}
	}
	names := map[string]int{}
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		names[name]++
	}
	for name, n := range names {
		if n > 1 && name != "ANSIBLE_LOG_PATH" {
			t.Error("repeated", name)
		}
	}
	if j := strings.Join(env, " "); !strings.Contains(j, "StrictHostKeyChecking=yes") || !strings.Contains(j, "/work/ro/known_hosts") {
		t.Error("strict known hosts missing")
	}
	for _, bad := range []Spec{
		{Playbook: "p.yml", SSH: true, File: "../hosts.yml"},
		{Playbook: "p.yml", SSH: true, File: "/etc/hosts.yml"},
		{Playbook: "p.yml", SSH: true, File: "a,b.yml"},
		{Playbook: "p.yml", SSH: true, File: "./hosts.yml"},
		{Playbook: "p.yml", SSH: true, File: "hosts.ini"},
		{Playbook: "p.yml", SSH: true, File: "hosts"},
		{Playbook: "p.yml", File: "hosts.yml"},
		{Playbook: "p.yml", SSH: true, File: "hosts.yml", BecomeOverlay: true, CredentialRun: 1},
		{Read: &readSpec{Op: "inventory", File: "hosts.yml"}, File: "hosts.yml"},
	} {
		b, _ := json.Marshal(bad)
		if _, _, err := decodeSpec(b); err == nil {
			t.Errorf("accepted %s", b)
		}
	}
}
