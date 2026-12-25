package ansible

import (
	"slices"
	"strings"
	"testing"
)

func TestSSHArgsForcesNullConfigAndPrivateKnownHosts(t *testing.T) {
	const knownHosts = "/work/ro/known_hosts"
	for _, become := range []bool{false, true} {
		env, err := UnitSSHEnv(knownHosts, become)
		if err != nil {
			t.Fatalf("UnitSSHEnv(become=%v): %v", become, err)
		}
		var ssh string
		for _, entry := range env {
			if args, ok := strings.CutPrefix(entry, "ANSIBLE_SSH_ARGS="); ok {
				ssh = args
			}
		}
		for _, want := range []string{
			"-F /dev/null",
			"GlobalKnownHostsFile=/dev/null",
			"KnownHostsCommand=none",
			"UpdateHostKeys=no",
			"StrictHostKeyChecking=yes",
			`UserKnownHostsFile="/work/ro/known_hosts"`,
			"BatchMode=yes",
			"IdentitiesOnly=yes",
		} {
			if !strings.Contains(ssh, want) {
				t.Errorf("UnitSSHEnv(become=%v) SSH args = %q, want %q", become, ssh, want)
			}
		}
		if !slices.Contains(env, "ANSIBLE_HOST_KEY_CHECKING=True") {
			t.Errorf("UnitSSHEnv(become=%v) lacks ANSIBLE_HOST_KEY_CHECKING=True: %q", become, env)
		}
	}
}
