package runs

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mangest/internal/ansible/ansibletest"
	"mangest/internal/sandbox"
)

func TestIsolationEvidenceV1Compatibility(t *testing.T) {
	legacy := `{"v":1,"at":"2026-12-20T00:00:00Z","isolation":{"sandbox":"none","os_user":"mangest","network":"not_restricted","note":"legacy","detail":"old evidence"}}`
	var got struct {
		V         int       `json:"v"`
		Isolation Isolation `json:"isolation"`
	}
	if err := json.Unmarshal([]byte(legacy), &got); err != nil {
		t.Fatal(err)
	}
	if got.V != 1 || got.Isolation.Sandbox != "none" || got.Isolation.OSUser != "mangest" {
		t.Fatalf("legacy evidence no longer readable: %+v", got)
	}
}

func TestIsolationEvidenceV2AutoAndOff(t *testing.T) {
	for _, mode := range []sandbox.Mode{sandbox.ModeAuto, sandbox.ModeOff} {
		t.Run(string(mode), func(t *testing.T) {
			f := newFixture(t)
			log := recordingAnsible(t)
			svc := isolatedService(t, f, mode, false)
			started, err := svc.Start(context.Background(), f.request(t, "playbooks/ping.yml", "", local(1, "web-1")))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			if run, err := svc.Wait(ctx, started.ID); err != nil || run.Status != StatusSucceeded {
				t.Fatalf("run=%+v err=%v", run, err)
			}
			evidence, err := svc.Evidence(context.Background(), started.ID)
			if err != nil {
				t.Fatal(err)
			}
			var execution Execution
			if err := json.Unmarshal(evidence.Execution, &execution); err != nil {
				t.Fatal(err)
			}
			if execution.V != 2 || execution.Isolation.Mode != mode || execution.Isolation.Sandbox != "none" {
				t.Fatalf("execution=%+v, want V2 mode %s no sandbox", execution, mode)
			}
			if execution.Isolation.Detail == "" || strings.Contains(execution.Isolation.Detail, "secret") {
				t.Fatalf("unsafe isolation detail: %q", execution.Isolation.Detail)
			}
			if execution.Isolation.UID != nil || execution.Isolation.Unit != "" || execution.Isolation.InvocationID != "" || execution.Isolation.TemplateSHA256 != "" || execution.Isolation.Properties != nil {
				t.Fatalf("invented unavailable backend properties: %+v", execution.Isolation)
			}
			if len(calls(t, log)) < 2 {
				t.Fatal("Ansible was not exercised")
			}
		})
	}
}

func TestIsolationEvidenceRequiredRefused(t *testing.T) {
	f := newFixture(t)
	log := filepath.Join(t.TempDir(), "calls.log")
	for _, name := range []string{"ansible-playbook", "ansible-inventory", "ansible"} {
		ansibletest.StandIn(t, name, "#!/bin/sh\nprintf '%s\\n' \"$0\" >> "+ansibletest.Quote(log)+"\n")
	}
	svc := isolatedService(t, f, sandbox.ModeRequired, false)
	run, err := svc.Start(context.Background(), f.request(t, "playbooks/ping.yml", "", local(1, "web-1")))
	if err == nil || !strings.Contains(err.Error(), "probe says so") {
		t.Fatalf("err=%v, want probe refusal", err)
	}
	if run.Status != StatusFailed || run.Message != IsolationUnavailableMessage {
		t.Fatalf("run=%+v, want refused failed run", run)
	}
	if _, err := os.Stat(log); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Ansible was invoked: %v", err)
	}
	evidence, err := svc.Evidence(context.Background(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(evidence.Execution) != 0 || evidence.HandedAt != nil {
		t.Fatalf("refused run reached execution: %+v", evidence)
	}
}
