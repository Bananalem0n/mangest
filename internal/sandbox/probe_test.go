//go:build unix

package sandbox

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const probeFixture = `Id=mangest-run@42.service
LoadState=loaded
FragmentPath=/etc/systemd/system/mangest-run@.service
DropInPaths=
NeedDaemonReload=no
Type=exec
ExecStart={ path=/opt/mangest ; argv[]=/opt/mangest run-exec /work/spec.json ; ignore_errors=no ; pid=0 }
ExecStopPost={ path=/opt/mangest ; argv[]=/opt/mangest run-artifacts ; ignore_errors=no ; pid=0 }
RemainAfterExit=yes
DynamicUser=yes
User=mg-run-42
SupplementaryGroups=mangest-runs
UMask=0007
StandardInput=null
StandardOutput=null
StandardError=null
WorkingDirectory=/work/src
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
IPAddressAllow=
IPAddressDeny=127.0.0.0/8 ::1/128 169.254.0.0/16 fe80::/64 fd00:ec2::254/128
MemoryMax=805306368
TasksMax=256
CPUWeight=50
RuntimeMaxUSec=1d
KillMode=control-group
KillSignal=2
TimeoutStopUSec=5s
`

func TestProbeRejectsOtherExecutable(t *testing.T) {
	const bin = "/opt/mangest-ci/bin/mangest"
	const raw = "{ path=/opt/mangest-ci/bin/mangest ; argv[]=/opt/mangest-ci/bin/mangest run-exec /work/spec.json ; ignore_errors=no ; start_time=[n/a] ; stop_time=[n/a] ; pid=0 ; code=(null) ; status=0/0 }"
	if !matchesCommand(raw, bin, "run-exec /work/spec.json") {
		t.Fatal("valid loaded command rejected")
	}
	for _, bad := range []string{"", raw + " ; " + raw, strings.Replace(raw, "/opt/", "/tmp/", 1), strings.Replace(raw, "/work/spec.json", "/work/spec.json --other", 1), strings.Replace(raw, "ignore_errors=no", "ignore_errors=yes", 1)} {
		if matchesCommand(bad, bin, "run-exec /work/spec.json") {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestProbeRequiresCompletePolicy(t *testing.T) {
	if !matchesPolicy(probeFixture, 42, "/opt/mangest") {
		t.Fatal("complete policy rejected")
	}
	for _, line := range strings.Split(strings.TrimSpace(probeFixture), "\n") {
		if matchesPolicy(strings.Replace(probeFixture, line+"\n", "", 1), 42, "/opt/mangest") || matchesPolicy(strings.Replace(probeFixture, line, line+"bad", 1), 42, "/opt/mangest") {
			t.Errorf("accepted missing or altered %s", line)
		}
	}
	for _, raw := range []string{probeFixture + "DynamicUser=yes\n", strings.Replace(probeFixture, "::1/128 ", "", 1), probeFixture + "malformed\n"} {
		if matchesPolicy(raw, 42, "/opt/mangest") {
			t.Error("accepted ambiguous policy")
		}
	}
	if matchesPolicy(probeFixture, 43, "/opt/mangest") {
		t.Error("accepted another unit")
	}
}

func TestProbeDoesNotAcceptExitZeroWithoutProof(t *testing.T) {
	data := t.TempDir()
	started, stopped := false, false
	m := &Systemd{GroupID: os.Getegid(), Control: func(ctx context.Context, args ...string) (string, error) {
		if args[len(args)-1] != "mangest-run@42.service" {
			t.Fatalf("wrong instance %v", args)
		}
		switch args[0] {
		case "start":
			dir := filepath.Join(data, "runs", "42")
			marker, err := os.ReadFile(filepath.Join(dir, ".secrets", "marker"))
			if err != nil || len(marker) < 20 {
				t.Fatal("missing synthetic marker")
			}
			play, err := os.ReadFile(filepath.Join(dir, "src", "probe.yml"))
			if err != nil || strings.Contains(string(play), string(marker)) || !strings.Contains(string(play), "connection: local") || !strings.Contains(string(play), "/run/credentials/mangest-run@42.service") {
				t.Fatal("invalid probe play")
			}
			started = true
		case "stop":
			stopped = true
		case "show":
			if strings.Contains(strings.Join(args, " "), "FragmentPath") {
				return probeFixture, nil
			}
			active, sub := "inactive", "dead"
			if started && !stopped {
				active, sub = "active", "exited"
			}
			return fmt.Sprintf("ActiveState=%s\nSubState=%s\nResult=success\nInvocationID=11111111111111111111111111111111\nExecMainCode=1\nExecMainStatus=0\n", active, sub), nil
		}
		return "", nil
	}}
	if err := probeUnit(context.Background(), m, data, 42); err == nil || !started || !stopped {
		t.Fatalf("start %t stop %t err %v", started, stopped, err)
	}
	dir := filepath.Join(data, "runs", "42")
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatalf("probe leaked: %v", err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	started = false
	if err := probeUnit(context.Background(), m, data, 42); err == nil || started {
		t.Fatal("reused existing slot")
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatal("removed existing slot")
	}
}

func TestProbeRejectsPolicyDrift(t *testing.T) {
	for _, fail := range []string{"file", "before", "after", "none"} {
		started := false
		base := &Systemd{Control: func(ctx context.Context, args ...string) (string, error) {
			switch args[0] {
			case "show":
				if fail == "before" || fail == "after" && started {
					return strings.Replace(probeFixture, "DynamicUser=yes", "DynamicUser=no", 1), nil
				}
				return probeFixture, nil
			case "start":
				started = true
			default:
				t.Fatalf("unexpected %v", args)
			}
			return "", nil
		}}
		m := guardedManager(base, "/opt/mangest", func() bool { return fail != "file" })
		_, err := m.command(t.Context(), 42, "start")
		if (err == nil) != (fail == "none") || started != (fail == "after" || fail == "none") {
			t.Errorf("%s started %v err %v", fail, started, err)
		}
	}
}
