//go:build unix

package ansibletest

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// Proc is a process as the process table shows it: its id, its parent's
// id and when it started. Tests read nothing more of any process, so they
// never see another program's arguments or environment, which may hold
// its secrets.
type Proc struct {
	PID, PPID int
	// Started is when the process started, to the second. With PID it
	// tells a process from a later one given the same id.
	Started string
}

// Is reports whether p and q are the same process. Its parent may have
// changed: an orphan is moved to another parent.
func (p Proc) Is(q Proc) bool { return p.PID == q.PID && p.Started == q.Started }

func (p Proc) String() string {
	return fmt.Sprintf("%d (parent %d, started %s)", p.PID, p.PPID, p.Started)
}

func readProcesses() ([]Proc, error) {
	cmd := exec.Command("ps", "-A", "-o", "pid=", "-o", "ppid=", "-o", "lstart=")
	// The same start time reads the same in every reading.
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("ps: %w", err)
	}
	var table []Proc
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		ppid, err2 := strconv.Atoi(f[1])
		if err1 == nil && err2 == nil {
			table = append(table, Proc{PID: pid, PPID: ppid, Started: strings.Join(f[2:], " ")})
		}
	}
	return table, nil
}

// Processes reads the process table.
func Processes(t testing.TB) []Proc {
	t.Helper()
	table, err := readProcesses()
	if err != nil {
		t.Fatal(err)
	}
	return table
}

// Find returns the process pid in table.
func Find(table []Proc, pid int) (Proc, bool) {
	for _, p := range table {
		if p.PID == pid {
			return p, true
		}
	}
	return Proc{}, false
}

// Ancestor returns the process that pid is, or descends from, whose
// parent is parent.
func Ancestor(table []Proc, pid, parent int) (Proc, bool) {
	// A chain of parents is never longer than the table.
	for range table {
		p, ok := Find(table, pid)
		if !ok {
			return Proc{}, false
		}
		if p.PPID == parent {
			return p, true
		}
		pid = p.PPID
	}
	return Proc{}, false
}

// Tree returns those of roots that table shows still running as the same
// process, and every process descended from one of them.
func Tree(table []Proc, roots ...Proc) []Proc {
	in := map[int]bool{}
	var out []Proc
	for _, p := range table {
		if slices.ContainsFunc(roots, p.Is) {
			in[p.PID] = true
			out = append(out, p)
		}
	}
	for grew := true; grew; {
		grew = false
		for _, p := range table {
			if in[p.PPID] && !in[p.PID] {
				in[p.PID] = true
				out = append(out, p)
				grew = true
			}
		}
	}
	return out
}

// Follow reads the process table every 20ms until the test ends. It
// returns a function that lists root and every process seen descended
// from it so far, after one more reading. A process seen once stays
// followed after its parent exits, so what it starts is seen too.
func Follow(t testing.TB, root Proc) func() []Proc {
	var mu sync.Mutex
	seen := []Proc{root}
	update := func() error {
		table, err := readProcesses()
		if err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		for _, p := range Tree(table, seen...) {
			if !slices.ContainsFunc(seen, p.Is) {
				seen = append(seen, p)
			}
		}
		return nil
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for {
			if err := update(); err != nil {
				t.Errorf("follow process %d: %v", root.PID, err)
				return
			}
			select {
			case <-stop:
				return
			case <-tick.C:
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		<-done
	})
	return func() []Proc {
		t.Helper()
		if err := update(); err != nil {
			t.Fatalf("follow process %d: %v", root.PID, err)
		}
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

// Running returns those of procs that are still running as the same
// process, waiting up to within for each to exit.
func Running(t testing.TB, procs []Proc, within time.Duration) []Proc {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		var left []Proc
		for _, p := range Processes(t) {
			if slices.ContainsFunc(procs, p.Is) {
				left = append(left, p)
			}
		}
		if len(left) == 0 || time.Now().After(deadline) {
			return left
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Kill sends SIGKILL to each of procs that is still running as the same
// process, so a test leaves nothing running, whatever it found.
func Kill(t testing.TB, procs []Proc) {
	t.Helper()
	for _, p := range Running(t, procs, 0) {
		syscall.Kill(p.PID, syscall.SIGKILL)
	}
}
