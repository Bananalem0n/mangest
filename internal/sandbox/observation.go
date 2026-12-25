package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Observation contains only validated, non-secret facts from a live instance.
type Observation struct {
	Unit, InvocationID, TemplateSHA256 string
	UID                                int
	Properties                         map[string]string
}

// OnObservation is installed before Wait. Each unit owns its callback even
// when multiple runs share the same system manager.
func (u *Unit) OnObservation(f func(Observation) error) {
	m := *u.manager
	m.observe = f
	u.manager = &m
}

func observationFields(id int64, inv string) map[string]string {
	unit := fmt.Sprintf("mangest-run@%d.service", id)
	return map[string]string{
		"Id": unit, "ActiveState": "active", "SubState": "running", "InvocationID": inv,
		"FragmentPath": "/etc/systemd/system/mangest-run@.service", "DropInPaths": "", "NeedDaemonReload": "no",
		"User": fmt.Sprintf("mg-run-%d", id), "DynamicUser": "yes", "PrivateDevices": "yes", "PrivateTmp": "yes",
		"ProtectHome": "yes", "ProtectSystem": "strict", "ProtectProc": "invisible", "ProtectKernelTunables": "yes",
		"ProtectKernelModules": "yes", "ProtectControlGroups": "yes", "NoNewPrivileges": "yes", "RestrictSUIDSGID": "yes",
		"MainPID": "", "IPAddressDeny": "", "MemoryMax": "", "TasksMax": "", "CPUWeight": "",
		"KillMode": "control-group", "IPAddressAllow": "",
	}
}

// ValidFor checks the allowlist again at the evidence write boundary.
func (o Observation) ValidFor(id int64) bool {
	digest, err := hex.DecodeString(o.TemplateSHA256)
	if err != nil || len(digest) != sha256.Size || !dynamicID(o.UID) || o.UID == os.Geteuid() ||
		!invocation.MatchString(o.InvocationID) || o.InvocationID == strings.Repeat("0", 32) {
		return false
	}
	expected := observationFields(id, o.InvocationID)
	if o.Unit != expected["Id"] || len(o.Properties) != len(expected) {
		return false
	}
	for key, want := range expected {
		switch key {
		case "MainPID", "IPAddressDeny", "MemoryMax", "TasksMax", "CPUWeight":
			continue
		}
		if v, ok := o.Properties[key]; !ok || v != want {
			return false
		}
	}
	pid, err := strconv.Atoi(o.Properties["MainPID"])
	return err == nil && pid > 1 && strconv.Itoa(pid) == o.Properties["MainPID"] && validLimits(o.Properties) && deniesLocal(o.Properties["IPAddressDeny"])
}

func (m *Systemd) snapshot(ctx context.Context, unit string, keys []string) map[string]string {
	raw, err := m.Control(ctx, "show", "--all", "--property="+strings.Join(keys, ","), unit)
	if err != nil {
		return nil
	}
	fields := map[string]string{}
	for _, line := range strings.Split(strings.TrimSuffix(raw, "\n"), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return nil
		}
		if !slices.Contains(keys, k) {
			continue
		}
		if prior, seen := fields[k]; seen {
			if k != "IPAddressDeny" || prior == "" || v == "" {
				return nil
			}
			v = prior + " " + v
		}
		fields[k] = v
	}
	return fields
}

func (m *Systemd) sample(ctx context.Context, id int64, inv string) *Observation {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	expected := observationFields(id, inv)
	keys := slices.Sorted(maps.Keys(expected))
	unit := expected["Id"]
	before := m.snapshot(ctx, unit, keys)
	pid, err := strconv.Atoi(before["MainPID"])
	if err != nil || pid <= 1 || before["Id"] != unit || before["InvocationID"] != inv {
		return nil
	}
	readUID := m.readUID
	if readUID == nil {
		readUID = effectiveUID
	}
	uid := readUID(pid)
	template, err := m.Control(ctx, "cat", "mangest-run@.service")
	if err != nil || !strings.HasPrefix(template, "# "+expected["FragmentPath"]+"\n") || !strings.Contains(template, "\n[Service]\n") {
		return nil
	}
	// Bracket the procfs and template reads with the same live PID, invocation
	// and applied policy. Never persist unfiltered systemctl output.
	after := m.snapshot(ctx, unit, keys)
	o := Observation{Unit: unit, InvocationID: inv, UID: uid, TemplateSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(template))), Properties: before}
	if ctx.Err() != nil || !maps.Equal(before, after) || !o.ValidFor(id) {
		return nil
	}
	return &o
}

func validLimits(p map[string]string) bool {
	for k, max := range map[string]uint64{"MemoryMax": 805306368, "TasksMax": 256, "CPUWeight": 50} {
		v, err := strconv.ParseUint(p[k], 10, 64)
		if err != nil || v == 0 || v > max {
			return false
		}
	}
	return true
}

func deniesLocal(value string) bool {
	required := map[string]bool{"127.0.0.0/8": true, "::1/128": true, "169.254.0.0/16": true, "fe80::/64": true, "fd00:ec2::254/128": true}
	for _, cidr := range strings.Fields(value) {
		if !required[cidr] {
			return false
		}
		delete(required, cidr)
	}
	return len(required) == 0
}

func effectiveUID(pid int) int {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return -1
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if fields := strings.Fields(line); len(fields) == 5 && fields[0] == "Uid:" {
			uid, err := strconv.Atoi(fields[2])
			if err == nil {
				return uid
			}
		}
	}
	return -1
}
