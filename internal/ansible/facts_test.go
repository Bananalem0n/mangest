package ansible

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// fakeSecret stands for a secret in the environment of the server setup ran on.
const fakeSecret = "s3cr3t-in-the-environment-7f3a"

// setupAnswer is the JSON callback's output for a setup call on a Linux
// server, holding more than mangest asks for, the way a setup that ignores
// its filter would answer.
func setupAnswer(host string, facts string) string {
	return fmt.Sprintf(`{"plays": [{"tasks": [{"hosts": {%q: {
		"action": "ansible.builtin.setup", "changed": false,
		"ansible_facts": %s}}}]}]}`, host, facts)
}

const linuxFacts = `{
	"ansible_distribution": "Ubuntu",
	"ansible_distribution_version": "22.04",
	"ansible_os_family": "Debian",
	"ansible_kernel": "5.15.0-91-generic",
	"ansible_architecture": "x86_64",
	"ansible_processor_vcpus": 4,
	"ansible_memtotal_mb": 7951,
	"ansible_mounts": [
		{"mount": "/boot", "device": "/dev/sda1", "options": "rw,relatime", "size_total": 1000, "size_available": 500},
		{"mount": "/", "device": "/dev/sda2", "options": "rw,password=` + fakeSecret + `", "uuid": "abcd", "size_total": 52521566208, "size_available": 20483395584}
	],
	"ansible_uptime_seconds": 1036800,
	"ansible_python_version": "3.10.12",
	"ansible_pkg_mgr": "apt",
	"ansible_virtualization_type": "kvm",
	"ansible_date_time": {"tz": "WIB", "tz_offset": "+0700", "epoch": "1797132315"},
	"ansible_env": {"HOME": "/root", "DB_PASSWORD": "` + fakeSecret + `"},
	"ansible_user_id": "deploy",
	"ansible_default_ipv4": {"address": "10.0.0.5"},
	"ansible_all_ipv4_addresses": ["10.0.0.5", "10.0.0.6"],
	"ansible_hostname": "web-1"
}`

func i64(n int64) *int64 { return &n }

func TestSetupFactsKeepOnlyTheAllowList(t *testing.T) {
	h := parseHostResult([]byte(setupAnswer("web-1", linuxFacts)), "web-1")
	if h == nil || h.Facts == nil {
		t.Fatalf("no facts read: %+v", h)
	}
	want := SetupFacts{
		Distribution: "Ubuntu", DistributionVersion: "22.04", OSFamily: "Debian",
		Kernel: "5.15.0-91-generic", Architecture: "x86_64",
		VCPUs: i64(4), MemTotalMB: i64(7951), UptimeSeconds: i64(1036800),
		Root:          &Mount{SizeTotal: i64(52521566208), SizeAvailable: i64(20483395584)},
		PythonVersion: "3.10.12", PkgMgr: "apt", Virtualization: "kvm", TZ: "WIB", TZOffset: "+0700",
	}
	got, _ := json.Marshal(h.Facts)
	wantJSON, _ := json.Marshal(want)
	if string(got) != string(wantJSON) {
		t.Errorf("facts:\n got %s\nwant %s", got, wantJSON)
	}
	everything := fmt.Sprintf("%s %+v %s", got, *h, h.Text())
	for _, leak := range []string{fakeSecret, "DB_PASSWORD", "10.0.0.5", "deploy", "/dev/sda2", "relatime"} {
		if strings.Contains(everything, leak) {
			t.Errorf("%q reached what mangest read: %s", leak, everything)
		}
	}
}

// A Mac's setup gives the CPU count as text and no mounts.
func TestSetupFactsOfAMac(t *testing.T) {
	h := parseHostResult([]byte(setupAnswer("this-machine", `{
		"ansible_distribution": "MacOSX", "ansible_processor_vcpus": "10",
		"ansible_memtotal_mb": 24576, "ansible_virtualization_type": ""}`)), "this-machine")
	f := h.Facts
	if f == nil || f.Distribution != "MacOSX" || f.VCPUs == nil || *f.VCPUs != 10 || f.Root != nil || f.UptimeSeconds != nil {
		t.Fatalf("facts of a Mac: %+v", f)
	}
}

// A setup that sends a fact in another shape loses that fact, not the rest.
func TestSetupFactsOfTheWrongShape(t *testing.T) {
	h := parseHostResult([]byte(setupAnswer("web-1", `{
		"ansible_distribution": {"name": "Ubuntu"},
		"ansible_kernel": "6.1",
		"ansible_processor_vcpus": "four",
		"ansible_memtotal_mb": -5,
		"ansible_uptime_seconds": 12.5,
		"ansible_mounts": {"mount": "/"},
		"ansible_date_time": "WIB"}`)), "web-1")
	if h == nil || h.Facts == nil {
		t.Fatalf("the result was lost: %+v", h)
	}
	f := *h.Facts
	if f.Distribution != "" || f.Kernel != "6.1" || f.VCPUs != nil || f.MemTotalMB != nil || f.UptimeSeconds != nil || f.Root != nil || f.TZ != "" {
		t.Errorf("facts: %+v", f)
	}
	if h := parseHostResult([]byte(setupAnswer("web-1", `"not an object"`)), "web-1"); h == nil || h.Facts != nil {
		t.Errorf("facts that are not an object: %+v", h)
	}
}

// A result with no ansible_facts has none.
func TestNoSetupFacts(t *testing.T) {
	h := parseHostResult([]byte(`{"plays": [{"tasks": [{"hosts": {"web-1": {"unreachable": true, "msg": "no route"}}}]}]}`), "web-1")
	if h == nil || h.Facts != nil {
		t.Fatalf("%+v", h)
	}
}

// The setup arguments mangest sends are taken by the real setup module, on
// this machine, and bring back no environment.
func TestSetupArgsOnThisMachine(t *testing.T) {
	needAnsible(t)
	t.Setenv("MANGEST_FACTS_TEST_SECRET", fakeSecret)
	res, err := RunModule(context.Background(), ModuleCall{
		Host:   Host{Name: "this-machine", Connection: ConnectionLocal},
		Module: "ansible.builtin.setup",
		Args:   SetupArgs,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Host == nil || res.Host.Failed || res.Host.Facts == nil {
		t.Fatalf("setup on this machine: %+v\n%s", res.Host, res.Output)
	}
	f := res.Host.Facts
	if f.Distribution == "" || f.Kernel == "" || f.Architecture == "" || f.MemTotalMB == nil || f.PythonVersion == "" || f.TZOffset == "" {
		t.Errorf("facts of this machine: %+v", f)
	}
	if strings.Contains(res.Output, fakeSecret) {
		t.Errorf("the environment reached Ansible's output: %s", res.Output)
	}
}
