//go:build linux

package runs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"mangest/internal/sandbox"
)

// Run only against the dedicated synthetic template. Never open the
// staging database: Recover processes every running row, and New sweeps old
// run directories. Only the per-unit bind mounts need the shared runs path.
const recoveryData = "/var/lib/mangest-ci/data"

func recoveryOptIn(t *testing.T) {
	t.Helper()
	if !isoStrict() {
		t.Skip("requires MANGEST_TEST_RUNNER=systemd on disposable staging")
	}
	if os.Getenv("MANGEST_TEST_DATA") != recoveryData {
		t.Fatalf("requires MANGEST_TEST_DATA=%s", recoveryData)
	}
	if real, err := filepath.EvalSymlinks(recoveryData); err != nil || real != recoveryData {
		t.Fatalf("invalid staging path %q: %v", real, err)
	}
}

func recoveryService(t *testing.T, db string) *Service {
	t.Helper()
	recoveryOptIn(t)
	data, sd := isoSystemd(t)
	s := isoService(t, db, sandbox.ModeRequired, sd)
	s.runsDir = filepath.Join(data, "runs")
	info, err := os.Lstat(s.runsDir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		t.Fatalf("need a private staging runs directory: %v", err)
	}
	s.source = unitSource(recoveryPlay)
	return s
}

func recoveryStartTask(t *testing.T, s *Service, id int64, delay int) {
	t.Helper()
	if _, err := os.Lstat(s.Dir(id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("run slot %d not free: %v", id, err)
	}
	req := recoveryRequest(t, s)
	req.Arguments = []byte(fmt.Sprintf(`{"delay":%d}`, delay))
	run, err := s.Start(t.Context(), req)
	if err != nil || run.ID != id {
		t.Fatalf("Start: id=%d, want %d: %v", run.ID, id, err)
	}
}

func recoveryLaunch(t *testing.T, s *Service, id int64) {
	t.Helper()
	recoveryStartTask(t, s, id, 90)
	isoStarted(t, s, id)
}

func recoverySuccess(t *testing.T, s *Service, id int64) {
	t.Helper()
	recoveryStartTask(t, s, id, 0)
	run := isoWait(t, s, id)
	if run.Status != StatusSucceeded || run.TaskID == nil || *run.TaskID != 1 {
		t.Fatalf("follow-up %d: %s: %s\n%s", id, run.Status, run.Message, isoOutput(s, id))
	}
	if b, err := os.ReadFile(filepath.Join(s.ArtifactsDir(id), "finished")); err != nil || string(b) != "finished" {
		t.Fatalf("follow-up artifact %q: %v", b, err)
	}
	recoveryClean(t, s, id)
	recoveryRemoveFixture(t, s, id)
}

// Only remove this test's completed, previously absent slot. Preserve failed
// fixtures for diagnosis and never sweep the staging directory.
func recoveryRemoveFixture(t *testing.T, s *Service, id int64) {
	t.Helper()
	if !t.Failed() && id >= 1<<50 && s.runsDir == filepath.Join(recoveryData, "runs") {
		if err := os.RemoveAll(s.Dir(id)); err != nil {
			t.Error(err)
		}
	}
}

const recoveryPlay = `- hosts: all
  gather_facts: false
  tasks:
    - name: Signal readiness from a separate session inside the unit
      ansible.builtin.command:
        argv:
          - /usr/bin/setsid
          - --wait
          - /bin/sh
          - -ec
          - 'echo started > "{{ mangest_artifacts_dir }}/started"; exec sleep {{ delay | int }}'
    - ansible.builtin.copy: {dest: "{{ mangest_artifacts_dir }}/finished", content: finished, mode: "0660"}
`

// A cgroup's populated flag includes descendants even after setsid.
func recoveryLive(t *testing.T, id int64) string {
	t.Helper()
	raw := isoShow(t, id, "ActiveState", "SubState", "ControlGroup", "MemoryMax", "TasksMax", "CPUWeight", "KillMode")
	fields := strings.Split(strings.TrimSpace(raw), "\n")
	for _, want := range []string{"ActiveState=active", "SubState=running", fmt.Sprintf("MemoryMax=%d", 768<<20), "TasksMax=256", "CPUWeight=50", "KillMode=control-group"} {
		if !slices.Contains(fields, want) {
			t.Errorf("run %d missing %s:\n%s", id, want, raw)
		}
	}
	var group string
	for _, line := range fields {
		if value, ok := strings.CutPrefix(line, "ControlGroup="); ok {
			group = value
		}
	}
	if !filepath.IsAbs(group) || filepath.Clean(group) != group || filepath.Base(group) != fmt.Sprintf("mangest-run@%d.service", id) {
		t.Fatalf("unexpected cgroup: %s", raw)
	}
	events := filepath.Join("/sys/fs/cgroup", group, "cgroup.events")
	recoveryPopulation(t, events, true)
	t.Logf("run %d: %s", id, strings.Join(fields, " "))
	return events
}

func recoveryPopulation(t *testing.T, events string, live bool) {
	t.Helper()
	b, err := os.ReadFile(events)
	want := "populated 1"
	if !live {
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		want = "populated 0"
	}
	if err != nil || !slices.Contains(strings.Split(string(b), "\n"), want) {
		t.Fatalf("%s: want %s, got %q, %v", events, want, b, err)
	}
}

func recoveryEnded(t *testing.T, s *Service, r Run, events, status, reason string) {
	t.Helper()
	if r.Status != status || r.Reason == nil || *r.Reason != reason || r.FinishedAt == nil || r.TaskID == nil || *r.TaskID != 1 {
		t.Fatalf("run %d: %s: %s; want %s/%s", r.ID, r.Status, r.Message, status, reason)
	}
	recoveryPopulation(t, events, false)
	state := strings.Split(isoShow(t, r.ID, "ActiveState", "SubState"), "\n")
	if !slices.Contains(state, "ActiveState=inactive") || !slices.Contains(state, "SubState=dead") {
		t.Errorf("unit %d not stopped: %v", r.ID, state)
	}
	recoveryClean(t, s, r.ID)
	recoveryRemoveFixture(t, s, r.ID)
}

func TestIsolationRecoveryTimeout(t *testing.T) {
	s := recoveryService(t, t.TempDir())
	id := recoverySeed(t, s, 15)
	start := time.Now()
	recoveryLaunch(t, s, id)
	group := recoveryLive(t, id)
	run := isoWait(t, s, id)
	elapsed := time.Since(start)
	t.Logf("run %d timeout after %v", id, elapsed)
	if run.TimeoutSeconds != 15 || elapsed < 15*time.Second || elapsed > 30*time.Second {
		t.Errorf("timeout %ds, elapsed %v", run.TimeoutSeconds, elapsed)
	}
	recoveryEnded(t, s, run, group, StatusTimedOut, ReasonTimedOut)
	recoverySuccess(t, s, id+1)
}

func TestIsolationRecoveryCancel(t *testing.T) {
	s := recoveryService(t, t.TempDir())
	id := recoverySeed(t, s, 120)
	recoveryLaunch(t, s, id)
	group := recoveryLive(t, id)
	start := time.Now()
	if _, err := s.Cancel(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	run := isoWait(t, s, id)
	recoveryPopulation(t, group, false)
	elapsed := time.Since(start)
	t.Logf("run %d cancel to terminal status and empty cgroup: %v", id, elapsed)
	if elapsed > 5*time.Second {
		t.Errorf("cancel exceeded 5s: %v", elapsed)
	}
	recoveryEnded(t, s, run, group, StatusCancelled, ReasonCancelled)
}

func TestIsolationRecoveryRestart(t *testing.T) {
	recoveryOptIn(t)
	const child = "MANGEST_DISPOSABLE_CONTROLLER"
	const crash = 42
	if os.Getenv(child) == "1" {
		dir, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if dir != os.Getenv("TMPDIR") || !strings.HasPrefix(filepath.Base(dir), "sec03e-") {
			t.Fatal("controller must run in the parent test's private temporary directory")
		}
		db := filepath.Join(dir, "controller")
		if err := os.Mkdir(db, 0700); err != nil {
			t.Fatal(err)
		}
		s := recoveryService(t, db)
		id := recoverySeed(t, s, 120)
		recoveryLaunch(t, s, id)
		invocation := isoShow(t, id, "InvocationID")
		if len(strings.TrimSpace(strings.TrimPrefix(invocation, "InvocationID="))) != 32 {
			t.Fatal("missing disposable runner invocation")
		}
		if err := os.WriteFile(filepath.Join(dir, "invocation"), []byte(invocation), 0600); err != nil {
			t.Fatal(err)
		}
		// Only this disposable test process exits, intentionally skipping Shutdown.
		os.Exit(crash)
	}
	dir, err := os.MkdirTemp(t.TempDir(), "sec03e-")
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestIsolationRecoveryRestart$")
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/bin:/bin", "MANGEST_TEST_RUNNER=systemd", "MANGEST_TEST_DATA=" + recoveryData, child + "=1", "TMPDIR=" + dir}
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != crash {
		t.Fatalf("controller exit: %v: %s", err, output)
	}
	s := recoveryService(t, filepath.Join(dir, "controller"))
	var id int64
	if err := s.db.QueryRow(`SELECT id FROM runs WHERE status='running'`).Scan(&id); err != nil {
		t.Fatalf("no interrupted run: %v", err)
	}
	invocation, err := os.ReadFile(filepath.Join(dir, "invocation"))
	if err != nil || string(invocation) != isoShow(t, id, "InvocationID") {
		t.Fatalf("cannot confirm disposable runner identity for %d: %v", id, err)
	}
	defer func() {
		if _, err := os.Lstat(filepath.Join(s.Dir(id), "spec.json")); err == nil && string(invocation) == isoShow(t, id, "InvocationID") {
			if err := s.systemd.Stop(id); err != nil {
				t.Errorf("cleanup run %d: %v", id, err)
			}
		}
	}()
	group := recoveryLive(t, id)
	ended, err := s.Recover(t.Context())
	if err != nil || !slices.Equal(ended, []int64{id}) {
		t.Fatalf("Recover = %v, %v; want [%d]", ended, err, id)
	}
	run, err := s.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	recoveryEnded(t, s, run, group, StatusFailed, ReasonRestarted)
	if again, err := s.Recover(t.Context()); err != nil || len(again) != 0 {
		t.Fatalf("second Recover = %v, %v", again, err)
	}
	recoverySuccess(t, s, id+1)
}
