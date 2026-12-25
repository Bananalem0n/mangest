//go:build unix

package runs

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"mangest/internal/ansible"
	"mangest/internal/ansible/ansibletest"
)

// insertLeftRun records a run as running on server, as a mangest that
// stopped abruptly leaves it, and returns its id.
func insertLeftRun(t *testing.T, f fixture, server int64) int64 {
	t.Helper()
	ctx := context.Background()
	res, err := f.db.DB().ExecContext(ctx, `INSERT INTO runs (repository_id, playbook, arguments_json, dry_run,
		tags_json, skip_tags_json, timeout_seconds, status, reason, message, notes_json, commit_hash,
		used_last_commit, ansible_version, started_by, started_at, finished_at, exit_code)
		VALUES (?, 'playbooks/ping.yml', '{}', 0, '[]', '[]', 1800, 'running', NULL, '', '[]', ?, 0, '2.21.0', 'admin',
		'2026-12-06T00:00:00Z', NULL, NULL)`, f.repo.ID, f.scan.Commit)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	if _, err := f.db.DB().ExecContext(ctx, `INSERT INTO run_servers (run_id, position, server_id, server_name)
		VALUES (?, 0, ?, 'left')`, id, server); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(f.svc.Dir(id), 0o700); err != nil {
		t.Fatal(err)
	}
	return id
}

// writeAnsibleFile writes the run's ansibleFile as mangest writes it.
func writeAnsibleFile(t *testing.T, f fixture, id int64, ident ansible.Identity) {
	t.Helper()
	b, err := json.Marshal(ident)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.svc.Dir(id), ansibleFile), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// startLeft starts a shell that starts sleep, in a session of its own as
// Ansible is, and waits until both run. It returns the shell's identity and
// both processes. The test kills and reaps them at the end.
func startLeft(t *testing.T) (ansible.Identity, []ansibletest.Proc) {
	t.Helper()
	// A fixed command: nothing from the test goes through the shell.
	cmd := exec.Command("/bin/sh", "-c", "sleep 600 & wait")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reaped := make(chan struct{})
	go func() {
		cmd.Wait()
		close(reaped)
	}()
	pid := cmd.Process.Pid
	t.Cleanup(func() {
		syscall.Kill(-pid, syscall.SIGKILL)
		<-reaped
	})
	ident, err := ansible.ReadIdentity(pid)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		table := ansibletest.Processes(t)
		if sh, ok := ansibletest.Find(table, pid); ok {
			if tree := ansibletest.Tree(table, sh); len(tree) == 2 {
				return ident, tree
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the shell did not start sleep")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func wantNoAnsibleFile(t *testing.T, f fixture, id int64) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(f.svc.Dir(id), ansibleFile)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s of run %d is still there: %v", ansibleFile, id, err)
	}
}

func wantRestarted(t *testing.T, f fixture, id int64) {
	t.Helper()
	run, err := f.svc.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != StatusFailed || run.Reason == nil || *run.Reason != ReasonRestarted || run.FinishedAt == nil {
		t.Errorf("run %+v, want it failed with reason restarted", run)
	}
}

func wantStillRunning(t *testing.T, f fixture, id int64) {
	t.Helper()
	run, err := f.svc.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != StatusRunning {
		t.Errorf("run %+v, want it still running", run)
	}
}

func wantBusy(t *testing.T, f fixture, server int64) {
	t.Helper()
	_, err := f.svc.Start(context.Background(), f.request(t, "playbooks/ping.yml", "", local(server, "this-mac")))
	if be := (*BusyError)(nil); !errors.As(err, &be) {
		t.Errorf("Start on server %d: %v, want it busy", server, err)
	}
}

// While a run's Ansible runs, its folder names Ansible's process; the
// file is gone once the run has ended.
func TestAnsibleFileWhileTheRunRuns(t *testing.T) {
	t.Parallel()
	f := newFixtureFrom(t, withSleep)
	run, tree, _ := startSleeping(t, f, 0)
	ident, err := f.svc.readAnsible(run.ID)
	if err != nil {
		t.Fatalf("read %s: %v", ansibleFile, err)
	}
	if ident.Pid != tree[0].PID || ident.Pgid != ident.Pid || ident.Started == "" || ident.Boot == "" {
		t.Errorf("%s holds %+v, want Ansible, process %d, leading its group", ansibleFile, ident, tree[0].PID)
	}
	// The file names the program Ansible's process runs,
	// as the system names it (ps shows its path on macOS), not the shell
	// that held it.
	raw, err := os.ReadFile(filepath.Join(f.svc.Dir(run.ID), ansibleFile))
	if err != nil {
		t.Fatal(err)
	}
	var onDisk struct {
		Program *string `json:"program"`
	}
	if err := json.Unmarshal(raw, &onDisk); err != nil || onDisk.Program == nil || *onDisk.Program != ident.Program {
		t.Errorf("%s on disk is %s; want its \"program\" field to be %q", ansibleFile, raw, ident.Program)
	}
	out, err := exec.Command("ps", "-o", "comm=", "-p", strconv.Itoa(ident.Pid)).Output()
	if err != nil {
		t.Fatalf("ps: %v", err)
	}
	// The system keeps 15 or 16 characters of the name.
	name := filepath.Base(strings.TrimSpace(string(out)))
	if ident.Program == "" || !strings.HasPrefix(name, ident.Program) || len(ident.Program) < min(len(name), 15) {
		t.Errorf("%s names the program %q; Ansible's process runs %q", ansibleFile, ident.Program, name)
	}
	if _, err := f.svc.Cancel(context.Background(), run.ID); err != nil {
		t.Fatal(err)
	}
	if ended := waitEndWithin(t, f.svc, run.ID, 15*time.Second); ended.Status != StatusCancelled {
		t.Errorf("run %+v, want it cancelled", ended)
	}
	wantNoAnsibleFile(t, f, run.ID)
}

// Acceptance, in part: Recover stops what a run's Ansible left running
// before it ends the run, and the run's server is free again.
func TestRecoverStopsWhatTheRunLeft(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	id := insertLeftRun(t, f, 2)
	ident, procs := startLeft(t)
	writeAnsibleFile(t, f, id, ident)
	wantBusy(t, f, 2)

	ended, err := f.svc.Recover(context.Background())
	if err != nil || !slices.Equal(ended, []int64{id}) {
		t.Fatalf("Recover = %v, %v; want [%d]", ended, err, id)
	}
	wantGone(t, procs)
	wantRestarted(t, f, id)
	wantNoAnsibleFile(t, f, id)
	if stuck := f.svc.StuckRuns(); len(stuck) != 0 {
		t.Errorf("StuckRuns = %v, want none", stuck)
	}
	wantOutcome(t, f.run(t, f.request(t, "playbooks/ping.yml", "", local(2, "this-mac"))), StatusSucceeded, "", 0)
}

// exitedIdentity returns the identity of a process that has exited, read
// while it ran.
func exitedIdentity(t *testing.T) ansible.Identity {
	t.Helper()
	cmd := exec.Command("sleep", "600")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ident, err := ansible.ReadIdentity(cmd.Process.Pid)
	cmd.Process.Kill()
	cmd.Wait()
	if err != nil {
		t.Fatal(err)
	}
	// Linux counts start times in hundredths of a second.
	time.Sleep(30 * time.Millisecond)
	return ident
}

// Acceptance: a file that names a pid now given to another process stops
// nothing, and the run ends.
func TestRecoverStopsNothingUnderAPidGivenAgain(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	id := insertLeftRun(t, f, 2)
	// The record of a process that has exited, with the pid it would have
	// had if the system had given it to the shell.
	ident := exitedIdentity(t)
	now, procs := startLeft(t)
	ident.Pid, ident.Pgid = now.Pid, now.Pgid
	writeAnsibleFile(t, f, id, ident)

	if ended, err := f.svc.Recover(context.Background()); err != nil || !slices.Equal(ended, []int64{id}) {
		t.Fatalf("Recover = %v, %v; want [%d]", ended, err, id)
	}
	wantRestarted(t, f, id)
	if left := ansibletest.Running(t, procs, 0); len(left) != len(procs) {
		t.Errorf("of the processes %v now under the pid, only %v are still running", procs, left)
	}
}

// stopHook stands in for ansible.StopLeft. It fails while fail is set,
// and then returns the record it got with survivor among what it found.
type stopHook struct {
	calls    atomic.Int32
	fail     atomic.Bool
	got      atomic.Pointer[ansible.Identity]
	survivor ansible.Process
}

func (h *stopHook) stop(id ansible.Identity) (ansible.Identity, bool, error) {
	h.calls.Add(1)
	got := id
	h.got.Store(&got)
	if h.fail.Load() {
		if h.survivor.Pid != 0 && !slices.Contains(id.Found, h.survivor) {
			id.Found = append(slices.Clip(id.Found), h.survivor)
		}
		return id, true, errors.New("the processes are still running")
	}
	id.Found = nil
	return id, true, nil
}

// newStuckFixture is newFixture with StopLeft replaced by h and stuck runs
// tried again every every. The Service is shut down at the end, so the
// retries stop before the test's checks on what is left.
func newStuckFixture(t *testing.T, h *stopHook, every time.Duration) fixture {
	t.Helper()
	f := newFixture(t)
	f.svc.stopLeft = h.stop
	f.svc.retryEvery = every
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := f.svc.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	return f
}

// Acceptance: with the stop made to fail, the run stays running, its
// server busy, and StuckRuns lists it. Cancel tries again at once, and
// ends the run once the stop works.
func TestStuckRunStaysRunningUntilCancelStopsIt(t *testing.T) {
	t.Parallel()
	h := &stopHook{}
	h.fail.Store(true)
	f := newStuckFixture(t, h, time.Hour)
	id := insertLeftRun(t, f, 2)
	ident := ansible.Identity{Pid: 4242, Pgid: 4242, Started: "1.000000", ID: 9, Boot: "b", Versions: []uint32{10}}
	writeAnsibleFile(t, f, id, ident)
	secrets := writeLeftSecrets(t, &f, id)

	ended, err := f.svc.Recover(context.Background())
	if err != nil || len(ended) != 0 {
		t.Fatalf("Recover = %v, %v; want nothing ended", ended, err)
	}
	if got := h.got.Load(); got == nil || !reflect.DeepEqual(*got, ident) {
		t.Errorf("StopLeft got %+v, want %+v", got, ident)
	}
	wantStillRunning(t, f, id)
	if stuck := f.svc.StuckRuns(); !slices.Equal(stuck, []int64{id}) {
		t.Errorf("StuckRuns = %v, want [%d]", stuck, id)
	}
	wantBusy(t, f, 2)

	before := h.calls.Load()
	run, err := f.svc.Cancel(context.Background(), id)
	if err != nil || run.Status != StatusRunning {
		t.Errorf("Cancel = %+v, %v; want the run, still running", run, err)
	}
	if h.calls.Load() != before+1 {
		t.Errorf("Cancel tried %d times, want once", h.calls.Load()-before)
	}
	wantStillRunning(t, f, id)
	wantBusy(t, f, 2)

	h.fail.Store(false)
	run, err = f.svc.Cancel(context.Background(), id)
	if err != nil || run.Status != StatusFailed || run.Reason == nil || *run.Reason != ReasonRestarted {
		t.Errorf("Cancel = %+v, %v; want the run failed with reason restarted", run, err)
	}
	wantNoAnsibleFile(t, f, id)
	// A stuck run ended later loses its secrets too.
	wantNoSecrets(t, secrets)
	if stuck := f.svc.StuckRuns(); len(stuck) != 0 {
		t.Errorf("StuckRuns = %v, want none", stuck)
	}
	if _, err := f.svc.Cancel(context.Background(), id); !errors.Is(err, ErrNotRunning) {
		t.Errorf("Cancel of the ended run: %v, want ErrNotRunning", err)
	}
	wantOutcome(t, f.run(t, f.request(t, "playbooks/ping.yml", "", local(2, "this-mac"))), StatusSucceeded, "", 0)
}

// A stuck run is tried again on its own, and ends once the stop works.
// Then nothing is tried any more.
func TestStuckRunIsTriedAgain(t *testing.T) {
	t.Parallel()
	h := &stopHook{}
	h.fail.Store(true)
	f := newStuckFixture(t, h, 20*time.Millisecond)
	id := insertLeftRun(t, f, 2)
	writeAnsibleFile(t, f, id, ansible.Identity{Pid: 4242, Pgid: 4242, Started: "1.000000", Boot: "b"})

	if ended, err := f.svc.Recover(context.Background()); err != nil || len(ended) != 0 {
		t.Fatalf("Recover = %v, %v; want nothing ended", ended, err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for h.calls.Load() < 3 {
		if time.Now().After(deadline) {
			t.Fatalf("tried %d times in 10 seconds", h.calls.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
	wantStillRunning(t, f, id)
	h.fail.Store(false)
	for len(f.svc.StuckRuns()) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the run is still stuck")
		}
		time.Sleep(10 * time.Millisecond)
	}
	wantRestarted(t, f, id)
	for {
		f.svc.mu.Lock()
		retrying := f.svc.retryDone != nil
		f.svc.mu.Unlock()
		if !retrying {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("still trying again with no run stuck")
		}
		time.Sleep(10 * time.Millisecond)
	}
	calls := h.calls.Load()
	time.Sleep(100 * time.Millisecond)
	if h.calls.Load() != calls {
		t.Errorf("tried %d more times after the run ended", h.calls.Load()-calls)
	}
}

// A file that is there but cannot be read leaves the run stuck: its
// Ansible may still run, and cannot be found without the file. The file's
// going since does not end the run either: it waits for
// a file that can be read. A run with no file at all, started by an older
// mangest, is ended as before.
func TestRecoverWithAnUnreadableFile(t *testing.T) {
	t.Parallel()
	h := &stopHook{}
	f := newStuckFixture(t, h, time.Hour)
	unreadable := insertLeftRun(t, f, 2)
	if err := os.WriteFile(filepath.Join(f.svc.Dir(unreadable), ansibleFile), []byte(`{"pid": 12`), 0o600); err != nil {
		t.Fatal(err)
	}
	linked := insertLeftRun(t, f, 3)
	if err := os.Symlink(filepath.Join(f.svc.Dir(unreadable), ansibleFile), filepath.Join(f.svc.Dir(linked), ansibleFile)); err != nil {
		t.Fatal(err)
	}
	older := insertLeftRun(t, f, 4)

	ended, err := f.svc.Recover(context.Background())
	if err != nil || !slices.Equal(ended, []int64{older}) {
		t.Fatalf("Recover = %v, %v; want [%d]", ended, err, older)
	}
	if h.calls.Load() != 0 {
		t.Errorf("StopLeft called %d times, want none", h.calls.Load())
	}
	if stuck := f.svc.StuckRuns(); !slices.Equal(stuck, []int64{unreadable, linked}) {
		t.Errorf("StuckRuns = %v, want [%d %d]", stuck, unreadable, linked)
	}
	wantStillRunning(t, f, unreadable)
	wantStillRunning(t, f, linked)
	wantRestarted(t, f, older)
	wantBusy(t, f, 2)
	wantBusy(t, f, 3)

	// The file goes, as when someone removed it: the run is not taken for
	// one an older mangest left, and stays stuck.
	for _, id := range []int64{unreadable, linked} {
		if err := os.Remove(filepath.Join(f.svc.Dir(id), ansibleFile)); err != nil {
			t.Fatal(err)
		}
		if run, err := f.svc.Cancel(context.Background(), id); err != nil || run.Status != StatusRunning {
			t.Errorf("Cancel of run %d once its file is gone = %+v, %v; want it still running", id, run, err)
		}
	}
	if stuck := f.svc.StuckRuns(); !slices.Equal(stuck, []int64{unreadable, linked}) {
		t.Errorf("StuckRuns once the files are gone = %v, want [%d %d]", stuck, unreadable, linked)
	}
	wantBusy(t, f, 2)
	wantBusy(t, f, 3)
	if h.calls.Load() != 0 {
		t.Errorf("StopLeft called %d times with no file to start from, want none", h.calls.Load())
	}

	// Once a file that can be read is there, the next try starts from it.
	ident := ansible.Identity{Pid: 4242, Pgid: 4242, Started: "1.000000", Program: "python3", Boot: "b"}
	for i, id := range []int64{unreadable, linked} {
		writeAnsibleFile(t, f, id, ident)
		if run, err := f.svc.Cancel(context.Background(), id); err != nil || run.Status != StatusFailed {
			t.Errorf("Cancel of run %d with its file repaired = %+v, %v; want the run failed", id, run, err)
		}
		if got := h.got.Load(); h.calls.Load() != int32(i+1) || got == nil || !reflect.DeepEqual(*got, ident) {
			t.Errorf("StopLeft called %d times, last with %+v; want %d, with %+v", h.calls.Load(), got, i+1, ident)
		}
		wantRestarted(t, f, id)
	}
	if stuck := f.svc.StuckRuns(); len(stuck) != 0 {
		t.Errorf("StuckRuns = %v, want none", stuck)
	}
}

// Acceptance, in part: what a failed stop found is what the next try
// starts from, in memory and in the run's file, so a process found then is
// still stopped once the process that started it has exited. The run, and
// its server, stay busy until a try stops it.
func TestStuckRunKeepsWhatTheStopFound(t *testing.T) {
	t.Parallel()
	survivor := ansible.Process{Pid: 5151, Pgid: 5151, Started: "2.000000", ID: 77}
	h := &stopHook{survivor: survivor}
	h.fail.Store(true)
	f := newStuckFixture(t, h, time.Hour)
	id := insertLeftRun(t, f, 2)
	ident := ansible.Identity{Pid: 4242, Pgid: 4242, Started: "1.000000", ID: 9, Boot: "b"}
	writeAnsibleFile(t, f, id, ident)

	if ended, err := f.svc.Recover(context.Background()); err != nil || len(ended) != 0 {
		t.Fatalf("Recover = %v, %v; want nothing ended", ended, err)
	}
	onDisk, err := f.svc.readAnsible(id)
	if err != nil || !slices.Equal(onDisk.Found, []ansible.Process{survivor}) {
		t.Errorf("%s after the failed stop: %+v, %v; want it to name the survivor", ansibleFile, onDisk, err)
	}
	// Someone puts back the file as it was: what was found is kept.
	writeAnsibleFile(t, f, id, ident)
	for range 2 {
		if run, err := f.svc.Cancel(context.Background(), id); err != nil || run.Status != StatusRunning {
			t.Fatalf("Cancel = %+v, %v; want the run, still running", run, err)
		}
		if got := h.got.Load(); got == nil || !slices.Equal(got.Found, []ansible.Process{survivor}) {
			t.Errorf("the try after a failed one got %+v, want it to start from the survivor", got)
		}
		wantStillRunning(t, f, id)
		wantBusy(t, f, 2)
	}

	h.fail.Store(false)
	if run, err := f.svc.Cancel(context.Background(), id); err != nil || run.Status != StatusFailed {
		t.Fatalf("Cancel = %+v, %v; want the run failed", run, err)
	}
	if got := h.got.Load(); got == nil || !slices.Equal(got.Found, []ansible.Process{survivor}) {
		t.Errorf("the try that worked got %+v, want it to start from the survivor", got)
	}
	wantNoAnsibleFile(t, f, id)
	wantOutcome(t, f.run(t, f.request(t, "playbooks/ping.yml", "", local(2, "this-mac"))), StatusSucceeded, "", 0)
}

// Acceptance, in part: Ansible does not run until what
// identifies it is written. If that cannot be written, the run fails
// before Ansible runs, its held process is gone, and its server is free.
func TestAnsibleThatCannotBeNotedDoesNotRun(t *testing.T) {
	t.Parallel()
	f := newFixtureFrom(t, withSleep)
	marks := t.TempDir()
	req := f.request(t, "playbooks/sleep.yml", `{"marks": "`+marks+`"}`, local(1, "this-mac"))
	held := 0
	f.svc.ansibleStarted = func(id int64, pid int) {
		held = pid
		// A folder where the file is written first: the write fails.
		if err := os.Mkdir(filepath.Join(f.svc.Dir(id), ansibleFileNew), 0o700); err != nil {
			t.Error(err)
		}
	}
	run, err := f.svc.Start(context.Background(), req)
	if err == nil || run.Status != StatusFailed {
		t.Fatalf("Start = %+v, %v; want the run failed and an error", run, err)
	}
	if held == 0 {
		t.Fatal("Ansible was not started, held")
	}
	if err := syscall.Kill(held, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("the held process %d: %v, want it gone", held, err)
	}
	if out := f.output(t, run.ID); out != "" {
		t.Errorf("Ansible ran; output:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(marks, "sleeper")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the playbook's task ran: %v", err)
	}
	wantNoAnsibleFile(t, f, run.ID)
	if _, err := os.Lstat(filepath.Join(f.svc.Dir(run.ID), ansibleFileNew)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s is still there: %v", ansibleFileNew, err)
	}
	f.svc.ansibleStarted = nil
	wantOutcome(t, f.run(t, f.request(t, "playbooks/ping.yml", "", local(1, "this-mac"))), StatusSucceeded, "", 0)
}

// Acceptance, in part: a mangest stopped while it wrote the
// file leaves at most its first part, and an Ansible that never ran, as
// the end of mangest ends a held Ansible (ansible's
// TestHeldAnsibleEndsWithItsMangest). The run ends as an older mangest's
// run does, and nothing is stopped.
func TestRecoverEndsARunWhoseFileWasNotFinished(t *testing.T) {
	t.Parallel()
	h := &stopHook{}
	f := newStuckFixture(t, h, time.Hour)
	id := insertLeftRun(t, f, 2)
	if err := os.WriteFile(filepath.Join(f.svc.Dir(id), ansibleFileNew), []byte(`{"pid": 4242, "pg`), 0o600); err != nil {
		t.Fatal(err)
	}
	if ended, err := f.svc.Recover(context.Background()); err != nil || !slices.Equal(ended, []int64{id}) {
		t.Fatalf("Recover = %v, %v; want [%d]", ended, err, id)
	}
	if h.calls.Load() != 0 {
		t.Errorf("StopLeft called %d times, want none", h.calls.Load())
	}
	wantRestarted(t, f, id)
	if _, err := os.Lstat(filepath.Join(f.svc.Dir(id), ansibleFileNew)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s is still there: %v", ansibleFileNew, err)
	}
	wantOutcome(t, f.run(t, f.request(t, "playbooks/ping.yml", "", local(2, "this-mac"))), StatusSucceeded, "", 0)
}
