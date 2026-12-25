//go:build unix

package ansible

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// errEnded means a process has exited but is not yet reaped.
var errEnded = errors.New("the process has exited")

// parseStat reads a process's line in Linux's /proc/<pid>/stat (proc(5)):
// its pid, its program's name in parentheses, which may itself hold spaces
// and parentheses, its state, parent pid and process group, and, as the
// 22nd field, when it started, in clock ticks after the system started.
// It returns errEnded for a process that has exited.
func parseStat(b []byte) (proc, error) {
	s := strings.TrimSpace(string(b))
	open, end := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
	if open <= 0 || end < open {
		return proc{}, fmt.Errorf("process status %q: no program name", s)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(s[:open]))
	if err != nil {
		return proc{}, fmt.Errorf("process status %q: %w", s, err)
	}
	// f[0] is the third field: the state.
	f := strings.Fields(s[end+1:])
	if len(f) < 20 {
		return proc{}, fmt.Errorf("process status %q: %d fields after the name, want 20 or more", s, len(f))
	}
	switch f[0] {
	case "Z", "X", "x":
		return proc{}, errEnded
	}
	ppid, err1 := strconv.Atoi(f[1])
	pgid, err2 := strconv.Atoi(f[2])
	started, err3 := strconv.ParseUint(f[19], 10, 64)
	if err := errors.Join(err1, err2, err3); err != nil {
		return proc{}, fmt.Errorf("process status %q: %w", s, err)
	}
	return proc{pid: pid, ppid: ppid, pgid: pgid, started: strconv.FormatUint(started, 10),
		command: s[open+1 : end]}, nil
}
