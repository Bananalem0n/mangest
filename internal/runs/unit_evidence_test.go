//go:build unix

package runs

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"mangest/internal/sandbox"
)

func TestUnitEvidenceUpdate(t *testing.T) {
	s, req := unitFixture(t)
	recordingAnsible(t)
	active := false
	s.systemd = &sandbox.Systemd{GroupID: os.Getgid(), Control: func(_ context.Context, args ...string) (string, error) {
		switch args[0] {
		case "start":
			active = true
		case "stop":
			active = false
		case "show":
			if active {
				return unitDone, nil
			}
			return unitOff, nil
		}
		return "", nil
	}}
	ctx := t.Context()
	run, err := s.Start(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Wait(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	get := func() Execution {
		ev, err := s.Evidence(ctx, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		var e Execution
		if err = json.Unmarshal(ev.Execution, &e); err != nil {
			t.Fatal(err)
		}
		return e
	}
	before := get()
	if before.Isolation.Sandbox != "none" || before.Isolation.UID != nil || before.Isolation.OSUser != "unknown" || before.Isolation.Note == IsolationNote || before.Isolation.Network != "unknown" {
		t.Errorf("unverified unit: %+v", before.Isolation)
	}
	o := sandbox.Observation{Unit: "mangest-run@1.service", InvocationID: strings.Repeat("1", 32), TemplateSHA256: strings.Repeat("2", 64), UID: 61987, Properties: map[string]string{"ProtectSystem": "strict"}}
	if err := s.recordUnitObservation(ctx, run.ID, o); err == nil {
		t.Fatal("claimed incomplete observation")
	}
	o.Properties = map[string]string{
		"Id": o.Unit, "ActiveState": "active", "SubState": "running", "InvocationID": o.InvocationID,
		"FragmentPath": "/etc/systemd/system/mangest-run@.service", "DropInPaths": "", "NeedDaemonReload": "no",
		"User": "mg-run-1", "DynamicUser": "yes", "PrivateDevices": "yes", "PrivateTmp": "yes",
		"ProtectHome": "yes", "ProtectSystem": "strict", "ProtectProc": "invisible", "ProtectKernelTunables": "yes",
		"ProtectKernelModules": "yes", "ProtectControlGroups": "yes", "NoNewPrivileges": "yes", "RestrictSUIDSGID": "yes",
		"KillMode": "control-group", "IPAddressAllow": "", "MainPID": "123", "MemoryMax": "805306368", "TasksMax": "256", "CPUWeight": "50",
		"IPAddressDeny": "127.0.0.0/8 ::1/128 169.254.0.0/16 fe80::/64 fd00:ec2::254/128",
	}
	if err := s.recordUnitObservation(ctx, run.ID, o); err != nil {
		t.Fatal(err)
	}
	after := get()
	i := after.Isolation
	if after.V != 2 || !after.At.Equal(before.At) || i.Sandbox != "systemd" || i.Mode != sandbox.ModeRequired || i.OSUser != "dynamic" || i.UID == nil || *i.UID != o.UID || i.Network != "loopback_and_metadata_denied" || i.InvocationID != o.InvocationID || i.Unit != o.Unit || i.TemplateSHA256 != o.TemplateSHA256 || i.Properties["ProtectSystem"] != "strict" || i.Note == "" || i.Detail != "" {
		t.Fatal(after)
	}
	if err := s.recordUnitObservation(ctx, run.ID, o); err == nil {
		t.Fatal("overwrote finished observation")
	}
	const legacy = `{"v":1,"isolation":{"sandbox":"none"}}`
	if _, err = s.db.Exec(`UPDATE run_evidence SET execution_json=? WHERE run_id=?`, legacy, run.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.recordUnitObservation(ctx, run.ID, o); err == nil {
		t.Fatal("overwrote legacy evidence")
	}
	ev, err := s.Evidence(ctx, run.ID)
	if err != nil || string(ev.Execution) != legacy {
		t.Fatal(err, string(ev.Execution))
	}
}
