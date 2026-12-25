//go:build darwin

package ansible

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// readTable reads the process table and returns the entries of the given
// pids, by pid, and the number of processes read.
func readTable(t *testing.T, pids ...int) (map[int]proc, int) {
	t.Helper()
	table, err := processTable()
	if err != nil {
		t.Fatal(err)
	}
	got := map[int]proc{}
	for _, p := range table {
		for _, pid := range pids {
			if p.pid == pid {
				got[pid] = p
			}
		}
	}
	return got, len(table)
}

// processTable reads this test's own process as the system knows it, and
// a child of it with this process's unique id and version as its parent's.
// A process whose parent has exited, and which launchd now holds, keeps
// its parent's version even once it runs a new program: Stop relies on
// that to find what Ansible started.
func TestProcessTableOnMacOS(t *testing.T) {
	// The shell says it is ready and waits for a line, so it can be read
	// while it runs, then puts a sleeper in the background and exits.
	shell := exec.Command("/bin/sh", "-c", `echo ready; read x; sleep 600 >/dev/null 2>&1 & echo $!`)
	in, err := shell.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := shell.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := shell.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		shell.Process.Kill()
		shell.Wait()
	})
	// macOS's /bin/sh runs another shell, a new program with a new
	// version, so the shell is read once it says it runs the script.
	lines := bufio.NewScanner(stdout)
	if !lines.Scan() || lines.Text() != "ready" {
		t.Fatalf("the shell did not say it was ready: %q, %v", lines.Text(), lines.Err())
	}
	got, n := readTable(t, os.Getpid(), shell.Process.Pid)
	if n < 3 {
		t.Fatalf("the process table has %d processes", n)
	}
	self, sh := got[os.Getpid()], got[shell.Process.Pid]
	if self.ppid != os.Getppid() || self.pgid != syscall.Getpgrp() || self.id == 0 {
		t.Errorf("this process reads as %+v; want ppid %d, pgid %d and a unique id", self, os.Getppid(), syscall.Getpgrp())
	}
	if sh.ppid != os.Getpid() || sh.parent != self.id || sh.id == 0 || sh.id == self.id || sh.started == "" {
		t.Fatalf("the shell reads as %+v; want ppid %d, parent id %d and a start time", sh, os.Getpid(), self.id)
	}
	if self.version == 0 || sh.version == 0 || sh.version == self.version || sh.parentVersion == 0 {
		t.Fatalf("this process reads as %+v and the shell as %+v; want versions", self, sh)
	}

	io.WriteString(in, "\n")
	in.Close()
	if !lines.Scan() {
		t.Fatalf("the shell did not print the sleeper's pid: %v", lines.Err())
	}
	sleeper, err := strconv.Atoi(strings.TrimSpace(lines.Text()))
	if err != nil || sleeper <= 1 {
		t.Fatalf("the shell printed %q, not the sleeper's pid", lines.Text())
	}
	t.Cleanup(func() { syscall.Kill(sleeper, syscall.SIGKILL) })
	if err := shell.Wait(); err != nil {
		t.Fatalf("the shell: %v", err)
	}
	// The shell has exited and is reaped; launchd takes the sleeper, which
	// may run sleep before or after that.
	var orphan proc
	for deadline := time.Now().Add(5 * time.Second); ; {
		got, _ := readTable(t, sleeper)
		orphan = got[sleeper]
		if orphan.ppid == 1 && orphan.command == "sleep" || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if orphan.ppid != 1 || orphan.command != "sleep" || orphan.parentVersion != sh.version || orphan.id == 0 {
		t.Errorf("the sleeper whose shell exited reads as %+v; want ppid 1, sleep, and the shell's version %d as its parent's", orphan, sh.version)
	}
}
