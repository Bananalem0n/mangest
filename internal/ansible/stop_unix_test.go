//go:build unix

package ansible

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"mangest/internal/ansible/ansibletest"
)

// startStandIn starts the stand-in ansible-playbook and waits until it has
// written each of files, which hold one pid each. Wait runs in the
// background: its result arrives on the returned channel.
func startStandIn(t *testing.T, script string, files ...string) (*Playbook, *syncBuffer, <-chan int, []int) {
	t.Helper()
	ansibletest.StandIn(t, "ansible-playbook", script)
	out := &syncBuffer{}
	p, err := StartPlaybook(context.Background(), PlaybookCall{Dir: t.TempDir(), Playbook: "x.yml"}, out)
	if err != nil {
		t.Fatal(err)
	}
	waited := make(chan int, 1)
	go func() {
		code, err := p.Wait()
		if err != nil {
			t.Errorf("Wait: %v", err)
		}
		waited <- code
	}()
	var pids []int
	deadline := time.Now().Add(10 * time.Second)
	for _, f := range files {
		for {
			b, _ := os.ReadFile(f)
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 1 {
				pids = append(pids, pid)
				t.Cleanup(func() {
					if !processGone(pid, 0) {
						syscall.Kill(pid, syscall.SIGKILL)
					}
				})
				break
			}
			if time.Now().After(deadline) {
				p.Stop(0)
				t.Fatalf("the stand-in did not write %s; output %q", f, out.String())
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	return p, out, waited, pids
}

// A playbook that answers the interrupt exits by itself, and a child that
// ignores it, as a non-interactive shell's background job does, is killed
// once Ansible has exited.
func TestStopInterruptsFirst(t *testing.T) {
	child := filepath.Join(t.TempDir(), "child")
	p, out, waited, pids := startStandIn(t, `#!/bin/sh
trap 'echo interrupted; exit 7' INT
sleep 600 &
echo $! > `+ansibletest.Quote(child)+`
wait
`, child)
	start := time.Now()
	stopped, err := p.Stop(10 * time.Second)
	took := time.Since(start)
	if !stopped || err != nil {
		t.Errorf("Stop = %v, %v; want true, nil", stopped, err)
	}
	if took > 5*time.Second {
		t.Errorf("Stop took %v: it waited for the grace period instead of the interrupt", took)
	}
	if code := <-waited; code != 7 {
		t.Errorf("exit status %d, want 7 from the stand-in's interrupt handler", code)
	}
	if !strings.Contains(out.String(), "interrupted") {
		t.Errorf("output %q: the stand-in was not interrupted", out.String())
	}
	if !processGone(pids[0], 5*time.Second) {
		t.Errorf("the child %d that ignored the interrupt is still running", pids[0])
	}
}

// A playbook that ignores the interrupt is killed after the grace period,
// with a child that left its process group for a session of its own, as
// Ansible's workers do.
func TestStopKillsAfterTheGracePeriod(t *testing.T) {
	marks := t.TempDir()
	child, grandchild := filepath.Join(marks, "child"), filepath.Join(marks, "grandchild")
	p, _, waited, pids := startStandIn(t, `#!/bin/sh
trap '' INT TERM
python3 -c 'import os, subprocess, sys, time
os.setsid()
open(sys.argv[1], "w").write(str(os.getpid()))
subprocess.Popen(["/bin/sh", "-c", "echo $$ > \"$0\"; exec sleep 600", sys.argv[2]])
time.sleep(600)' `+ansibletest.Quote(child)+` `+ansibletest.Quote(grandchild)+` &
wait
`, child, grandchild)
	if pgid, err := syscall.Getpgid(pids[0]); err != nil || pgid == p.Pid() {
		t.Fatalf("the child's process group is %d (%v): it should have left Ansible's", pgid, err)
	}
	grace := 500 * time.Millisecond
	start := time.Now()
	stopped, err := p.Stop(grace)
	took := time.Since(start)
	if !stopped || err != nil {
		t.Errorf("Stop = %v, %v; want true, nil", stopped, err)
	}
	if took < grace {
		t.Errorf("Stop took %v, less than the grace period %v", took, grace)
	}
	if took > grace+5*time.Second {
		t.Errorf("Stop took %v with a grace period of %v", took, grace)
	}
	if code := <-waited; code != -1 {
		t.Errorf("exit status %d, want -1 for a killed Ansible", code)
	}
	for _, pid := range pids {
		if !processGone(pid, 5*time.Second) {
			t.Errorf("process %d that Ansible started is still running", pid)
		}
	}
}

func TestStopAfterAnsibleExitedDoesNothing(t *testing.T) {
	ansibletest.StandIn(t, "ansible-playbook", "#!/bin/sh\nexit 0\n")
	p, err := StartPlaybook(context.Background(), PlaybookCall{Dir: t.TempDir(), Playbook: "x.yml"}, &syncBuffer{})
	if err != nil {
		t.Fatal(err)
	}
	if code, err := p.Wait(); code != 0 || err != nil {
		t.Fatalf("Wait = %d, %v", code, err)
	}
	if stopped, err := p.Stop(time.Second); stopped || err != nil {
		t.Errorf("Stop = %v, %v; want false, nil", stopped, err)
	}
}

func TestTree(t *testing.T) {
	table := []proc{
		{pid: 10, ppid: 1, pgid: 10}, {pid: 11, ppid: 10, pgid: 11}, {pid: 12, ppid: 11, pgid: 12},
		{pid: 13, ppid: 1, pgid: 13}, {pid: 14, ppid: 13, pgid: 13}, {pid: 15, ppid: 15, pgid: 15},
	}
	var got []int
	for _, p := range tree(table, map[int]bool{10: true}) {
		got = append(got, p.pid)
	}
	if want := []int{10, 11, 12}; !slices.Equal(got, want) {
		t.Errorf("tree of 10 = %v, want %v", got, want)
	}
}

func TestParseTable(t *testing.T) {
	out := []byte("    1     0     1 Ss   Sun Nov 29 00:17:48 2026     /sbin/launchd\n" +
		"  523     1   523 Ss   Sun Nov 29 00:19:08 2026     /usr/libexec/logd -x  y\n" +
		"  600     1   600 S    Sun Nov 29 00:19:08 2026\n" +
		"  601   600   600 Z    Sun Nov 29 00:19:09 2026     (sh)\n" +
		"  bad     1     1 S    Sun Nov 29 00:19:08 2026     x\n" +
		"  700     1\n")
	got := parseTable(out)
	want := []proc{
		{pid: 1, ppid: 0, pgid: 1, started: "Sun Nov 29 00:17:48 2026", command: "/sbin/launchd"},
		{pid: 523, ppid: 1, pgid: 523, started: "Sun Nov 29 00:19:08 2026", command: "/usr/libexec/logd -x y"},
		{pid: 600, ppid: 1, pgid: 600, started: "Sun Nov 29 00:19:08 2026"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("parseTable =\n%+v\nwant\n%+v", got, want)
	}
}

// pidsOf returns the pids of procs, sorted.
func pidsOf(procs []proc) []int {
	var pids []int
	for _, p := range procs {
		pids = append(pids, p.pid)
	}
	slices.Sort(pids)
	return pids
}

// After the grace period, what is killed is what the process table says
// is Ansible's at that moment: a pid read seconds before that now names
// another process is left alone, and a process Ansible started that left
// its session and lost its parent meanwhile is still killed. This is the
// table ps gives, with no unique ids.
func TestTrackerByProcessTable(t *testing.T) {
	const at, later = "Sun Dec  6 14:00:00 2026", "Sun Dec  6 14:00:05 2026"
	tr := newTracker(10)
	tr.update([]proc{
		{pid: 10, ppid: 1, pgid: 10, started: at, command: "ansible-playboo"},
		{pid: 11, ppid: 10, pgid: 11, started: at, command: "ansible worker"},
		{pid: 12, ppid: 11, pgid: 11, started: at, command: "sleep 600"},
		{pid: 13, ppid: 10, pgid: 13, started: at, command: "ansible worker"},
		{pid: 14, ppid: 13, pgid: 13, started: at, command: "ssh host"},
		{pid: 15, ppid: 10, pgid: 15, started: at, command: "ansible worker"},
		{pid: 20, ppid: 1, pgid: 20, started: at, command: "/usr/sbin/cupsd"},
	}, true)
	if got, want := pidsOf(tr.known), []int{10, 11, 12, 13, 14, 15}; !slices.Equal(got, want) {
		t.Fatalf("known = %v, want %v", got, want)
	}
	tr.update([]proc{
		{pid: 10, ppid: 1, pgid: 10, started: at, command: "ansible-playbook x.yml"},
		// 11 has exited, and its child 12 went to pid 1.
		{pid: 12, ppid: 1, pgid: 11, started: at, command: "sleep 600"},
		// 13 has exited and 14 with it; both pids are now others'.
		{pid: 13, ppid: 1, pgid: 13, started: later, command: "ansible worker"},
		{pid: 14, ppid: 1, pgid: 14, started: later, command: "/usr/sbin/cupsd"},
		// 15 is gone. 16 is new under Ansible, and 18 under 12.
		{pid: 16, ppid: 10, pgid: 16, started: later, command: "ansible worker"},
		{pid: 17, ppid: 16, pgid: 16, started: later, command: "sleep 1"},
		{pid: 18, ppid: 12, pgid: 11, started: later, command: "sleep 2"},
		{pid: 20, ppid: 1, pgid: 20, started: at, command: "/usr/sbin/cupsd"},
	}, true)
	if got, want := pidsOf(tr.known), []int{10, 12, 16, 17, 18}; !slices.Equal(got, want) {
		t.Errorf("known = %v, want %v", got, want)
	}
	// Once Ansible is reaped its pid may be another process's.
	tr.update([]proc{
		{pid: 10, ppid: 1, pgid: 10, started: later, command: "/usr/sbin/cupsd"},
		{pid: 30, ppid: 10, pgid: 10, started: later, command: "cupsd worker"},
		{pid: 12, ppid: 1, pgid: 11, started: at, command: "sleep 600"},
	}, false)
	if got, want := pidsOf(tr.known), []int{12}; !slices.Equal(got, want) {
		t.Errorf("after Ansible was reaped, known = %v, want %v", got, want)
	}
}

// Where the table gives unique ids and versions, a process whose parent
// exited before any reading saw the process is still found by its parent's
// id or version, and a pid that is now another process's, which a new id
// shows, is not. Nor is a process whose parent no reading found: nothing
// ties it to the run.
func TestTrackerByLineage(t *testing.T) {
	tr := newTracker(10)
	tr.update([]proc{
		{pid: 10, ppid: 1, pgid: 10, id: 100, parent: 1, version: 1000, parentVersion: 1},
		{pid: 11, ppid: 10, pgid: 11, id: 101, parent: 100, version: 1001, parentVersion: 1000},
		{pid: 20, ppid: 1, pgid: 20, id: 200, parent: 1, version: 2000, parentVersion: 1},
	}, true)
	if got, want := pidsOf(tr.known), []int{10, 11}; !slices.Equal(got, want) {
		t.Fatalf("known = %v, want %v", got, want)
	}
	tr.update([]proc{
		// 11 has run a new program, which gave it a new version.
		{pid: 11, ppid: 10, pgid: 11, id: 101, parent: 100, version: 1009, parentVersion: 1000},
	}, true)
	tr.update([]proc{
		// Ansible has exited and is reaped. It had started 12 and 11
		// had started 13; both went to pid 1 and no reading saw them
		// under their parents.
		{pid: 12, ppid: 1, pgid: 12, id: 102, parent: 100, version: 1002, parentVersion: 1000},
		{pid: 13, ppid: 1, pgid: 13, id: 103, parent: 101, version: 1003, parentVersion: 1001},
		{pid: 14, ppid: 13, pgid: 13, id: 104, parent: 103, version: 1004, parentVersion: 1003},
		// 17 and 18 have run a new program since, which set their
		// parent's unique id to launchd's; the version stays. 17 was
		// started by 11 before it ran its new program, 18 after.
		{pid: 17, ppid: 1, pgid: 17, id: 108, parent: 1, version: 1010, parentVersion: 1001},
		{pid: 18, ppid: 1, pgid: 18, id: 109, parent: 1, version: 1011, parentVersion: 1009},
		// 11's pid is now another process's.
		{pid: 11, ppid: 1, pgid: 11, id: 900, parent: 1, version: 9000, parentVersion: 1},
		// 15 was started by a process no reading saw; 16 is its child.
		{pid: 15, ppid: 1, pgid: 15, id: 105, parent: 99, version: 1005, parentVersion: 999},
		{pid: 16, ppid: 15, pgid: 15, id: 106, parent: 105, version: 1006, parentVersion: 1005},
		{pid: 20, ppid: 1, pgid: 20, id: 200, parent: 1, version: 2000, parentVersion: 1},
		// A process may never be killed when it is this program or in
		// its process group.
		{pid: os.Getpid(), ppid: 1, pgid: syscall.Getpgrp(), id: 107, parent: 100, version: 1007, parentVersion: 1000},
	}, false)
	if got, want := pidsOf(tr.known), []int{12, 13, 14, 17, 18}; !slices.Equal(got, want) {
		t.Errorf("known = %v, want %v", got, want)
	}
}

// waitExited returns once the process has exited, and leaves it for Wait
// to reap: until then its pid stays Ansible's, so Stop may signal it.
func TestWaitExitedLeavesTheProcessToReap(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", "sleep 0.3; exit 3")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	waitExited(cmd.Process.Pid)
	if took := time.Since(start); took < 200*time.Millisecond {
		t.Errorf("waitExited returned after %v, before the process exited", took)
	}
	out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(cmd.Process.Pid)).Output()
	if state := strings.TrimSpace(string(out)); err != nil || !strings.HasPrefix(state, "Z") {
		t.Errorf("process state %q (%v), want a zombie that is not yet reaped", state, err)
	}
	if err := cmd.Wait(); cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 3 {
		t.Errorf("Wait = %v; want exit status 3, reaped by Wait", err)
	}
}

// A process Ansible started in a session of its own is still killed after
// the grace period when its parent has exited meanwhile, so it is no
// longer under Ansible: Stop found it under Ansible when it began, and it
// is still the same process.
func TestStopKillsAnOrphanedDescendant(t *testing.T) {
	marks := t.TempDir()
	child, grandchild, orphan := filepath.Join(marks, "child"), filepath.Join(marks, "grandchild"), filepath.Join(marks, "orphan")
	p, _, waited, pids := startStandIn(t, `#!/bin/sh
trap 'touch `+ansibletest.Quote(orphan)+`' INT
python3 -c 'import os, subprocess, sys, time
os.setsid()
open(sys.argv[1], "w").write(str(os.getpid()))
subprocess.Popen(["/bin/sh", "-c", "echo $$ > \"$0\"; exec sleep 600", sys.argv[2]])
while not os.path.exists(sys.argv[3]):
    time.sleep(0.05)
os._exit(0)' `+ansibletest.Quote(child)+` `+ansibletest.Quote(grandchild)+` `+ansibletest.Quote(orphan)+` &
while :; do sleep 0.2; done
`, child, grandchild)
	grace := 2 * time.Second
	type result struct {
		stopped bool
		err     error
	}
	done := make(chan result, 1)
	go func() {
		stopped, err := p.Stop(grace)
		done <- result{stopped, err}
	}()
	// The test is only worth something if the grandchild lost its parent
	// before the grace period ended.
	orphaned := false
	for deadline := time.Now().Add(grace - 500*time.Millisecond); time.Now().Before(deadline); {
		out, err := exec.Command("ps", "-o", "ppid=", "-p", strconv.Itoa(pids[1])).Output()
		if ppid, perr := strconv.Atoi(strings.TrimSpace(string(out))); err == nil && perr == nil && ppid != pids[0] {
			orphaned = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	res := <-done
	if !orphaned {
		t.Fatal("the grandchild still had its parent when the grace period ended")
	}
	if !res.stopped || res.err != nil {
		t.Errorf("Stop = %v, %v; want true, nil", res.stopped, res.err)
	}
	if code := <-waited; code != -1 {
		t.Errorf("exit status %d, want -1 for a killed Ansible", code)
	}
	if !processGone(pids[1], 5*time.Second) {
		t.Errorf("the orphaned grandchild %d is still running", pids[1])
	}
}

// stopStartingAProcess starts a stand-in that answers the interrupt by
// running script in its own shell, which starts a process in a session of
// its own and writes its pid to the file named by $started, and then
// exits 7, long before the grace period ends. It stops the stand-in and
// returns the started process's pid once Stop has returned, so the caller
// can check it is gone.
func stopStartingAProcess(t *testing.T, script string) int {
	t.Helper()
	marks := t.TempDir()
	ready, started := filepath.Join(marks, "ready"), filepath.Join(marks, "started")
	handler := filepath.Join(marks, "handler")
	if err := os.WriteFile(handler, []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	p, out, waited, _ := startStandIn(t, `#!/bin/sh
started=`+ansibletest.Quote(started)+`
trap '. `+ansibletest.Quote(handler)+`; exit 7' INT
echo $$ > `+ansibletest.Quote(ready)+`
while :; do sleep 0.2; done
`, ready)
	grace := 5 * time.Second
	start := time.Now()
	stopped, err := p.Stop(grace)
	took := time.Since(start)
	b, _ := os.ReadFile(started)
	pid, perr := strconv.Atoi(strings.TrimSpace(string(b)))
	if perr == nil && pid > 1 {
		t.Cleanup(func() {
			if !processGone(pid, 0) {
				syscall.Kill(pid, syscall.SIGKILL)
			}
		})
	}
	if !stopped || err != nil {
		t.Errorf("Stop = %v, %v; want true, nil", stopped, err)
	}
	if code := <-waited; code != 7 {
		t.Fatalf("exit status %d, want 7 from the stand-in's interrupt handler; output %q", code, out.String())
	}
	if took > grace-time.Second {
		t.Fatalf("Stop took %v: the stand-in did not exit before the grace period %v ended", took, grace)
	}
	if perr != nil || pid <= 1 {
		t.Fatalf("the interrupt handler did not start its process: %q", b)
	}
	return pid
}

// A process Ansible starts while it stops, in a session of its own, is
// killed before Stop returns, though Ansible exits before the grace period
// ends and so before any reading of the table could find it under Ansible.
func TestStopKillsAChildStartedWhileStopping(t *testing.T) {
	pid := stopStartingAProcess(t, `python3 -c 'import os, sys
os.setsid()
open(sys.argv[1], "w").write(str(os.getpid()))
os.execv("/bin/sleep", ["sleep", "600"])' "$started" &
while [ ! -s "$started" ]; do sleep 0.01; done
`)
	if !processGone(pid, time.Second) {
		t.Errorf("the child %d started while Ansible stopped is still running after Stop returned", pid)
	}
}

// The same holds for a process started, while Ansible stops, by another
// that has exited before Ansible did, as a worker does that runs a
// command and is stopped.
func TestStopKillsAGrandchildStartedWhileStopping(t *testing.T) {
	pid := stopStartingAProcess(t, `python3 -c 'import subprocess, sys, time
p = subprocess.Popen(["/bin/sleep", "600"], start_new_session=True)
open(sys.argv[1], "w").write(str(p.pid))
time.sleep(0.3)' "$started"
`)
	if !processGone(pid, time.Second) {
		t.Errorf("the grandchild %d started while Ansible stopped is still running after Stop returned", pid)
	}
}

// adopt takes from a parent's list of children only a process whose
// parent is still that one: Ansible, or a known process that is still the
// same process. A list that names anything else adds nothing.
func TestAdoptKeepsOnlyChildrenOfAnsiblesProcesses(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})
	kid, self := cmd.Process.Pid, os.Getpid()
	lists := func(pid int) []int {
		if pid == self {
			// 1 and this program are not children of this program.
			return []int{kid, 1, self}
		}
		return nil
	}

	tr := newTracker(self)
	tr.children = lists
	tr.adopt()
	if len(tr.known) != 1 || tr.known[0].pid != kid {
		t.Errorf("known = %v, want only the child %d", tr.known, kid)
	}

	// Ansible is gone; a known entry whose pid now names another process
	// lends its pid's children nothing.
	stale, err := procOf(self)
	if err != nil {
		t.Fatal(err)
	}
	stale.started += "0"
	stale.id++
	tr = newTracker(1 << 30)
	tr.children = lists
	tr.known = []proc{stale}
	tr.adopt()
	if len(tr.known) != 1 {
		t.Errorf("known = %v, want the stale entry alone", tr.known)
	}
}
