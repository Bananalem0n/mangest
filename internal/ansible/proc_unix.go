//go:build unix

package ansible

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// startAlone starts cmd in a session of its own, so it has no controlling
// terminal and cannot prompt on the one mangest was started from. When the
// command's context ends, the whole process group is killed: Ansible starts
// ssh and workers of its own, and killing Ansible alone would leave them
// running.
func startAlone(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error {
		return signalGroup(cmd.Process.Pid, syscall.SIGKILL)
	}
}

// gateScript holds the process it runs in until mangest writes "go" to
// its file descriptor 3, then runs the program its arguments name in its
// place: the same process, so with the pid, start time and process group,
// and on macOS the unique id, read while it was held. Anything else, such
// as the end of file the pipe gives once mangest has exited, ends it with
// status 125 before that program runs. The descriptors are closed first,
// so the program does not get them.
//
// It first writes to its file descriptor 4, which tells mangest the shell
// runs the script: the /bin/sh of macOS runs another shell in its place
// before that, so only then is the held process what it stays until
// mangest lets it go (measured on macOS 26). Should mangest have exited,
// the write ends it.
const gateScript = `printf r >&4 && exec 4>&- || exit 125
IFS= read -r go <&3 && [ "$go" = go ] || exit 125
exec 3<&-
exec "$@"`

// gateShell runs gateScript. Every system mangest runs on has it.
const gateShell = "/bin/sh"

// hold makes cmd start held by gateScript. It returns the end of the pipe
// that lets cmd go, the end of the one cmd says it is ready on, and the
// ends cmd gets, which the caller closes once cmd has started.
func hold(cmd *exec.Cmd) (release, ready *os.File, given []*os.File, err error) {
	goR, goW, err := os.Pipe()
	if err != nil {
		return nil, nil, nil, err
	}
	readyR, readyW, err := os.Pipe()
	if err != nil {
		goR.Close()
		goW.Close()
		return nil, nil, nil, err
	}
	// $0 names the program in the shell's messages; "$@" runs it with its
	// arguments as given, Path first, as exec would have. They are the
	// shell's arguments, never part of the script, so the shell parses
	// nothing of them.
	cmd.Args = append([]string{"sh", "-c", gateScript, cmd.Path, cmd.Path}, cmd.Args[1:]...)
	cmd.Path = gateShell
	cmd.ExtraFiles = []*os.File{goR, readyW}
	return goW, readyR, []*os.File{goR, readyW}, nil
}

// readyWait bounds how long StartHeld waits for the held process to say it
// is ready. One that has not by then is let go as it is: Identity reads it
// then, and Running what it runs once let go.
const readyWait = 10 * time.Second

// waitReady waits for the held process to write to ready, or exit.
func waitReady(ready *os.File) {
	// A pipe that cannot take a deadline is read without one: the
	// process writes or exits, and the context kills it.
	_ = ready.SetReadDeadline(time.Now().Add(readyWait))
	var b [1]byte
	_, _ = ready.Read(b[:])
}

// killFunc sends a signal, as syscall.Kill does. Tests stand in one that
// refuses some processes.
type killFunc func(pid int, sig syscall.Signal) error

// signalGroup sends sig to every process in the process group pgid. A
// group that no longer exists is not an error.
func signalGroup(pgid int, sig syscall.Signal) error {
	return signalGroupWith(syscall.Kill, pgid, sig)
}

func signalGroupWith(kill killFunc, pgid int, sig syscall.Signal) error {
	err := kill(-pgid, sig)
	if errors.Is(err, syscall.ESRCH) {
		// Everything in the group has already exited.
		return nil
	}
	if errors.Is(err, syscall.EPERM) && runtime.GOOS == "darwin" {
		// macOS refuses to signal a group whose processes have all
		// exited but are not yet collected (measured on macOS 26). A
		// live process that may not be signalled is caught when it is
		// signalled by its pid.
		return nil
	}
	return err
}

// Stop stops ansible-playbook and what it started. It first interrupts
// Ansible's process group, as Ctrl-C would: Ansible answers by stopping
// its workers and exiting. If Ansible is still running after grace, it
// kills Ansible and every process descended from it. Either way it then
// kills whatever Ansible started that outlived it, including what was
// started while Ansible was stopping, and returns once Ansible has exited
// and no such process is left, or with an error. Wait must be running or
// be called, as Stop waits for it to see Ansible exit. A process that
// outlives Ansible may hold its output open, so Stop does not wait for
// Wait to finish copying the output. It reports false, and does nothing,
// when Ansible had already exited.
//
// Ansible's workers start sessions of their own (measured with
// ansible-core 2.21), so its process group alone does not reach them, nor
// the commands they run. A process whose parent exits is handed to the
// system's first process, so walking the process table down from Ansible
// misses it too. Stop finds Ansible's processes by what the run started
// and nothing else (see tracker): by that walk; by having found the same
// process under Ansible in an earlier reading; and, on macOS, by the
// unique id and version of the process that started each one, which
// macOS keeps when that process exits. It reads the table every
// watchEvery while Ansible stops, so a process started meanwhile is known
// before it can be orphaned, and on Linux reads the lists of children of
// Ansible and its known processes every adoptEvery, as a child Ansible
// starts as it stops can be orphaned sooner, when Ansible exits. Only ids,
// versions, start times and program names are read: never another
// process's arguments or environment.
//
// What this cannot find is a process that lost its parent before any
// reading saw it, readings starting with Stop: on macOS only when no
// reading saw that parent either, on Linux when it happened within one
// adoptEvery, elsewhere whenever it happened. A
// process that a program of the run put in the background, and that left
// the run's tree before Stop, is left running, as it is when a run ends
// by itself.
//
// A pid is given to a new process once the old one is reaped, so nothing
// is signalled on the strength of an old reading. Ansible's own group is
// signalled only while Ansible is not yet reaped, when its id is still
// Ansible's. Any other process is signalled only as found to be Ansible's
// in a table read just before.
func (p *Playbook) Stop(grace time.Duration) (bool, error) {
	t := newTracker(p.cmd.Process.Pid)
	var errs []error
	if !p.whileUnreaped(func() {
		errs = append(errs, t.read(true), signalGroup(t.root, syscall.SIGINT))
	}) {
		return false, nil
	}
	timer := time.NewTimer(grace)
	defer timer.Stop()
	watch := time.NewTicker(watchEvery)
	defer watch.Stop()
	// adopt is nil, and never fires, where the system gives no list of a
	// process's children (childrenOf).
	var adopt <-chan time.Time
	if t.children != nil {
		tick := time.NewTicker(adoptEvery)
		defer tick.Stop()
		adopt = tick.C
	}
	stopping := true
	for stopping {
		select {
		case <-p.gone:
			stopping = false
		case <-watch.C:
			// A failed reading only loses what a later one may still
			// find; killLeft reports a table it cannot read.
			p.whileUnreaped(func() { _ = t.read(true) })
		case <-adopt:
			p.whileUnreaped(t.adopt)
		case <-timer.C:
			p.whileUnreaped(func() {
				err := t.read(true)
				errs = append(errs, signalGroup(t.root, syscall.SIGKILL))
				if err != nil && !isUnreadable(err) {
					// What was read before cannot be checked, so only
					// Ansible's group is killed now. killLeft below
					// tries the rest again.
					errs = append(errs, err)
					return
				}
				// A process that cannot be read is not killed now;
				// killLeft below reports it if it still cannot be.
				errs = append(errs, t.killNow(t.known))
			})
			<-p.gone
			stopping = false
		}
	}
	errs = append(errs, t.killLeft())
	if err := errors.Join(errs...); err != nil {
		return true, fmt.Errorf("stop ansible-playbook: %w", err)
	}
	return true, nil
}

// watchEvery is how often Stop reads the process table while Ansible
// stops.
const watchEvery = 20 * time.Millisecond

// adoptEvery is how often Stop reads, where the system lists them, the
// children of Ansible and of its known processes (tracker.adopt). A table
// reading costs milliseconds on a busy machine, these lists microseconds.
//
// This narrows, not closes, the gap on Linux. A child started
// and orphaned within one adoptEvery, as when its parent exits at once,
// is still missed. Closing it needs membership the kernel keeps for a
// run: a cgroup per run (SysProcAttr.UseCgroupFD, where a cgroup is
// delegated) or a per-run process that outlives Ansible as its
// PR_SET_CHILD_SUBREAPER. PR_SET_CHILD_SUBREAPER on mangest itself was
// rejected: orphans of every run, and ssh's ControlPersist masters, would
// all become mangest's children with nothing to tell whose run they are,
// and mangest would have to reap them beside os/exec's own waits.
const adoptEvery = 2 * time.Millisecond

// waitExitedPoll waits for the process pid, a child of this program, to
// exit, without reaping it, by asking ps every so often. It is for
// systems without a call that waits for that.
func waitExitedPoll(pid int) {
	path, err := psPath()
	if err != nil {
		return
	}
	for {
		out, err := exec.Command(path, "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
		state := strings.TrimSpace(string(out))
		if err != nil || state == "" || strings.HasPrefix(state, "Z") {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// proc is one process in the process table.
type proc struct {
	pid, ppid, pgid int
	// started is when the process started, and command the name of the
	// program it runs, as far as the system tells. With the process group
	// they tell a process from a later one given the same pid, where id
	// does not.
	started string
	command string
	// id is the unique id macOS gives each process, which no other process
	// gets until the system restarts, and parent the unique id of the
	// process that started it. Both are 0 where the system has none.
	// macOS changes parent to launchd's when a process whose parent has
	// exited runs a new program (measured on macOS 26).
	id, parent uint64
	// version is the version macOS gives a process each time it starts or
	// runs a new program, from one count for the whole system, and
	// parentVersion the version the process that started it had then,
	// which macOS keeps for good (measured). Both are 0 where the system
	// has none.
	version, parentVersion uint32
}

// same reports whether p and q, read from two tables, are one process. A
// pid is given to a new process only once the old one has exited, so a
// start time that is exact (exactStart) tells them apart, and on macOS the
// unique id does as well. ps gives a start time only to the second, so
// where it is read the process group and program name must match too.
// None of them moves when the system's clock is changed, nor when the
// process runs a new program, but for the name that ps gives.
func (p proc) same(q proc) bool {
	if p.pid != q.pid || p.id != q.id || p.started != q.started {
		return false
	}
	return exactStart || p.pgid == q.pgid && p.command == q.command
}

// psPaths are where ps is looked for before PATH, which the program's
// own environment may have narrowed.
var psPaths = []string{"/bin/ps", "/usr/bin/ps"}

// psPath finds ps.
func psPath() (string, error) {
	for _, p := range psPaths {
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() {
			return p, nil
		}
	}
	path, err := exec.LookPath("ps")
	if err != nil {
		return "", errors.New("ps is not installed")
	}
	return path, nil
}

// parseTable reads the lines the ps table asks ps for: pid, parent pid,
// process group, state, start time and program name. A process that has
// exited but is not yet reaped is left out: it runs nothing and cannot be
// killed. A line has no length limit, and the name, last, may hold spaces.
func parseTable(out []byte) []proc {
	var table []proc
	for line := range bytes.SplitSeq(out, []byte("\n")) {
		f := strings.Fields(string(line))
		if len(f) < 9 || strings.HasPrefix(f[3], "Z") {
			continue
		}
		var p proc
		var errs [3]error
		p.pid, errs[0] = strconv.Atoi(f[0])
		p.ppid, errs[1] = strconv.Atoi(f[1])
		p.pgid, errs[2] = strconv.Atoi(f[2])
		if errors.Join(errs[:]...) != nil {
			continue
		}
		// lstart is five words in the C locale, such as "Sun Dec  6
		// 14:02:06 2026", on macOS and on Linux.
		p.started = strings.Join(f[4:9], " ")
		p.command = strings.Join(f[9:], " ")
		table = append(table, p)
	}
	return table
}

// tree returns the processes in table that are roots or descend from one.
func tree(table []proc, roots map[int]bool) []proc {
	children := map[int][]proc{}
	var out []proc
	for _, p := range table {
		children[p.ppid] = append(children[p.ppid], p)
		if roots[p.pid] {
			out = append(out, p)
		}
	}
	for i := 0; i < len(out); i++ {
		for _, c := range children[out[i].pid] {
			// A process is its own parent only in a broken table; pid 0
			// and 1 are the system's.
			if c.pid > 1 && !roots[c.pid] {
				roots[c.pid] = true
				out = append(out, c)
			}
		}
	}
	return out
}

// stillRunning returns those of known, read from an earlier table, that
// table, read now, still holds as the same process.
func stillRunning(known, table []proc) []proc {
	now := make(map[int]proc, len(table))
	for _, p := range table {
		now[p.pid] = p
	}
	var out []proc
	for _, k := range known {
		if p, ok := now[k.pid]; ok && p.same(k) {
			out = append(out, p)
		}
	}
	return out
}

// tracker finds Ansible's processes in readings of the process table. It
// starts from Ansible alone, so everything it finds was started by the
// run.
type tracker struct {
	// root is Ansible's pid.
	root int
	// known is what the last reading found of Ansible's.
	known []proc
	// unread is what an earlier reading found of Ansible's that the last
	// could not read (checkedTable). Each may still run, so it is kept,
	// but it is not signalled until a reading shows it is the same process.
	unread []proc
	// ids and versions hold the unique id and every version any reading
	// found of a process of Ansible's, ended ones included, where the
	// system gives them.
	ids      map[uint64]bool
	versions map[uint32]bool
	// kill sends the signals: syscall.Kill, but in tests.
	kill killFunc
	// children lists the children of a process (childrenOf), or is nil.
	children func(pid int) []int
}

func newTracker(root int) *tracker {
	return &tracker{root: root, ids: map[uint64]bool{}, versions: map[uint32]bool{}, kill: syscall.Kill, children: childrenOf}
}

// adopt adds to known each child of Ansible, or of a process known to be
// Ansible's, that known lacks. Run while Ansible is not yet reaped, so
// its pid is its own. A process that leaves Ansible's session and whose
// parent then exits is handed to the system's first process, and only a
// reading made before that finds it; table readings come every
// watchEvery, and a child Ansible starts while it stops can be orphaned
// sooner when Ansible exits (seen on Linux CI). Once in known, update
// keeps it while it is the same process, whoever its parent is then.
func (t *tracker) adopt() {
	have := map[int]bool{t.root: true}
	for _, k := range t.known {
		have[k.pid] = true
	}
	parents := []proc{{pid: t.root}}
	for _, k := range t.known {
		if k.pid != t.root {
			parents = append(parents, k)
		}
	}
	for _, parent := range parents {
		for _, kid := range t.children(parent.pid) {
			if have[kid] {
				continue
			}
			c, err := procOf(kid)
			if err != nil || c.ppid != parent.pid || !killable(c) {
				continue
			}
			// A known pid may name another process by now. Read after
			// the child, the same process there means it was the
			// child's parent when the child was read.
			if parent.pid != t.root {
				if q, err := procOf(parent.pid); err != nil || !q.same(parent) {
					continue
				}
			}
			have[kid] = true
			t.known = append(t.known, c)
		}
	}
}

// read reads the process table and updates t from it. rootAlive is true
// only while Ansible is not yet reaped, when its pid is still its own.
// When a process t found cannot be read, t is still updated from the rest
// and read returns an *unreadable error.
func (t *tracker) read(rootAlive bool) error {
	table, err := t.checkedTable()
	if err != nil && !isUnreadable(err) {
		return err
	}
	t.update(table, rootAlive)
	t.keepUnread(err)
	return err
}

// unreadable is the error checkedTable returns, with the table, when a
// process it must check cannot be read.
type unreadable struct {
	procs []proc
	errs  []error
}

func (u *unreadable) Error() string { return errors.Join(u.errs...).Error() }

func isUnreadable(err error) bool {
	var u *unreadable
	return errors.As(err, &u)
}

// keepUnread sets t.unread to the processes err, from checkedTable, names.
func (t *tracker) keepUnread(err error) {
	t.unread = nil
	if u := (*unreadable)(nil); errors.As(err, &u) {
		t.unread = slices.Clone(u.procs)
	}
}

// checkedTable reads the process table for t. The table leaves out a
// process it cannot read, which may still be running, so each process of
// want, and of what t found, that the table does not show is read again
// on its own: it must have exited, or its pid must name another process
// now. Those that cannot be read are returned in an *unreadable error,
// with the rest of the table, so that no caller takes them for gone.
func (t *tracker) checkedTable(want ...proc) ([]proc, error) {
	table, err := processTable()
	if err != nil {
		return nil, err
	}
	if !exactStart {
		// ps lists every process; it leaves none out.
		return table, nil
	}
	var u unreadable
	for _, k := range slices.Concat(want, t.known, t.unread) {
		if slices.ContainsFunc(table, k.same) || slices.ContainsFunc(u.procs, k.same) {
			continue
		}
		p, err := procOf(k.pid)
		switch {
		case errors.Is(err, ErrExited):
		case err != nil:
			u.procs = append(u.procs, k)
			u.errs = append(u.errs, fmt.Errorf("check process %d (%s): %w", k.pid, k.command, err))
		case p.same(k):
			// It was read after the table was.
			table = append(table, p)
		}
	}
	if len(u.procs) > 0 {
		return table, &u
	}
	return table, nil
}

// update sets known to what of table, read just now, is Ansible's, which
// is what descends, by the parent each process has now, from any of:
//
//   - Ansible itself, when rootAlive;
//   - a process the last reading found, if it is still the same process;
//   - a process started by one an earlier reading found, as its parent's
//     unique id or version tells, even after that process exited and it
//     was handed to the system's first process.
//
// A pid of known that now names another process counts for nothing, and a
// process that may not be killed is never in known.
func (t *tracker) update(table []proc, rootAlive bool) {
	roots := map[int]bool{}
	if rootAlive {
		roots[t.root] = true
	}
	// One that could not be read before is Ansible's again once it can be.
	for _, p := range stillRunning(slices.Concat(t.known, t.unread), table) {
		roots[p.pid] = true
	}
	for _, p := range table {
		if p.id != 0 && (t.ids[p.id] || t.ids[p.parent]) || p.parentVersion != 0 && t.versions[p.parentVersion] {
			roots[p.pid] = true
		}
	}
	var found []proc
	for _, p := range tree(table, roots) {
		if p.id != 0 {
			t.ids[p.id] = true
		}
		if p.version != 0 {
			t.versions[p.version] = true
		}
		if killable(p) {
			found = append(found, p)
		}
	}
	t.known = found
}

// killable reports whether p may be killed: never this program or its
// own process group, nor the system's first processes.
func killable(p proc) bool {
	return p.pid > 1 && p.pgid > 1 && p.pid != os.Getpid() && p.pgid != syscall.Getpgrp()
}

// killNow kills procs, read from the process table a moment ago, and the
// process groups that one of them leads, so a child one of them starts
// meanwhile goes too. A group whose leader is not one of procs is left
// alone: it was not formed by a process of Ansible's, or its leader has
// exited and its id may be given to a new group once its last process
// has. The groups go first: a leader's group keeps its id while the
// leader runs, and each of procs was running a moment ago.
func (t *tracker) killNow(procs []proc) error {
	var errs []error
	var groups, pids []int
	for _, p := range procs {
		if !killable(p) {
			continue
		}
		if p.pid == p.pgid {
			groups = append(groups, p.pgid)
		}
		pids = append(pids, p.pid)
	}
	for _, g := range groups {
		errs = append(errs, signalGroupWith(t.kill, g, syscall.SIGKILL))
	}
	for _, pid := range pids {
		if err := t.kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// killRounds is how many times killLeft reads the process table and kills
// what it finds before it gives up, and killPause how long it waits after
// each kill for the killed processes to end.
const (
	killRounds = 10
	killPause  = 50 * time.Millisecond
)

// killLeft kills, once Ansible has exited, what it started that is still
// running, as update finds it. A process can start another between a
// reading and the kill, so killLeft reads the table again until it finds
// nothing left. A process it found that cannot be read is not killed, and
// killLeft fails while there is one.
func (t *tracker) killLeft() error {
	var err error
	for range killRounds {
		rerr := t.read(false)
		if rerr != nil && !isUnreadable(rerr) {
			return errors.Join(err, rerr)
		}
		if len(t.known) == 0 {
			return rerr
		}
		err = t.killNow(t.known)
		time.Sleep(killPause)
	}
	return errors.Join(err, fmt.Errorf("processes Ansible started are still running after %d attempts to kill them", killRounds))
}
