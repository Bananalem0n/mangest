//go:build unix

package runs

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"mangest/internal/ansible/ansibletest"
)

// startSleeping starts a run of the sleep playbook and waits until its
// task sleeps. It returns the run, Ansible's process tree, which holds the
// sleeper, and what lists every process seen under Ansible.
func startSleeping(t *testing.T, f fixture, timeoutSeconds int) (Run, []ansibletest.Proc, func() []ansibletest.Proc) {
	t.Helper()
	run, tree, seen := startSleepingUnlessEnded(t, f, timeoutSeconds)
	if tree == nil {
		t.Fatalf("the run ended before its task slept; output:\n%s", f.output(t, run.ID))
	}
	return run, tree, seen
}

// startSleepingUnlessEnded is startSleeping, but returns no tree when the
// run ends before its task sleeps, as a run with a short time limit may
// on a busy machine: the limit counts from Ansible's start.
//
// Ansible's processes are found by process and parent ids alone, starting
// from the id Ansible was given, so no other program's arguments are read.
func startSleepingUnlessEnded(t *testing.T, f fixture, timeoutSeconds int) (Run, []ansibletest.Proc, func() []ansibletest.Proc) {
	t.Helper()
	marks := t.TempDir()
	req := f.request(t, "playbooks/sleep.yml", `{"marks": "`+marks+`"}`, local(1, "this-mac"))
	req.TimeoutSeconds = timeoutSeconds
	ansiblePID := 0
	f.svc.ansibleStarted = func(_ int64, pid int) { ansiblePID = pid }
	run, err := f.svc.Start(context.Background(), req)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if ansiblePID == 0 {
		t.Fatalf("Ansible did not start; output:\n%s", f.output(t, run.ID))
	}
	// Ansible is this process's child, so its id goes to no other process
	// before the run has ended.
	ansible, ok := ansibletest.Find(ansibletest.Processes(t), ansiblePID)
	if !ok {
		t.Fatalf("Ansible, process %d, is not running; output:\n%s", ansiblePID, f.output(t, run.ID))
	}
	seen := ansibletest.Follow(t, ansible)
	t.Cleanup(func() {
		// A failed test leaves nothing running.
		ansibletest.Kill(t, seen())
	})
	deadline := time.Now().Add(time.Minute)
	for {
		b, _ := os.ReadFile(filepath.Join(marks, "sleeper"))
		sleeper, err := strconv.Atoi(strings.TrimSpace(string(b)))
		// The sleeper is found as Ansible's, so seen covers it.
		if err == nil && slices.ContainsFunc(seen(), func(p ansibletest.Proc) bool { return p.PID == sleeper }) {
			return run, ansibletest.Tree(ansibletest.Processes(t), ansible), seen
		}
		if got, err := f.svc.Get(context.Background(), run.ID); err == nil && got.Status != StatusRunning {
			return run, nil, seen
		}
		if time.Now().After(deadline) {
			t.Fatalf("the sleeper did not start; output:\n%s", f.output(t, run.ID))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// wantGone checks that none of procs is left running.
func wantGone(t *testing.T, procs []ansibletest.Proc) {
	t.Helper()
	if left := ansibletest.Running(t, procs, 5*time.Second); len(left) != 0 {
		t.Errorf("still running: %v", left)
	}
}

func waitEndWithin(t *testing.T, svc *Service, id int64, within time.Duration) Run {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	run, err := svc.Wait(ctx, id)
	if err != nil {
		t.Fatalf("the run did not end within %v: %v", within, err)
	}
	return run
}

// Acceptance: cancelling a sleeping run ends it as cancelled within 15
// seconds, and no ansible-playbook or child process of it is left.
func TestCancelSleepingRun(t *testing.T) {
	t.Parallel()
	f := newFixtureFrom(t, withSleep)
	run, tree, seen := startSleeping(t, f, 0)
	if len(tree) < 3 {
		t.Errorf("Ansible's process tree %v is too small to show its children are stopped", tree)
	}
	start := time.Now()
	got, err := f.svc.Cancel(context.Background(), run.ID)
	if err != nil || got.ID != run.ID || got.Status != StatusRunning {
		t.Errorf("Cancel = %+v, %v; want the run, still running", got, err)
	}
	ended := waitEndWithin(t, f.svc, run.ID, 15*time.Second)
	t.Logf("ended %v after the cancel", time.Since(start))
	if ended.Status != StatusCancelled || ended.Reason == nil || *ended.Reason != ReasonCancelled ||
		ended.Message != cancelledMessage || ended.FinishedAt == nil {
		t.Errorf("run %+v, want it cancelled", ended)
	}
	wantResults(t, ended, Result{ServerID: 1, ServerName: "this-mac", Status: ResultStopped})
	wantGone(t, tree)
	// Nor is anything else ever seen under Ansible.
	wantGone(t, seen())
	if _, err := f.svc.Cancel(context.Background(), run.ID); !errors.Is(err, ErrNotRunning) {
		t.Errorf("a second Cancel: %v, want ErrNotRunning", err)
	}
	// The server is free again.
	next := f.run(t, f.request(t, "playbooks/ping.yml", "", local(1, "this-mac")))
	wantOutcome(t, next, StatusSucceeded, "", 0)
}

// Acceptance: a run with timeout_seconds of 2 on a sleeping playbook ends
// timed_out.
func TestTimeLimitStopsSleepingRun(t *testing.T) {
	t.Parallel()
	f := newFixtureFrom(t, withSleep)
	run, tree, seen := startSleepingUnlessEnded(t, f, 2)
	if tree == nil {
		// Still checked below: the run ends timed_out and leaves nothing.
		t.Log("the run reached its time limit before its task slept")
	}
	ended := waitEndWithin(t, f.svc, run.ID, 20*time.Second)
	if took := ended.FinishedAt.Sub(run.StartedAt); took < 2*time.Second {
		t.Errorf("the run ended %v after it started, before its time limit", took)
	}
	if ended.Status != StatusTimedOut || ended.Reason == nil || *ended.Reason != ReasonTimedOut ||
		!strings.Contains(ended.Message, "time limit of 2 seconds") || ended.TimeoutSeconds != 2 {
		t.Errorf("run %+v, want it timed out", ended)
	}
	wantGone(t, tree)
	wantGone(t, seen())
}

// Shutdown stops a sleeping run's Ansible and ends the run as failed
// with reason restarted.
func TestShutdownStopsSleepingRun(t *testing.T) {
	t.Parallel()
	f := newFixtureFrom(t, withSleep)
	run, tree, seen := startSleeping(t, f, 0)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := f.svc.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	ended, err := f.svc.Get(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ended.Status != StatusFailed || ended.Reason == nil || *ended.Reason != ReasonRestarted ||
		ended.Message != "mangest restarted" {
		t.Errorf("run %+v, want it failed with reason restarted", ended)
	}
	wantGone(t, tree)
	wantGone(t, seen())
}

// Recover leaves alone a run this Service is following.
func TestRecoverSkipsRunsItStarted(t *testing.T) {
	t.Parallel()
	f := newFixtureFrom(t, withSleep)
	run, tree, seen := startSleeping(t, f, 0)
	if ended, err := f.svc.Recover(context.Background()); err != nil || len(ended) != 0 {
		t.Errorf("Recover = %v, %v; want nothing", ended, err)
	}
	if got, err := f.svc.Get(context.Background(), run.ID); err != nil || got.Status != StatusRunning {
		t.Errorf("run %+v, %v; want it still running", got, err)
	}
	if left := ansibletest.Running(t, tree, 0); len(left) != len(tree) {
		t.Errorf("of Ansible's processes %v only %v are still running", tree, left)
	}
	if _, err := f.svc.Cancel(context.Background(), run.ID); err != nil {
		t.Fatal(err)
	}
	if ended := waitEndWithin(t, f.svc, run.ID, 15*time.Second); ended.Status != StatusCancelled {
		t.Errorf("run %+v, want it cancelled", ended)
	}
	wantGone(t, tree)
	wantGone(t, seen())
}

// S3, Start a run: a run cancelled while its Ansible is held, started but
// not yet let run, ends there. The held process is ended and reaped, no
// Ansible runs, and Start returns the run as it is then, cancelled, which
// the start call answers with 202.
func TestCancelWhileAnsibleIsHeld(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	heldPID := 0
	f.svc.ansibleStarted = func(id int64, pid int) {
		heldPID = pid
		run, err := f.svc.Cancel(ctx, id)
		if err != nil || run.Status != StatusRunning {
			t.Errorf("Cancel: %+v, %v; want the run, still running", run, err)
		}
	}
	run, err := f.svc.Start(ctx, f.request(t, "playbooks/ping.yml", "", local(1, "this-mac")))
	if err != nil || run.Status != StatusCancelled || run.FinishedAt == nil ||
		run.Reason == nil || *run.Reason != ReasonCancelled {
		t.Fatalf("Start: %+v, %v; want the run as it is once cancelled", run, err)
	}
	if heldPID == 0 {
		t.Fatal("Ansible did not start held")
	}
	// Reaped, so its process id names no process, not even a zombie.
	if err := syscall.Kill(heldPID, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("the held process %d is still there: %v", heldPID, err)
	}
	ended, err := f.svc.Wait(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ended.Status != StatusCancelled || ended.Message != cancelledMessage || ended.ExitCode != nil {
		t.Errorf("run %+v, want it cancelled with no exit code", ended)
	}
	wantResults(t, ended, Result{ServerID: 1, ServerName: "this-mac", Status: ResultStopped})
	if out := f.output(t, run.ID); out != "" {
		t.Errorf("Ansible ran: %q", out)
	}
	for _, name := range []string{"src", ansibleFile, ansibleFileNew} {
		if _, err := os.Lstat(filepath.Join(f.svc.Dir(run.ID), name)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s is still in the run's folder: %v", name, err)
		}
	}
	// The server is free again.
	f.svc.ansibleStarted = nil
	next, err := f.svc.Start(ctx, f.request(t, "playbooks/ping.yml", "", local(1, "this-mac")))
	if err != nil {
		t.Fatal(err)
	}
	if ended := waitEndWithin(t, f.svc, next.ID, time.Minute); ended.Status != StatusSucceeded {
		t.Errorf("the next run ended %s: %s", ended.Status, ended.Message)
	}
}
