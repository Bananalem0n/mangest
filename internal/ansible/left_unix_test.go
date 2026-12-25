//go:build unix

package ansible

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"mangest/internal/ansible/ansibletest"
)

// A left Ansible that answers the interrupt exits by itself, and a child
// that ignores it is killed once Ansible has exited.
func TestStopLeftInterruptsFirst(t *testing.T) {
	child := filepath.Join(t.TempDir(), "child")
	p, out, waited, pids := startStandIn(t, `#!/bin/sh
trap 'echo interrupted; exit 7' INT
sleep 600 &
echo $! > `+ansibletest.Quote(child)+`
wait
`, child)
	id, err := p.Identity()
	if err != nil {
		t.Fatal(err)
	}
	if id.Pid != p.Pid() || id.Pgid != p.Pid() || id.Started == "" || id.Boot == "" {
		t.Fatalf("Identity = %+v, want Ansible's pid %d as its own group, with a start time and the system's start", id, p.Pid())
	}
	start := time.Now()
	_, found, err := StopLeft(id, 10*time.Second)
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("StopLeft took %v: it waited for the grace period instead of the interrupt", took)
	}
	if !found || err != nil {
		t.Errorf("StopLeft = %v, %v; want true, nil", found, err)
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
	if _, err := p.Identity(); !errors.Is(err, ErrExited) {
		t.Errorf("Identity after the exit: %v, want ErrExited", err)
	}
}

// A left Ansible that ignores the interrupt is killed after the grace
// period, with a child in a session of its own and that child's child.
func TestStopLeftKillsAfterTheGracePeriod(t *testing.T) {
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
	id, err := p.Identity()
	if err != nil {
		t.Fatal(err)
	}
	grace := 500 * time.Millisecond
	start := time.Now()
	_, found, err := StopLeft(id, grace)
	took := time.Since(start)
	if !found || err != nil {
		t.Errorf("StopLeft = %v, %v; want true, nil", found, err)
	}
	if took < grace || took > grace+5*time.Second {
		t.Errorf("StopLeft took %v with a grace period of %v", took, grace)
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

// A process that StopLeft could not stop is still found by a later
// StopLeft, given what the first returned, once the processes that
// started it, and linked it to Ansible, have exited.
func TestStopLeftKeepsWhatItFoundAfterItsParentsExit(t *testing.T) {
	marks := t.TempDir()
	middle, last := filepath.Join(marks, "middle"), filepath.Join(marks, "last")
	p, _, waited, pids := startStandIn(t, `#!/bin/sh
sh -c 'echo $$ > "$0"
python3 -c "import os, sys, time
os.setsid()
open(sys.argv[1], \"w\").write(str(os.getpid()))
time.sleep(600)" "$1" &
wait' `+ansibletest.Quote(middle)+` `+ansibletest.Quote(last)+` &
wait
`, middle, last)
	survivor := pids[1]
	id, err := p.Identity()
	if err != nil {
		t.Fatal(err)
	}
	// The survivor leads a group of its own; it alone refuses the kill.
	refuse := func(pid int, sig syscall.Signal) error {
		if pid == survivor || pid == -survivor {
			return syscall.EPERM
		}
		return syscall.Kill(pid, sig)
	}
	left, found, err := stopLeft(id, 200*time.Millisecond, refuse)
	if !found || err == nil {
		t.Fatalf("stopLeft with the survivor refusing = %v, %v; want true and an error", found, err)
	}
	<-waited
	if !processGone(pids[0], 5*time.Second) {
		t.Fatalf("the survivor's parent %d is still running", pids[0])
	}
	if !slices.ContainsFunc(left.Found, func(f Process) bool { return f.Pid == survivor }) {
		t.Fatalf("stopLeft returned %+v, which does not name the survivor %d", left.Found, survivor)
	}
	if processGone(survivor, 0) {
		t.Fatal("the survivor has gone")
	}
	// On Linux the survivor is now linked to nothing of Ansible's but by
	// what stopLeft found; on macOS by the unique ids it saw as well.
	// Without those, as on Linux, it is still found; without what was
	// found too, it is not.
	alone := left
	alone.IDs, alone.Versions, alone.ID = nil, nil, 0
	bare := alone
	bare.Found = nil
	if _, found, err := stopLeft(bare, 200*time.Millisecond, refuse); found || err != nil {
		t.Errorf("stopLeft of Ansible's record alone = %v, %v; want false, nil: the test shows nothing", found, err)
	}
	for name, record := range map[string]Identity{"as returned": left, "without unique ids": alone} {
		if processGone(survivor, 0) {
			break
		}
		again, found, err := stopLeft(record, 200*time.Millisecond, refuse)
		if !found || err == nil || !slices.ContainsFunc(again.Found, func(f Process) bool { return f.Pid == survivor }) {
			t.Errorf("%s: stopLeft again = %+v, %v, %v; want the survivor still found", name, again.Found, found, err)
		}
	}
	_, found, err = StopLeft(alone, 200*time.Millisecond)
	if !found || err != nil {
		t.Errorf("StopLeft once the survivor can be killed = %v, %v; want true, nil", found, err)
	}
	if !processGone(survivor, 5*time.Second) {
		t.Errorf("the survivor %d is still running", survivor)
	}
}

// startSleep starts sleep in a session of its own, as Ansible is, and
// reads it from the process table. The test kills and reaps it at the
// end.
func startSleep(t *testing.T) (*exec.Cmd, proc) {
	t.Helper()
	cmd := exec.Command("sleep", "600")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reaped := make(chan struct{})
	go func() {
		cmd.Wait()
		close(reaped)
	}()
	t.Cleanup(func() {
		cmd.Process.Kill()
		<-reaped
	})
	var p proc
	var err error
	// Until sleep has started, the process table may show the program
	// that started it.
	deadline := time.Now().Add(5 * time.Second)
	for {
		p, err = procOf(cmd.Process.Pid)
		if err == nil && p.command == "sleep" || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("read sleep's process: %v", err)
	}
	return cmd, p
}

func identityOf(t *testing.T, p proc) Identity {
	t.Helper()
	boot, err := bootID()
	if err != nil {
		t.Fatal(err)
	}
	return Identity{Pid: p.pid, Pgid: p.pgid, Started: p.started, Program: p.command, ID: p.id, Boot: boot}.withVersion(p.version)
}

// A record whose pid now names another process stops nothing: not that
// process, nor what it started.
func TestStopLeftStopsNothingUnderAPidGivenAgain(t *testing.T) {
	earlier, before := startShell(t)
	syscall.Kill(-before.pgid, syscall.SIGKILL)
	earlier.Process.Kill()
	if !processGone(before.pid, 5*time.Second) {
		t.Fatal("the earlier process did not exit")
	}
	// Linux counts start times in hundredths of a second.
	time.Sleep(30 * time.Millisecond)
	_, other := startShell(t)
	child := childOf(t, other)
	// The record of the earlier process, with the pid it would have if the
	// system had given it to the other one.
	id := identityOf(t, before)
	id.Pid, id.Pgid = other.pid, other.pgid
	_, found, err := StopLeft(id, 200*time.Millisecond)
	if found || err != nil {
		t.Errorf("StopLeft = %v, %v; want false, nil", found, err)
	}
	// Both end at an interrupt, so ones still running got none.
	time.Sleep(100 * time.Millisecond)
	for _, p := range []proc{other, child} {
		if now, err := procOf(p.pid); err != nil || !now.same(p) {
			t.Errorf("process %d (%s) is gone (%v)", p.pid, p.command, err)
		}
	}
}

// A record read before the system last started names nothing that runs
// now, even a process that has the pid, group and start time it names.
func TestStopLeftStopsNothingAfterTheSystemStartedAgain(t *testing.T) {
	_, other := startShell(t)
	child := childOf(t, other)
	id := identityOf(t, other)
	id.Boot = "an earlier start of the system"
	_, found, err := StopLeft(id, 200*time.Millisecond)
	if found || err != nil {
		t.Errorf("StopLeft = %v, %v; want false, nil", found, err)
	}
	time.Sleep(100 * time.Millisecond)
	for _, p := range []proc{other, child} {
		if now, err := procOf(p.pid); err != nil || !now.same(p) {
			t.Errorf("process %d (%s) is gone (%v)", p.pid, p.command, err)
		}
	}
}

// startShell starts a shell that starts sleep, in a session of its own as
// Ansible is. The test kills both and reaps the shell at the end.
func startShell(t *testing.T) (*exec.Cmd, proc) {
	t.Helper()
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
	p, err := procOf(pid)
	if err != nil {
		t.Fatalf("read the shell's process: %v", err)
	}
	return cmd, p
}

// childOf waits for parent's first child and returns it.
func childOf(t *testing.T, parent proc) proc {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		table, err := processTable()
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range table {
			if p.ppid == parent.pid && p.command == "sleep" {
				return p
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("process %d started no sleep", parent.pid)
	return proc{}
}

// same tells a process from one given its pid later by the exact start
// time, and the unique id on macOS, and nothing that changes with the
// system's clock or when a process runs a new program or starts a group.
func TestSameProcess(t *testing.T) {
	if !exactStart {
		t.Skip("start times here are read from ps, to the second")
	}
	mac := proc{pid: 10, pgid: 10, started: "1765000000.000001", command: "Python", id: 7}
	linux := mustStat(t, "10 (ansible-playboo) S 1 10 10 0 -1 4194560 900 0 0 0 31 7 0 0 20 0 1 0 412345 1000 200 18446744073709551615")
	cases := []struct {
		name      string
		now, then proc
		want      bool
	}{
		{"same mac", mac, mac, true},
		{"other pid", proc{pid: 11, pgid: 10, started: mac.started, command: "Python", id: 7}, mac, false},
		{"other unique id", proc{pid: 10, pgid: 10, started: mac.started, command: "Python", id: 8}, mac, false},
		{"started a microsecond later", proc{pid: 10, pgid: 10, started: "1765000000.000002", command: "Python", id: 7}, mac, false},
		{"no unique id in the record", mac, proc{pid: 10, pgid: 10, started: mac.started, command: "Python"}, false},
		{"group and program changed", proc{pid: 10, pgid: 99, started: mac.started, command: "sleep", id: 7}, mac, true},
		{"same linux", linux, linux, true},
		// Read again later, after the clock was set back an hour: what
		// changes is the time it has run, not when it started.
		{"linux after a clock step", mustStat(t, "10 (ansible-playboo) S 1 10 10 0 -1 4194560 950 0 0 0 360031 7 0 0 20 0 3 0 412345 1000 200 18446744073709551615"), linux, true},
		{"linux, pid given again a tick later", mustStat(t, "10 (ansible-playboo) S 1 10 10 0 -1 4194560 900 0 0 0 31 7 0 0 20 0 1 0 412346 1000 200 18446744073709551615"), linux, false},
		{"linux, pid given again a tick before", mustStat(t, "10 (ansible-playboo) S 1 10 10 0 -1 4194560 900 0 0 0 31 7 0 0 20 0 1 0 412344 1000 200 18446744073709551615"), linux, false},
		{"linux, group and program changed", mustStat(t, "10 (sleep) S 1 77 77 0 -1 4194560 900 0 0 0 31 7 0 0 20 0 1 0 412345 1000 200 18446744073709551615"), linux, true},
	}
	for _, c := range cases {
		if got := c.now.same(c.then); got != c.want {
			t.Errorf("%s: same = %v, want %v", c.name, got, c.want)
		}
	}
}

func mustStat(t *testing.T, line string) proc {
	t.Helper()
	p, err := parseStat([]byte(line + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// parseStat reads Linux's process status lines, program names with spaces
// and parentheses included, and leaves out processes that have exited.
func TestParseStat(t *testing.T) {
	p, err := parseStat([]byte("4242 (a (b) c) S 4000 4100 4100 0 -1 4194560 0 0 0 0 0 0 0 0 20 0 1 0 98765 0 0 0\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := proc{pid: 4242, ppid: 4000, pgid: 4100, started: "98765", command: "a (b) c"}
	if p != want {
		t.Errorf("parseStat = %+v, want %+v", p, want)
	}
	if _, err := parseStat([]byte("4242 (x) Z 4000 4100 4100 0 -1 4194560 0 0 0 0 0 0 0 0 20 0 1 0 98765 0 0 0")); !errors.Is(err, errEnded) {
		t.Errorf("a process that has exited: %v, want errEnded", err)
	}
	for _, bad := range []string{"", "4242 x S 1 1 1", "4242 (x) S 1 1", "x (y) S 1 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 5 0 0 0"} {
		if _, err := parseStat([]byte(bad)); err == nil {
			t.Errorf("parseStat(%q): no error", bad)
		}
	}
}

// What an earlier StopLeft found starts a tracker again, but only while
// the process table shows it as the same process: a pid given to another
// process since is not followed.
func TestLeftTrackerFollowsWhatWasFound(t *testing.T) {
	id := Identity{Pid: 100, Pgid: 100, Started: "1.000000", Boot: "b",
		Found: []Process{{Pid: 300, Pgid: 300, Started: "1.500000"}, {Pid: 400, Pgid: 400, Started: "1.700000"}}}
	table := []proc{
		// Ansible's pid, now another process.
		{pid: 100, ppid: 1, pgid: 100, started: "2.000000", command: "zsh"},
		// Found, and still running, with no link to Ansible left.
		{pid: 300, ppid: 1, pgid: 300, started: "1.500000", command: "Python"},
		{pid: 301, ppid: 300, pgid: 300, started: "1.600000", command: "sleep"},
		// Found's pid 400, given to another process.
		{pid: 400, ppid: 1, pgid: 400, started: "3.000000", command: "Python"},
		{pid: 401, ppid: 400, pgid: 400, started: "3.100000", command: "sleep"},
	}
	tr := leftTracker(id)
	if _, alive := findRoot(table, proc{pid: id.Pid, pgid: id.Pgid, started: id.Started}); alive {
		t.Error("findRoot took pid 100 for Ansible")
	}
	tr.update(table, false)
	if got := pidsOf(tr.known); !slices.Equal(got, []int{300, 301}) {
		t.Errorf("found %v, want [300 301]", got)
	}
	got := tr.record(id).Found
	if len(got) != 2 || got[0].Pid+got[1].Pid != 601 {
		t.Errorf("record = %+v, want 300 and 301", got)
	}
}

// A record of a process that has exited, and left nothing, stops nothing.
func TestStopLeftWithNothingLeft(t *testing.T) {
	cmd, p := startSleep(t)
	cmd.Process.Kill()
	if !processGone(p.pid, 5*time.Second) {
		t.Fatal("the process did not exit")
	}
	if _, found, err := StopLeft(identityOf(t, p), time.Second); found || err != nil {
		t.Errorf("StopLeft = %v, %v; want false, nil", found, err)
	}
	for _, bad := range []Identity{
		{Pid: 1, Pgid: 1, Started: "x", Program: "sleep", Boot: "b"},
		{Pid: p.pid, Pgid: p.pgid, Started: p.started, Program: p.command},
		// mangest always writes the program's name.
		{Pid: p.pid, Pgid: p.pgid, Started: p.started, Boot: "b"},
		{Pid: p.pid, Pgid: p.pgid, Started: p.started, Program: p.command, Boot: "b", Found: []Process{{Pid: 1, Started: "x"}}},
	} {
		if _, _, err := StopLeft(bad, time.Second); err == nil {
			t.Errorf("StopLeft of %+v: no error", bad)
		}
	}
}

// A held Ansible's process, read before it runs, is Ansible's once it
// does: the record a mangest writes before it lets Ansible run names it.
// Until then it runs nothing, and the end of mangest, or Abort, ends it.
func TestHeldAnsibleIsTheProcessItsRecordNames(t *testing.T) {
	mark := filepath.Join(t.TempDir(), "ran")
	ansibletest.StandIn(t, "ansible-playbook", `#!/bin/sh
echo ran > `+ansibletest.Quote(mark)+`
exec sleep 600
`)
	start := func() *Playbook {
		p, err := StartHeld(context.Background(), PlaybookCall{Dir: t.TempDir(), Playbook: "x.yml"}, &syncBuffer{})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}

	p := start()
	id, err := p.Identity()
	if err != nil {
		t.Fatal(err)
	}
	// StartHeld returns once the held process is what it stays until it
	// is let go: the shell /bin/sh runs in its place has started.
	held, err := procOf(p.Pid())
	if err != nil || id.Program == "" || held.command != id.Program {
		t.Fatalf("the record names the program %q; the held process runs %q (%v)", id.Program, held.command, err)
	}
	time.Sleep(200 * time.Millisecond)
	if fileExists(mark) {
		t.Error("the held Ansible ran before it was let go")
	}
	if still, err := procOf(p.Pid()); err != nil || still.command != held.command || still.version != held.version {
		t.Errorf("the held process changed from %+v to %+v (%v) before it was let go", held, still, err)
	}
	if err := p.Release(); err != nil {
		t.Fatal(err)
	}
	var now proc
	deadline := time.Now().Add(5 * time.Second)
	for now.command != "sleep" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		now, _ = procOf(p.Pid())
	}
	if now.command != "sleep" {
		t.Fatalf("the released Ansible did not run: %+v", now)
	}
	if !now.same(proc{pid: id.Pid, pgid: id.Pgid, started: id.Started, id: id.ID}) || now.pgid != id.Pgid {
		t.Errorf("the record %+v does not name the process Ansible runs in: %+v", id, now)
	}
	ran := p.Running(id)
	t.Logf("versions held %v, running %v", id.Versions, ran.Versions)
	// The program Ansible runs is noted; it does not make the process
	// another (same, above).
	if ran.Program != "sleep" {
		t.Errorf("Running noted the program %q, want sleep", ran.Program)
	}
	if exactStart && now.version != 0 && !slices.Contains(ran.Versions, now.version) {
		t.Errorf("Running noted the versions %v, without the running program's %d", ran.Versions, now.version)
	}
	// Stop returns once Wait has seen Ansible exit.
	waited := make(chan error, 1)
	go func() {
		_, err := p.Wait()
		waited <- err
	}()
	if _, err := p.Stop(time.Second); err != nil {
		t.Error(err)
	}
	if err := <-waited; err != nil {
		t.Error(err)
	}

	if err := os.Remove(mark); err != nil {
		t.Fatal(err)
	}
	q := start()
	q.Abort()
	code, err := q.Wait()
	if code != 125 || err != nil {
		t.Errorf("Wait after Abort = %d, %v; want 125, nil", code, err)
	}
	if fileExists(mark) {
		t.Error("the aborted Ansible ran")
	}
}

func fileExists(name string) bool {
	_, err := os.Stat(name)
	return err == nil
}

// holderEnv, when set, makes TestHeldAnsibleEndsWithItsMangest stand in
// for a mangest that started Ansible held and is then killed.
const holderEnv = "MANGEST_TEST_HOLDER"

// Acceptance, in part: a mangest killed with SIGKILL before it
// lets a held Ansible run, as before what identifies Ansible is written,
// leaves no Ansible running: the held process ends without running it.
func TestHeldAnsibleEndsWithItsMangest(t *testing.T) {
	if os.Getenv(holderEnv) != "" {
		p, err := StartHeld(context.Background(), PlaybookCall{Dir: os.Getenv(holderEnv), Playbook: "x.yml"}, &syncBuffer{})
		if err != nil {
			t.Fatal(err)
		}
		fmt.Printf("held %d\n", p.Pid())
		select {}
	}
	mark := filepath.Join(t.TempDir(), "ran")
	ansibletest.StandIn(t, "ansible-playbook", `#!/bin/sh
echo ran > `+ansibletest.Quote(mark)+`
`)
	holder := exec.Command(os.Args[0], "-test.run=^TestHeldAnsibleEndsWithItsMangest$", "-test.count=1")
	// Its temporary folders go where this test removes them.
	holder.Env = append(os.Environ(), holderEnv+"="+t.TempDir(), "TMPDIR="+t.TempDir())
	out, err := holder.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		holder.Process.Kill()
		holder.Wait()
	})
	pid := 0
	lines := bufio.NewScanner(out)
	for pid == 0 && lines.Scan() {
		fmt.Sscanf(lines.Text(), "held %d", &pid)
	}
	if pid == 0 {
		t.Fatal("the stand-in mangest started nothing")
	}
	held, err := procOf(pid)
	if err != nil {
		t.Fatalf("the held process %d: %v", pid, err)
	}
	time.Sleep(100 * time.Millisecond)
	if fileExists(mark) {
		t.Fatal("the held Ansible ran before it was let go")
	}
	holder.Process.Signal(syscall.SIGKILL)
	holder.Wait()
	deadline := time.Now().Add(5 * time.Second)
	for {
		now, err := procOf(pid)
		if errors.Is(err, ErrExited) || err == nil && !now.same(held) {
			break
		}
		if time.Now().After(deadline) {
			syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("the held process %d is still there after its mangest was killed", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if fileExists(mark) {
		t.Error("Ansible ran after its mangest was killed")
	}
}
