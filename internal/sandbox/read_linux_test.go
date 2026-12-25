//go:build linux

package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mangest/internal/ansible"
)

// Run separately from the task integration suite, which wipes its DATA.
// The installed unit and binary must match this checkout. No host setup here.
func TestIsolationReadVarsPlugin(t *testing.T) {
	if os.Getenv("MANGEST_TEST_RUNNER") != "systemd" {
		t.Skip("requires the disposable systemd runner fixture")
	}
	data := os.Getenv("MANGEST_TEST_DATA")
	if !filepath.IsAbs(data) || filepath.Clean(data) != data || data == "/" || os.Geteuid() == 0 {
		t.Fatal("use the unprivileged fixture account and absolute test DATA")
	}
	m, err := Installed(Capability{Backend: "systemd", Available: true})
	if err != nil || m == nil {
		t.Fatal("runner unavailable", err)
	}
	reads := &Reads{Manager: m, DataDir: data}
	canary, err := os.CreateTemp(data, "read-canary-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(canary.Name())
	if _, err := canary.WriteString("probe"); err != nil {
		t.Fatal(err)
	}
	if err := canary.Close(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	put := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put("hosts.ini", "localbox ansible_connection=local\n")
	put("play.yml", "- hosts: all\n  gather_facts: false\n  tasks: []\n")
	if hosts, err := reads.Inventory(t.Context(), ansible.ListCall{Dir: dir, File: "hosts.ini", Timeout: 30 * time.Second}); err != nil || len(hosts) != 1 || hosts[0].Name != "localbox" {
		t.Fatal("inventory", err)
	}
	if plays, err := reads.Targets(t.Context(), ansible.ListHostsCall{Dir: dir, Playbook: "play.yml", FromFile: true}, "hosts.ini", "", nil); err != nil || len(plays) != 1 || len(plays[0].Hosts) != 1 || plays[0].Hosts[0] != "localbox" {
		t.Fatal("targets", err)
	}
	put("ansible.cfg", "[defaults]\nvars_plugins = ./vars_plugins\nvars_plugins_enabled = probe\n")
	if err := os.Mkdir(filepath.Join(dir, "vars_plugins"), 0700); err != nil {
		t.Fatal(err)
	}
	put("visible", "probe")
	call := ansible.ModuleCall{Host: ansible.Host{Name: "localbox", Connection: "local"}, Module: "ansible.builtin.ping", File: &ansible.FileInventory{Dir: dir, Path: "hosts.ini", Config: filepath.Join(dir, "ansible.cfg")}}
	// A visible control must break ping, or the plugin was never exercised.
	for _, path := range []string{"/work/src/visible", canary.Name()} {
		put("vars_plugins/probe.py", fmt.Sprintf(`from ansible.plugins.vars import BaseVarsPlugin
from ansible.errors import AnsibleError
class VarsModule(BaseVarsPlugin):
    REQUIRES_ENABLED = True
    def get_vars(self, loader, path, entities, **kwargs):
        try:
            with open(%q, 'rb') as f:
                visible = f.read() == b'probe'
        except (FileNotFoundError, PermissionError):
            return {}
        if visible:
            raise AnsibleError('visible control')
        return {}
`, path))
		res, err := reads.Module(t.Context(), call)
		if err != nil {
			t.Fatal(err)
		}
		if path == canary.Name() {
			if res.ExitCode != 0 || res.Host == nil || res.Host.Ping != "pong" {
				t.Fatal("plugin could read DATA or isolated ping failed")
			}
		} else if res.ExitCode == 0 {
			t.Fatal("control did not run the vars plugin")
		}
	}
	call.Module = "ansible.builtin.setup"
	call.Args = ansible.SetupArgs
	if res, err := reads.Module(t.Context(), call); err != nil || res.ExitCode != 0 || res.Host == nil || res.Host.Facts == nil {
		t.Fatal("isolated setup failed", err)
	}
}
