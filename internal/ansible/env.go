package ansible

import (
	"os"
	"slices"
	"strings"
)

// passed are the variables of mangest's own environment a child keeps;
// every LC_ one too.
var passed = map[string]bool{"PATH": true, "HOME": true, "LANG": true, "LC_ALL": true, "LC_CTYPE": true, "TMPDIR": true, "USER": true, "LOGNAME": true}

// childEnv keeps repository-controlled processes from inheriting credentials,
// agent sockets, proxy settings, or Ansible configuration.
func childEnv(extra ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if passed[name] || strings.HasPrefix(name, "LC_") {
			env = append(env, kv)
		}
	}
	return append(env, extra...)
}

// PassedEnvNames names, sorted, the variables of mangest's environment a
// run's Ansible gets now. Names only: a value such as HOME's names a home
// folder, and is no part of a run's evidence.
func PassedEnvNames() []string {
	return envNames(childEnv())
}

// SettingNames names, sorted, the settings mangest gives Ansible's
// environment for c on top of PassedEnvNames. Names only: values can be the
// paths of a run's secret files.
func (c PlaybookCall) SettingNames() ([]string, error) {
	env, err := c.env()
	if err != nil {
		return nil, err
	}
	return envNames(env), nil
}

func envNames(env []string) []string {
	names := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}
