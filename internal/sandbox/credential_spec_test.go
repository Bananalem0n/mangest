package sandbox

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestUnitCredentialSpec(t *testing.T) {
	s := Spec{Playbook: "site.yml", CredentialRun: 27, SecretVars: true}
	raw, _ := json.Marshal(s)
	args, env, err := decodeSpec(raw)
	if err != nil || !slices.Contains(args, "@/run/credentials/mangest-run@27.service/run_secret_args.json") || !slices.Contains(env, "ANSIBLE_CALLBACK_RESULT_FORMAT=json") {
		t.Fatal("missing private task variables")
	}
	for _, bad := range []Spec{{CredentialRun: -1, SecretVars: true}, {CredentialRun: 1}, {SecretVars: true}, {CredentialRun: 1, BecomeOverlay: true}, {SSH: true, BecomeOverlay: true}} {
		bad.Playbook = "p.yml"
		raw, _ := json.Marshal(bad)
		if _, _, err := decodeSpec(raw); err == nil {
			t.Error("invalid credential scope accepted")
		}
	}
	s = Spec{Playbook: "site.yml", SSH: true}
	raw, _ = json.Marshal(s)
	_, env, err = decodeSpec(raw)
	if err != nil || !slices.Contains(env, "ANSIBLE_CALLBACKS_ENABLED=ansible.builtin.default") {
		t.Fatal("SSH-only run can enable unfiltered callbacks")
	}
}
