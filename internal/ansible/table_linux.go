//go:build linux

package ansible

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// exactStart is true: see processTable.
const exactStart = true

// processTable lists the processes on this machine from /proc: for each,
// what its stat file holds of what ps shows (parseStat), and never its
// command line or environment. A process that has exited but is not yet
// reaped is left out: it runs nothing and cannot be killed.
//
// The start time is the one Linux noted when the process started, in clock
// ticks after the system started: it is not worked out from the clock, as
// ps does, so a change to the system's clock does not move it, and running
// a new program does not change it.
func processTable() ([]proc, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, fmt.Errorf("read the process table: %w", err)
	}
	table := make([]proc, 0, len(entries))
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		p, err := readProc(pid)
		if err != nil {
			// It has exited since it was listed, or may not be read. A
			// caller that must know which checks again (checkedTable).
			continue
		}
		table = append(table, p)
	}
	return table, nil
}

// procOf reads the process pid as processTable would list it. It returns
// ErrExited when there is no such process, or it has exited.
func procOf(pid int) (proc, error) {
	p, err := readProc(pid)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) || errors.Is(err, errEnded) {
		return proc{}, ErrExited
	}
	return p, err
}

// readProc is readStat, but in tests.
var readProc = readStat

func readStat(pid int) (proc, error) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return proc{}, err
	}
	return parseStat(b)
}

// childrenOf is readChildren (tracker.adopt).
var childrenOf = readChildren

// readChildren lists the children of the process pid, as each of its
// threads started them, from /proc (Linux 3.5 and later, where the kernel
// is built with CONFIG_PROC_CHILDREN, as Ubuntu's and Fedora's are). It
// returns nil when they cannot be read: the table readings still run.
func readChildren(pid int) []int {
	dir := "/proc/" + strconv.Itoa(pid) + "/task/"
	tasks, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []int
	for _, task := range tasks {
		b, err := os.ReadFile(dir + task.Name() + "/children")
		if err != nil {
			continue
		}
		for _, f := range strings.Fields(string(b)) {
			if n, err := strconv.Atoi(f); err == nil {
				out = append(out, n)
			}
		}
	}
	return out
}
