//go:build unix

package ansible

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"syscall"
	"time"
)

// Identity reads what identifies Ansible's process, for StopLeft. Read
// while Ansible is held (StartHeld), it is what Ansible's process will
// still be once it runs, and it is read while Ansible is not yet reaped,
// when its pid is still its own. It returns ErrExited once Ansible has
// exited, and errors.ErrUnsupported on a system where mangest cannot
// tell a process from a later one (see Identity).
func (p *Playbook) Identity() (Identity, error) {
	id, err := Identity{}, ErrExited
	p.whileUnreaped(func() { id, err = ReadIdentity(p.cmd.Process.Pid) })
	return id, err
}

// ReadIdentity reads what identifies process pid, for StopLeft. The caller
// makes sure pid names the process it means, as a child of its own that
// it has not reaped. It returns ErrExited when there is no such process,
// or it has exited, and errors.ErrUnsupported on a system where mangest
// cannot tell a process from a later one.
func ReadIdentity(pid int) (Identity, error) {
	if !exactStart {
		return Identity{}, errors.ErrUnsupported
	}
	boot, err := bootID()
	if err != nil {
		return Identity{}, fmt.Errorf("identify process %d: %w", pid, err)
	}
	pr, err := procOf(pid)
	if errors.Is(err, ErrExited) {
		return Identity{}, ErrExited
	}
	if err != nil {
		return Identity{}, fmt.Errorf("identify process %d: %w", pid, err)
	}
	id := Identity{Pid: pr.pid, Pgid: pr.pgid, Started: pr.started, Program: pr.command, ID: pr.id, Boot: boot}
	return id.withVersion(pr.version), nil
}

// runningWait bounds how long Running waits for a released Ansible to run,
// and runningSettle how long, once it runs a new program, for it to run
// yet another in its place, as a program may when it starts (env, or the
// shell macOS's /bin/sh runs, do).
const (
	runningWait   = 2 * time.Second
	runningSettle = 250 * time.Millisecond
)

// Running waits for Ansible, released after id was read while it was held,
// to run, and returns id with what its process is then: the name of the
// program it runs, and on macOS the versions macOS gives the process as it
// runs each program, by which what Ansible starts is found once Ansible
// has exited (see Identity). It returns once the process has run the same
// program for runningSettle, has exited, or runningWait has passed.
func (p *Playbook) Running(id Identity) Identity {
	deadline := time.Now().Add(runningWait)
	var settled time.Time
	for now := time.Now(); now.Before(deadline); now = time.Now() {
		var pr proc
		err := ErrExited
		p.whileUnreaped(func() { pr, err = procOf(id.Pid) })
		if err != nil || pr.id != id.ID || pr.started != id.Started {
			return id
		}
		// Each new program gives a new version, where there are versions.
		// Elsewhere its name tells: Ansible's is not the shell's.
		if id.ID != 0 && !slices.Contains(id.Versions, pr.version) || id.ID == 0 && pr.command != id.Program {
			id.Program = pr.command
			id = id.withVersion(pr.version)
			settled = now.Add(runningSettle)
		} else if !settled.IsZero() && now.After(settled) {
			return id
		}
		time.Sleep(2 * time.Millisecond)
	}
	return id
}

// StopLeft stops what is left of a run whose Ansible, identified by id, a
// mangest that is no longer running started: Ansible, if it still runs,
// and what it started. It works as Stop does, with the process table in
// place of Wait: it interrupts Ansible's process group, kills Ansible and
// what descends from it if Ansible has not exited after grace, and then
// kills whatever Ansible started that is still running. It reports whether
// it found any such process, and returns an error when it could not read
// the process table or some of them are still running. It returns id with
// what it found added: given to StopLeft again, that finds those still
// running, and what they started, even once the processes that started
// them have exited.
//
// It finds them by the tracker's rules, starting from id alone. A process
// is Ansible, or one id's Found names, only while the table shows it with
// the same pid and exact start time, and on macOS unique id: a pid now
// given to another process stops nothing, nor does anything that process
// started. Those start times and ids count from the system's start that
// id.Boot names; once the system has started again nothing of the run can
// be running, and StopLeft stops nothing.
//
// What it cannot find is what lost its parent before any reading saw it,
// other than by Ansible's own exit on macOS: there, a process whose parent
// exited is still found by its parent's unique id and version when that
// parent was Ansible, or a process a reading found.
func StopLeft(id Identity, grace time.Duration) (Identity, bool, error) {
	return stopLeft(id, grace, syscall.Kill)
}

func stopLeft(id Identity, grace time.Duration, kill killFunc) (Identity, bool, error) {
	if !exactStart {
		return id, false, errors.ErrUnsupported
	}
	if err := id.check(); err != nil {
		return id, false, fmt.Errorf("stop what ansible-playbook left: %w", err)
	}
	boot, err := bootID()
	if err != nil {
		return id, false, fmt.Errorf("stop what ansible-playbook left: %w", err)
	}
	if boot != id.Boot {
		// Every process of the run ended when the system did.
		return id, false, nil
	}
	t := leftTracker(id)
	t.kill = kill
	root := proc{pid: id.Pid, pgid: id.Pgid, started: id.Started, command: id.Program, id: id.ID}
	cur, alive, err := t.readLeft(root)
	if err != nil {
		return id, false, fmt.Errorf("stop what ansible-playbook left: %w", err)
	}
	if len(t.known) == 0 && len(t.unread) == 0 {
		return t.record(id), false, nil
	}
	var errs []error
	if alive && cur.pgid == cur.pid && killable(cur) {
		// Its group is Ansible's while Ansible runs, as it was a moment
		// ago, and leads it.
		errs = append(errs, signalGroupWith(t.kill, cur.pgid, syscall.SIGINT))
	}
	deadline := time.Now().Add(grace)
	for alive && time.Now().Before(deadline) {
		time.Sleep(watchEvery)
		// A failed reading only loses what a later one may still find;
		// killLeft reports a table it cannot read.
		if _, a, err := t.readLeft(root); err == nil {
			alive = a
		}
	}
	if alive {
		if _, _, err := t.readLeft(root); err != nil {
			errs = append(errs, err)
		} else {
			errs = append(errs, t.killNow(t.known))
		}
	}
	errs = append(errs, t.killLeft())
	if err := errors.Join(errs...); err != nil {
		return t.record(id), true, fmt.Errorf("stop what ansible-playbook left: %w", err)
	}
	return t.record(id), true, nil
}

// leftTracker returns a tracker that starts from what id names: Ansible,
// the processes an earlier StopLeft found still running, and the unique
// ids and versions of every process of Ansible's that was seen. The
// caller checks that id was read since the system last started, as each
// of them may name another process after that.
func leftTracker(id Identity) *tracker {
	t := newTracker(id.Pid)
	for _, v := range append([]uint64{id.ID}, id.IDs...) {
		if v != 0 {
			t.ids[v] = true
		}
	}
	for _, v := range id.Versions {
		if v != 0 {
			t.versions[v] = true
		}
	}
	for _, f := range id.Found {
		t.known = append(t.known, proc{pid: f.Pid, pgid: f.Pgid, started: f.Started, command: f.Program, id: f.ID})
	}
	return t
}

// record returns id with what t found: the processes of Ansible's the last
// reading found still running, or could not read, and every unique id and
// version seen.
func (t *tracker) record(id Identity) Identity {
	id.Found = nil
	for _, p := range slices.Concat(t.known, t.unread) {
		id.Found = append(id.Found, Process{Pid: p.pid, Pgid: p.pgid, Started: p.started, Program: p.command, ID: p.id})
	}
	delete(t.ids, id.ID)
	id.IDs = slices.Sorted(maps.Keys(t.ids))
	id.Versions = slices.Sorted(maps.Keys(t.versions))
	return id
}

// readLeft reads the process table and updates t from it, with Ansible
// counted as running only while the table shows root as the same process.
// It returns Ansible as the table shows it. It fails when root cannot be
// read: whether Ansible still runs is not known then. A process t found
// that cannot be read is kept in t.unread, for killLeft to report.
func (t *tracker) readLeft(root proc) (proc, bool, error) {
	table, err := t.checkedTable(root)
	if err != nil && !isUnreadable(err) {
		return proc{}, false, err
	}
	cur, alive := findRoot(table, root)
	t.update(table, alive)
	t.keepUnread(err)
	if i := slices.IndexFunc(t.unread, root.same); i >= 0 {
		t.unread = slices.Delete(t.unread, i, i+1)
		return cur, alive, err
	}
	return cur, alive, nil
}

// findRoot returns the process of table that is root, read earlier, if
// there is one.
func findRoot(table []proc, root proc) (proc, bool) {
	for _, p := range table {
		if p.same(root) {
			return p, true
		}
	}
	return proc{}, false
}
