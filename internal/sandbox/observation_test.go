package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

const runningUnit = `ActiveState=active
SubState=running
Result=success
ExecMainCode=0
ExecMainStatus=0
InvocationID=11111111111111111111111111111111
`
const appliedUnit = `Id=mangest-run@42.service
MainPID=123
FragmentPath=/etc/systemd/system/mangest-run@.service
DropInPaths=
NeedDaemonReload=no
DynamicUser=yes
User=mg-run-42
PrivateTmp=yes
PrivateDevices=yes
ProtectSystem=strict
ProtectHome=yes
ProtectProc=invisible
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
NoNewPrivileges=yes
RestrictSUIDSGID=yes
KillMode=control-group
IPAddressAllow=
IPAddressDeny=127.0.0.0/8 ::1/128 169.254.0.0/16 fe80::/64 fd00:ec2::254/128
MemoryMax=805306368
TasksMax=256
CPUWeight=50
Environment=SECRET_SENTINEL
`

func TestObservedInvocation(t *testing.T) {
	const template = "# /etc/systemd/system/mangest-run@.service\n[Service]\nEnvironment=SECRET_SENTINEL\n"
	for _, tc := range []struct{ name, old, new string }{
		{"applied", "", ""},
		{"multi-line", " ::1/128", "\nIPAddressDeny=::1/128"},
		{"missing", "DynamicUser=yes\n", ""},
		{"weak", "strict", "full"},
		{"identity", "mg-run-42", "mg-run-43"},
		{"other unit", "@42", "@43"},
		{"allow", "IPAddressAllow=", "IPAddressAllow=::1/128"},
		{"partial deny", "::1/128", ""},
		{"reload", "Reload=no", "Reload=yes"},
		{"duplicate", "PrivateTmp=yes", "PrivateTmp=yes\nPrivateTmp=yes"},
		{"secret", "CPUWeight=50", "CPUWeight=SECRET_SENTINEL"},
		{"wrong invocation", "1111", "2222"},
		{"changed later", "", ""},
		{"pid reuse", "", ""},
		{"no uid", "", ""},
		{"no template", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got *Observation
			started := false
			polls, snapshots := 0, 0
			m := &Systemd{readUID: func(pid int) int {
				if pid != 123 || tc.name == "no uid" {
					return 0
				}
				return 61987
			}, observe: func(o Observation) error { got = &o; return nil }}
			m.Control = func(ctx context.Context, args ...string) (string, error) {
				if args[0] == "start" {
					started = true
					return "", nil
				}
				if !started {
					t.Fatal("observed before start")
				}
				if args[0] == "cat" {
					if tc.name == "no template" {
						return "", nil
					}
					return template, nil
				}
				if strings.Contains(strings.Join(args, " "), "MainPID") {
					snapshots++
					raw := strings.ReplaceAll(runningUnit+appliedUnit, tc.old, tc.new)
					if snapshots > 1 && tc.name == "pid reuse" {
						raw = strings.Replace(raw, "PID=123", "PID=456", 1)
					}
					return raw, nil
				}
				polls++
				if polls == 1 {
					return runningUnit, nil
				}
				end := strings.Replace(strings.Replace(runningUnit, "running", "exited", 1), "Code=0", "Code=1", 1)
				if tc.name == "changed later" {
					end = strings.ReplaceAll(end, "1111", "2222")
				}
				return end, nil
			}
			_, err := m.monitor(t.Context(), 42)
			if tc.name != "applied" && tc.name != "multi-line" {
				if got != nil {
					t.Fatal("claimed inconsistent observation")
				}
				return
			}
			if err != nil || got == nil || got.UID != 61987 || got.Unit != "mangest-run@42.service" || got.InvocationID != strings.Repeat("1", 32) || got.TemplateSHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(template))) || got.Properties["MemoryMax"] != "805306368" || got.Properties["ProtectSystem"] != "strict" {
				t.Fatalf("observation %+v, %v", got, err)
			}
			b, _ := json.Marshal(got)
			if strings.Contains(string(b), "SECRET_SENTINEL") {
				t.Fatal("leaked manager data")
			}
		})
	}
}
