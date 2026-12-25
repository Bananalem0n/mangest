//go:build darwin || linux

package ansible

import (
	"slices"
	"syscall"
	"testing"
	"time"
)

// readProcAsIs is readProc as the system reads it, past failReading.
var readProcAsIs = readProc

// failReading makes the process table fail to read the process pid, as
// when the system does not let mangest read it, until the returned func
// is called or the test ends. It changes readProc, so a test that calls it
// must not run in parallel with another.
func failReading(t *testing.T, pid int) (restore func()) {
	t.Helper()
	read := readProc
	readProc = func(p int) (proc, error) {
		if p == pid {
			return proc{}, syscall.EPERM
		}
		return read(p)
	}
	restore = func() { readProc = read }
	t.Cleanup(restore)
	return restore
}

// stillThere reports whether p is still running as the same process.
func stillThere(p proc) bool {
	now, err := readProcAsIs(p.pid)
	return err == nil && now.same(p)
}

func processOf(p proc) Process {
	return Process{Pid: p.pid, Pgid: p.pgid, Started: p.started, Program: p.command, ID: p.id}
}

// A recorded process that cannot be read is not taken for
// one that has exited. StopLeft fails and does not signal it, so the run
// stays busy, whether that process is Ansible or one an earlier StopLeft
// found; what can be read is still stopped. Once the process can be read,
// StopLeft stops it.
func TestStopLeftCannotTellARecordedProcessItCannotRead(t *testing.T) {
	_, root := startSleep(t)
	_, survivor := startSleep(t)
	_, readable := startSleep(t)
	_, unrelated := startSleep(t)
	gone, exited := startSleep(t)
	gone.Process.Kill()
	if !processGone(exited.pid, 5*time.Second) {
		t.Fatal("the process did not exit")
	}
	withSurvivors := identityOf(t, exited)
	withSurvivors.Found = []Process{processOf(survivor), processOf(readable)}

	for _, c := range []struct {
		name     string
		record   Identity
		target   proc
		stopped  []proc
		wantKept []Process
	}{
		{"Ansible", identityOf(t, root), root, nil, nil},
		{"a process found earlier", withSurvivors, survivor, []proc{readable}, []Process{processOf(survivor)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			// A process of no run that cannot be read changes nothing.
			restoreUnrelated := failReading(t, unrelated.pid)
			restore := failReading(t, c.target.pid)
			left, _, err := StopLeft(c.record, 200*time.Millisecond)
			if err == nil {
				t.Fatalf("StopLeft with process %d unreadable = %+v, nil; want an error", c.target.pid, left)
			}
			for _, p := range c.stopped {
				if !processGone(p.pid, 5*time.Second) {
					t.Errorf("process %d, which could be read, is still running", p.pid)
				}
			}
			if !stillThere(c.target) {
				t.Fatalf("process %d, which could not be read, was stopped", c.target.pid)
			}
			if c.wantKept != nil && !slices.Equal(left.Found, c.wantKept) {
				t.Errorf("StopLeft returned %+v, want %+v: what could not be read", left.Found, c.wantKept)
			}
			restore()
			restoreUnrelated()
			if _, found, err := StopLeft(left, 200*time.Millisecond); !found || err != nil {
				t.Errorf("StopLeft once the process can be read = %v, %v; want true, nil", found, err)
			}
			if !processGone(c.target.pid, 5*time.Second) {
				t.Errorf("process %d is still running", c.target.pid)
			}
		})
	}
	if !stillThere(unrelated) {
		t.Error("the unrelated process was stopped")
	}
}
