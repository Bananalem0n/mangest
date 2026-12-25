package runs

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"

	"mangest/internal/ansible"
)

// A run is in active from before it is recorded as running until after it
// is recorded as ended, so a watcher that reads it as running finds it
// there (see Watch).
type active struct {
	done chan struct{}
	// err is set before done is closed: what went wrong at the run's end,
	// if anything.
	err error
	// logged is set once output.log is created for this run. Until then a
	// file under that name is not this run's: it may be left from a
	// database that was replaced.
	logged atomic.Bool
	// grew is notified when output.log is created and each time it grows.
	grew signal

	// stopMu guards stopReason and ending.
	stopMu sync.Mutex
	// stopReason is why the run was asked to stop, "" until it is:
	// ReasonCancelled, ReasonTimedOut or ReasonRestarted.
	stopReason string
	// emergencyStop records the origin atomically with stopReason.
	emergencyStop bool
	// ending is set once the run's end is decided. The run ends as it
	// was decided then, and can no longer be asked to stop.
	ending bool
	// stopRequested is closed when stopReason is set.
	stopRequested chan struct{}
	// exited is closed once Ansible has exited, and guarded once the run's
	// guard has done stopping it, if it had to.
	exited, guarded chan struct{}
	// guardErr is set before guarded is closed.
	guardErr error

	// untrusted lists, for a dry run, the places in the run's copy of the
	// repository whose check_mode Ansible can misreport. launch sets it
	// before Ansible starts, and only the run's end reads it.
	untrusted []string
}

func newActive() *active {
	return &active{done: make(chan struct{}), stopRequested: make(chan struct{}),
		exited: make(chan struct{}), guarded: make(chan struct{})}
}

// requestStop asks the run to stop for reason. A run asked twice keeps the
// first reason, which it returns as owner. ok is false when the run's end
// is already decided: Ansible has exited, or its start failed.
func (a *active) requestStop(reason string, emergency ...bool) (owner string, ok bool) {
	a.stopMu.Lock()
	defer a.stopMu.Unlock()
	if a.ending {
		return a.stopReason, false
	}
	if a.stopReason == "" {
		a.stopReason = reason
		a.emergencyStop = len(emergency) != 0 && emergency[0]
		close(a.stopRequested)
	}
	return a.stopReason, true
}

func (a *active) emergencyStopNote() bool {
	a.stopMu.Lock()
	defer a.stopMu.Unlock()
	return a.emergencyStop
}

// release lets the run's held Ansible run (ansible.Playbook.Release),
// unless the run has been asked to stop: it then returns errStopRequested,
// and the caller aborts the held process. Deciding under stopMu leaves no
// moment where a stop is accepted that neither this nor the run's guard,
// which starts after it, acts on. A process that is not held already runs
// Ansible, so it is the guard's to stop.
func (a *active) release(p *ansible.Playbook) error {
	a.stopMu.Lock()
	defer a.stopMu.Unlock()
	if a.stopReason != "" && p.Held() {
		return errStopRequested
	}
	return p.Release()
}

// markEnding records that the run's end is decided: Ansible has exited,
// or the run could not start. It returns why the run was asked to stop,
// if it was. Once it is called, the run can no longer be asked to stop.
func (a *active) markEnding() string {
	a.stopMu.Lock()
	defer a.stopMu.Unlock()
	a.ending = true
	return a.stopReason
}

// signal lets any number of watchers wait for the next change, and never
// makes the one who changes something wait for them.
type signal struct {
	mu sync.Mutex
	ch chan struct{}
}

// wait returns a channel that is closed at the next notify.
func (g *signal) wait() <-chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ch == nil {
		g.ch = make(chan struct{})
	}
	return g.ch
}

func (g *signal) notify() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ch != nil {
		close(g.ch)
		g.ch = nil
	}
}

// Wait waits for a run this Service started to end, or for ctx to end,
// and returns the run. For a run that already ended, or that another
// mangest started, it returns the run as recorded. The error also reports
// anything that went wrong while the run was being ended.
func (s *Service) Wait(ctx context.Context, id int64) (Run, error) {
	s.mu.Lock()
	a := s.active[id]
	s.mu.Unlock()
	var endErr error
	if a != nil {
		select {
		case <-a.done:
			endErr = a.err
		case <-ctx.Done():
			return Run{}, context.Cause(ctx)
		}
	}
	run, err := s.Get(ctx, id)
	return run, errors.Join(endErr, err)
}
