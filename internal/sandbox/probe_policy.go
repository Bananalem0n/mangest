package sandbox

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

const unitTemplate = "/etc/systemd/system/mangest-run@.service"

// Require what PID 1 loaded, not just what is on disk. Empty properties
// matter too: a drop-in or IP allow-list can undo the template's policy.
func policy(id int64) map[string]string {
	return map[string]string{
		"Id": fmt.Sprintf("mangest-run@%d.service", id), "FragmentPath": unitTemplate,
		"LoadState": "loaded", "DropInPaths": "", "NeedDaemonReload": "no",
		"ExecStart": "run-exec /work/spec.json", "ExecStopPost": "run-artifacts",
		"Type": "exec", "RemainAfterExit": "yes", "DynamicUser": "yes",
		"User": fmt.Sprintf("mg-run-%d", id), "SupplementaryGroups": "mangest-runs", "UMask": "0007",
		"StandardInput": "null", "StandardOutput": "null", "StandardError": "null", "WorkingDirectory": "/work/src",
		"PrivateTmp": "yes", "PrivateDevices": "yes", "ProtectSystem": "strict", "ProtectHome": "yes",
		"ProtectProc": "invisible", "ProtectKernelTunables": "yes", "ProtectKernelModules": "yes",
		"ProtectControlGroups": "yes", "NoNewPrivileges": "yes", "RestrictSUIDSGID": "yes",
		"IPAddressAllow": "", "IPAddressDeny": "127.0.0.0/8 ::1/128 169.254.0.0/16 fe80::/64 fd00:ec2::254/128",
		"MemoryMax": "805306368", "TasksMax": "256", "CPUWeight": "50", "RuntimeMaxUSec": "1d",
		"KillMode": "control-group", "KillSignal": "2", "TimeoutStopUSec": "5s",
	}
}

// systemctl appends volatile timestamps and exit status to each command.
// Require one command with exactly the generated path and arguments.
func matchesCommand(raw, bin, args string) bool {
	prefix := "{ path=" + bin + " ; argv[]=" + bin + " " + args + " ; ignore_errors=no ; "
	return strings.HasPrefix(raw, prefix) && strings.HasSuffix(raw, " }") && strings.Count(raw, "{") == 1 && strings.Count(raw, "}") == 1
}

func matchesPolicy(raw string, id int64, bin string) bool {
	want := policy(id)
	got := make(map[string]string)
	for _, line := range strings.Split(strings.TrimSuffix(raw, "\n"), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return false
		}
		if prior, seen := got[k]; seen {
			if k != "IPAddressDeny" || prior == "" || v == "" {
				return false
			}
			v = prior + " " + v
		}
		got[k] = v
	}
	for _, key := range []string{"ExecStart", "ExecStopPost"} {
		if !matchesCommand(got[key], bin, want[key]) {
			return false
		}
		got[key] = want[key]
	}
	// systemctl may print the prefixes in any order, one or several per line.
	normalize := func(s string) string {
		fields := strings.Fields(s)
		slices.Sort(fields)
		return strings.Join(fields, " ")
	}
	got["IPAddressDeny"] = normalize(got["IPAddressDeny"])
	want["IPAddressDeny"] = normalize(want["IPAddressDeny"])
	return maps.Equal(got, want)
}

func (m *Systemd) verifiedPolicy(ctx context.Context, id int64, bin string) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	want := policy(id)
	raw, err := m.Control(ctx, "show", "--all", "--property="+strings.Join(slices.Sorted(maps.Keys(want)), ","), want["Id"])
	return err == nil && matchesPolicy(raw, id, bin)
}
