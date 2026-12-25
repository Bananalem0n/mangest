//go:build unix && !darwin && !linux

package ansible

import (
	"context"
	"fmt"
	"os/exec"
	"time"
)

// exactStart is false: ps gives a start time only to the second, worked
// out from the current time, so a change to the system's clock moves it.
// mangest has no id of the system's start here either (bootID), so it
// identifies no process for a later mangest (Identity).
const exactStart = false

// processTable lists the processes on this machine, as ps reports them.
// It asks for the program's name, not its command line, so it never holds
// another process's arguments.
func processTable() ([]proc, error) {
	path, err := psPath()
	if err != nil {
		return nil, fmt.Errorf("read the process table: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "-A", "-ww", "-o", "pid=", "-o", "ppid=", "-o", "pgid=",
		"-o", "stat=", "-o", "lstart=", "-o", "comm=")
	cmd.Env = []string{"LC_ALL=C"}
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("read the process table: %w", err)
	}
	return parseTable(out), nil
}

// procOf reads the process pid as processTable lists it. It returns
// ErrExited when there is no such process, or it has exited.
func procOf(pid int) (proc, error) {
	table, err := processTable()
	if err != nil {
		return proc{}, err
	}
	for _, p := range table {
		if p.pid == pid {
			return p, nil
		}
	}
	return proc{}, ErrExited
}

// childrenOf is nil: ps lists no process's children by themselves, and a
// table reading is all Stop has here.
var childrenOf func(pid int) []int
