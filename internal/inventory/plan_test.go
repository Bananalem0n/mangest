package inventory

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"mangest/internal/ansible"
)

func listed(name string, groups []string, vars map[string]ansible.Value) ansible.ListedHost {
	return ansible.ListedHost{Name: name, Groups: groups, Vars: vars}
}

func text(s string) ansible.Value { return ansible.Value{Text: s, Plain: true} }

func TestPlan(t *testing.T) {
	nobody := func(string) bool { return false }
	in := []ansible.ListedHost{
		listed("z-default", nil, nil),
		listed("a-full", []string{"web"}, map[string]ansible.Value{
			ansible.VarHost: text("192.0.2.10"), ansible.VarPort: text("2222"), ansible.VarUser: text("deploy"), ansible.VarConnection: text("paramiko"),
		}),
		listed("smart", nil, map[string]ansible.Value{ansible.VarConnection: text("smart")}),
		listed("fqcn", nil, map[string]ansible.Value{ansible.VarConnection: text("ansible.builtin.ssh")}),
		listed("here", []string{"lab"}, map[string]ansible.Value{
			ansible.VarConnection: text("local"), ansible.VarHost: text("192.0.2.20"), ansible.VarPort: text("2200"), ansible.VarUser: text("ops"),
		}),
		listed("here-default", []string{"lab"}, map[string]ansible.Value{ansible.VarConnection: text("ansible.builtin.local")}),
		listed("Web.Example_1", nil, map[string]ansible.Value{ansible.VarHost: text("")}),
	}
	hosts, skipped := Plan(in, nobody)
	got, _ := json.Marshal(hosts)
	want := `[` +
		`{"name":"Web.Example_1","address":"Web.Example_1","ssh_port":22,"ssh_user":"","connection":"ssh","groups":[]},` +
		`{"name":"a-full","address":"192.0.2.10","ssh_port":2222,"ssh_user":"deploy","connection":"ssh","groups":["web"]},` +
		`{"name":"fqcn","address":"fqcn","ssh_port":22,"ssh_user":"","connection":"ssh","groups":[]},` +
		`{"name":"here","address":"192.0.2.20","ssh_port":2200,"ssh_user":"ops","connection":"local","groups":["lab"]},` +
		`{"name":"here-default","address":"here-default","ssh_port":22,"ssh_user":"","connection":"local","groups":["lab"]},` +
		`{"name":"smart","address":"smart","ssh_port":22,"ssh_user":"","connection":"ssh","groups":[]},` +
		`{"name":"z-default","address":"z-default","ssh_port":22,"ssh_user":"","connection":"ssh","groups":[]}]`
	if string(got) != want {
		t.Errorf("hosts\n %s\nwant\n %s", got, want)
	}
	if skipped == nil || len(skipped) != 0 {
		t.Errorf("skipped %v, want an empty list", skipped)
	}
}

func TestPlanSkips(t *testing.T) {
	taken := func(name string) bool { return name == "taken-1" }
	long := strings.Repeat("a", 254)
	in := []ansible.ListedHost{
		listed("t-host", nil, map[string]ansible.Value{ansible.VarHost: text("{{ lookup('pipe', 'id') }}")}),
		listed("t-port", nil, map[string]ansible.Value{ansible.VarPort: text("{{ port }}")}),
		listed("t-user", nil, map[string]ansible.Value{ansible.VarUser: text("x{{ u }}")}),
		listed("t-conn", nil, map[string]ansible.Value{ansible.VarConnection: text("{{ c }}")}),
		listed("winrm-1", nil, map[string]ansible.Value{ansible.VarConnection: text("winrm")}),
		listed("docker-1", nil, map[string]ansible.Value{ansible.VarConnection: text("community.docker.docker")}),
		listed("-dash", nil, nil),
		listed("bad name", nil, nil),
		listed(long, nil, nil),
		listed("taken-1", nil, nil),
		listed("list-1", nil, map[string]ansible.Value{ansible.VarHost: {}}),
		listed("port-1", nil, map[string]ansible.Value{ansible.VarPort: text("ssh")}),
		listed("port-2", nil, map[string]ansible.Value{ansible.VarPort: text("0")}),
		listed("port-3", nil, map[string]ansible.Value{ansible.VarPort: text("65536")}),
		listed("ok-1", nil, nil),
	}
	hosts, skipped := Plan(in, taken)
	if len(hosts) != 1 || hosts[0].Name != "ok-1" {
		t.Errorf("hosts %v, want ok-1", hosts)
	}
	reasons := map[string]string{}
	for _, s := range skipped {
		reasons[s.Name] = s.Reason
	}
	want := map[string]string{
		"t-host":         "Its address is worked out when a playbook runs, so mangest cannot know it.",
		"t-port":         "Its port is worked out when a playbook runs, so mangest cannot know it.",
		"t-user":         "Its user is worked out when a playbook runs, so mangest cannot know it.",
		"t-conn":         "Its connection is worked out when a playbook runs, so mangest cannot know it.",
		"winrm-1":        `It is reached with the "winrm" connection, and mangest only reaches servers over ssh, or this machine itself.`,
		"docker-1":       `It is reached with the "community.docker.docker" connection, and mangest only reaches servers over ssh, or this machine itself.`,
		"-dash":          "Its name is not one mangest can use: letters, digits, dots, hyphens and underscores, starting with a letter or digit, at most 253 characters.",
		"bad name":       "Its name is not one mangest can use: letters, digits, dots, hyphens and underscores, starting with a letter or digit, at most 253 characters.",
		long[:253] + "…": "Its name is not one mangest can use: letters, digits, dots, hyphens and underscores, starting with a letter or digit, at most 253 characters.",
		"taken-1":        "The project already has a server with this name, added by hand or from another file, so this host is left out.",
		"list-1":         "Its address in the file is not a single value, so mangest cannot use it.",
		"port-1":         "Its port in the file is not a number from 1 to 65535.",
		"port-2":         "Its port in the file is not a number from 1 to 65535.",
		"port-3":         "Its port in the file is not a number from 1 to 65535.",
	}
	for name, reason := range want {
		if reasons[name] != reason {
			t.Errorf("%.20s: reason %q, want %q", name, reasons[name], reason)
		}
	}
	if len(skipped) != len(want) {
		t.Errorf("%d skipped, want %d", len(skipped), len(want))
	}
	got := names(skipped, func(s Skipped) string { return s.Name })
	if !slices.IsSorted(got) {
		t.Errorf("skipped not sorted by name: %v", got)
	}
	// A name of 253 characters is allowed. It needs an address of its own:
	// as one label it is no host name to reach (docs/api-slice-7.md, "Which
	// addresses are taken").
	if hosts, _ := Plan([]ansible.ListedHost{listed(long[:253], nil, map[string]ansible.Value{ansible.VarHost: text("192.0.2.10")})}, taken); len(hosts) != 1 {
		t.Error("a 253-character name was skipped")
	}
}
