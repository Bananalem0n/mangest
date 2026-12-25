package ansible

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// standInPlaybook puts on PATH an ansible-playbook that prints a version
// report shaped like Ansible's, with its python version taken from
// PYTHON_STAND_IN when that reaches it.
func standInPlaybook(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n" +
		"echo 'ansible-playbook [core 2.99.1]'\n" +
		"echo '  config file = None'\n" +
		"echo \"  python version = ${PYTHON_STAND_IN:-3.0.0} (main, Dec 1 2026, 00:00:00) [Clang 1] (/nowhere/bin/python3)\"\n" +
		"echo '  jinja version = 3.1.9'\n" +
		"echo '  pyyaml version = 6.0.2 (with libyaml v0.2.5)'\n"
	if err := os.WriteFile(filepath.Join(dir, "ansible-playbook"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// The versions a run records describe the environment Ansible runs
// in, the allow-listed one (childEnv), not mangest's whole environment: a
// setting only mangest has, such as PYTHONPATH, must not change what is
// recorded while the run itself never sees it.
func TestPlaybookVersionsSeeTheRunsEnvironment(t *testing.T) {
	standInPlaybook(t)
	t.Setenv("PYTHON_STAND_IN", "9.9.9")
	got, err := PlaybookVersions(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	want := Versions{Core: "2.99.1", Python: "3.0.0", Jinja: "3.1.9"}
	if got != want {
		t.Errorf("versions = %+v, want %+v: the probe saw a variable Ansible's run never gets", got, want)
	}
	if v, err := PlaybookVersion(context.Background(), t.TempDir()); err != nil || v != "2.99.1" {
		t.Errorf("PlaybookVersion = %q, %v, want the core version", v, err)
	}
}

// Only version numbers are kept: no path from the report (the python
// executable's, the module search path) is recorded.
func TestParseVersionsKeepsNoPath(t *testing.T) {
	out := "ansible-playbook [core 2.18.1]\n  config file = /home/someone/ansible.cfg\n" +
		"  configured module search path = ['/home/someone/.ansible/plugins/modules']\n" +
		"  python version = 3.13.1 (main, Dec  3 2024, 17:59:52) [Clang 16.0.0] (/opt/homebrew/bin/python3.13)\n" +
		"  jinja version = 3.1.5\n  libyaml = True\n"
	got := parseVersions(out)
	if got != (Versions{Core: "2.18.1", Python: "3.13.1", Jinja: "3.1.5"}) {
		t.Errorf("versions = %+v", got)
	}
	if strings.Contains(got.Python+got.Jinja+got.Core, "/") {
		t.Errorf("a path was kept: %+v", got)
	}
	if v := parseVersions("ansible-playbook 2.9.27\n"); v.Core != "2.9.27" || v.Python != "" || v.Jinja != "" {
		t.Errorf("classic report = %+v", v)
	}
}

// What the run's environment holds is recorded by name only, from
// the allow-list, never a value; a variable outside it is never named.
func TestPassedEnvNames(t *testing.T) {
	t.Setenv("MANGEST_EVIDENCE_CANARY", "do-not-pass")
	t.Setenv("SSH_AUTH_SOCK", "/tmp/not-an-agent")
	t.Setenv("LC_TIME", "C")
	names := PassedEnvNames()
	for _, n := range names {
		if strings.Contains(n, "=") {
			t.Errorf("a value was kept: %q", n)
		}
	}
	if slices.Contains(names, "MANGEST_EVIDENCE_CANARY") || slices.Contains(names, "SSH_AUTH_SOCK") {
		t.Errorf("names = %v, want no variable outside the allow-list", names)
	}
	if !slices.Contains(names, "PATH") || !slices.Contains(names, "LC_TIME") {
		t.Errorf("names = %v, want PATH and LC_TIME", names)
	}
	if !slices.IsSorted(names) {
		t.Errorf("names = %v, want sorted", names)
	}
}

// The settings mangest gives Ansible are named, never their values, which
// can hold the paths of a run's secret files.
func TestSettingNames(t *testing.T) {
	call := PlaybookCall{Dir: "/r", Playbook: "p.yml", Inventory: "/r/i", ExtraVars: "/r/a", VaultFile: "/r/.secrets/vault",
		BecomePasswordFile: "/r/.secrets/become", Config: "/r/src/ansible.cfg"}
	names, err := call.SettingNames()
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if strings.ContainsAny(n, "=/") {
			t.Errorf("setting %q holds a value", n)
		}
	}
	for _, want := range []string{"ANSIBLE_CONFIG", "ANSIBLE_HOST_KEY_CHECKING", "ANSIBLE_VAULT_PASSWORD_FILE", "ANSIBLE_INVENTORY_ENABLED"} {
		if !slices.Contains(names, want) {
			t.Errorf("names = %v, want %s", names, want)
		}
	}
}
