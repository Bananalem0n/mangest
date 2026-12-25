package ansible

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestChildEnvDoesNotInheritSecretsOrAgent(t *testing.T) {
	for _, kv := range []string{"SSH_AUTH_SOCK=/tmp/agent", "AWS_SECRET_ACCESS_KEY=secret", "ANSIBLE_LOG_PATH=/tmp/log", "HTTPS_PROXY=http://proxy"} {
		name, value, _ := strings.Cut(kv, "=")
		t.Setenv(name, value)
	}
	env := childEnv("ANSIBLE_NOCOLOR=1")
	for _, bad := range []string{"SSH_AUTH_SOCK=/tmp/agent", "AWS_SECRET_ACCESS_KEY=secret", "ANSIBLE_LOG_PATH=/tmp/log", "HTTPS_PROXY=http://proxy"} {
		if slices.Contains(env, bad) {
			t.Fatalf("inherited %q", bad)
		}
	}
	if !slices.Contains(env, "ANSIBLE_NOCOLOR=1") {
		t.Fatal("missing explicit environment")
	}
	_ = os.Environ()
}
