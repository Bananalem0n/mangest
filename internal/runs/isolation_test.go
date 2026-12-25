package runs

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mangest/internal/ansible/ansibletest"
	"mangest/internal/sandbox"
)

// recordingAnsible stands in for every Ansible program a run start may use,
// and returns the file each call is noted in.
func recordingAnsible(t *testing.T) string {
	t.Helper()
	log := filepath.Join(t.TempDir(), "calls.log")
	for _, name := range []string{"ansible-playbook", "ansible-inventory", "ansible"} {
		ansibletest.StandIn(t, name, `#!/bin/sh
printf '%s %s\n' "$0" "$*" >> `+ansibletest.Quote(log)+`
if [ "$1" = "--version" ]; then
  echo "ansible-playbook [core 2.99.1]"
  exit 0
fi
echo "PLAY RECAP *****"
echo "web-1                      : ok=1    changed=0    unreachable=0    failed=0    skipped=0    rescued=0    ignored=0   "
`)
	}
	return log
}

func calls(t *testing.T, log string) []string {
	t.Helper()
	b, err := os.ReadFile(log)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func isolatedService(t *testing.T, f fixture, mode sandbox.Mode, available bool) *Service {
	t.Helper()
	svc, err := New(f.db.DB(), Config{DataDir: f.data, KnownHostsFile: filepath.Join(f.data, "known_hosts"), Source: f.repos,
		RunnerIsolation: mode,
		Probe: func() sandbox.Capability {
			return sandbox.Capability{Available: available, Backend: "systemd", Reason: "probe says so"}
		}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.wg.Wait)
	return svc
}

func TestRequiredWithoutBackendRefusesEveryStartPath(t *testing.T) {
	f := newFixture(t)
	log := recordingAnsible(t)
	svc := isolatedService(t, f, sandbox.ModeRequired, false)
	handedOff := false
	paths := map[string]func(*Request){
		"custom run": func(*Request) {},
		"task run": func(r *Request) {
			r.TaskID, r.TaskName, r.TaskVersion = 7, "patch", 1
		},
		"schedule": func(r *Request) {
			r.TaskID, r.TaskName, r.TaskVersion = 7, "patch", 1
			r.Provenance = &Provenance{Trigger: TriggerSchedule, Schedule: &Ref{ID: 3, Name: "nightly"}}
		},
		"approval launch": func(r *Request) {
			r.TaskID, r.TaskName, r.TaskVersion = 7, "patch", 1
			r.ApprovalID = 5
			r.Provenance = &Provenance{Trigger: TriggerApproval, Approval: &ApprovalRecord{ID: 5, Kind: "run"}}
			r.Handoff = func(context.Context, int64, func(*sql.Tx) error) error {
				handedOff = true
				return nil
			}
		},
	}
	for name, shape := range paths {
		t.Run(name, func(t *testing.T) {
			req := f.request(t, "playbooks/ping.yml", "", local(1, "web-1"))
			shape(&req)
			run, err := svc.Start(context.Background(), req)
			if err == nil || !strings.Contains(err.Error(), "probe says so") {
				t.Errorf("Start error %v, want one carrying the probe's reason", err)
			}
			if run.ID == 0 || run.Status != StatusFailed || run.Reason == nil || *run.Reason != ReasonAnsibleError {
				t.Fatalf("run %+v (Start error %v), want failed with reason %s", run, err, ReasonAnsibleError)
			}
			if run.Message != IsolationUnavailableMessage {
				t.Errorf("message %q", run.Message)
			}
			if _, err := os.Lstat(filepath.Join(svc.Dir(run.ID), ".secrets")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the run's .secrets folder is there: %v", err)
			}
			ev, err := svc.Evidence(context.Background(), run.ID)
			if err != nil || ev.HandedAt != nil || ev.Execution != nil {
				t.Errorf("evidence handed=%v execution=%s err=%v, want nothing handed to Ansible", ev.HandedAt, ev.Execution, err)
			}
		})
	}
	if got := calls(t, log); len(got) != 0 {
		t.Errorf("Ansible was called %d times: %q", len(got), got)
	}
	if handedOff {
		t.Error("a refused approval launch was handed off")
	}
}

// A later Detect that says a backend is there must not make runs go
// unsandboxed while the backend is not built.
func TestAvailableBackendNeverRunsUnsandboxed(t *testing.T) {
	for _, mode := range []sandbox.Mode{sandbox.ModeAuto, sandbox.ModeRequired} {
		t.Run(string(mode), func(t *testing.T) {
			f := newFixture(t)
			log := recordingAnsible(t)
			svc := isolatedService(t, f, mode, true)
			_, err := svc.Start(context.Background(), f.request(t, "playbooks/ping.yml", "", local(1, "web-1")))
			if err == nil || !strings.Contains(err.Error(), "runner backend not configured") {
				t.Errorf("Start error %v, want runner backend not configured", err)
			}
			if got := calls(t, log); len(got) != 0 {
				t.Errorf("Ansible was called %d times: %q", len(got), got)
			}
		})
	}
}

// off, and auto with no backend, run as today.
func TestOffAndAutoWithoutBackendRunAsToday(t *testing.T) {
	for _, mode := range []sandbox.Mode{sandbox.ModeOff, sandbox.ModeAuto} {
		t.Run(string(mode), func(t *testing.T) {
			f := newFixture(t)
			log := recordingAnsible(t)
			svc := isolatedService(t, f, mode, false)
			started, err := svc.Start(context.Background(), f.request(t, "playbooks/ping.yml", "", local(1, "web-1")))
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			run, err := svc.Wait(ctx, started.ID)
			if err != nil || run.Status != StatusSucceeded {
				t.Fatalf("run %+v, %v, want succeeded", run, err)
			}
			if got := calls(t, log); len(got) < 2 {
				t.Errorf("Ansible calls %q, want --version and the playbook", got)
			}
		})
	}
}
