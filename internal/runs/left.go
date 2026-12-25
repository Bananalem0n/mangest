package runs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"time"

	"mangest/internal/ansible"
)

// ansibleFile is the file in a run's folder that identifies the run's
// Ansible while it runs (ansible.Identity), so that a mangest started
// after this one stopped abruptly can stop what the run left running.
// Ansible runs only once it is written (launch), and it is removed only
// once nothing of Ansible's is left running.
const ansibleFile = "ansible.json"

// ansibleFileNew is ansibleFile while it is written.
const ansibleFileNew = ansibleFile + ".new"

// maxAnsibleFile bounds what is read of ansibleFile. mangest writes a few
// hundred bytes, and a few hundred more for each process it could not
// stop; anything longer is not its.
const maxAnsibleFile = 1 << 20

// stuckRetryEvery is how often mangest tries again to stop what a run left
// running when an earlier mangest stopped, while it cannot.
const stuckRetryEvery = 30 * time.Second

// stuckRun is a run an earlier mangest left running whose processes could
// not be stopped yet.
type stuckRun struct {
	// err is what went wrong last.
	err error
	// left, when set, is the record of the run's Ansible with what the
	// last try found still running (ansible.StopLeft). The next try
	// starts from it, so a process found then is still found once the
	// process that started it has exited.
	left *ansible.Identity
	// unreadable is set once a try found the run's ansibleFile but could
	// not read it. The run's Ansible may have been running then, so a
	// file gone since tells nothing of whether it still is.
	unreadable bool
}

// noteAnsible writes what identifies the run's Ansible, held, to its
// folder, and returns it. It writes nothing, and returns no error, where
// the system gives nothing to identify a process by: there runs are
// followed as before this file was kept.
func (s *Service) noteAnsible(id int64, p *ansible.Playbook) (ansible.Identity, error) {
	ident, err := p.Identity()
	if errors.Is(err, errors.ErrUnsupported) {
		return ansible.Identity{}, nil
	}
	if err != nil {
		return ansible.Identity{}, fmt.Errorf("note run %d's Ansible: %w", id, err)
	}
	return ident, s.writeAnsible(id, ident)
}

// writeAnsible writes ident to the run's ansibleFile.
func (s *Service) writeAnsible(id int64, ident ansible.Identity) error {
	b, err := json.Marshal(ident)
	if err != nil {
		return fmt.Errorf("note run %d's Ansible: %w", id, err)
	}
	dir, err := s.openRunDir(id)
	if err != nil {
		return fmt.Errorf("note run %d's Ansible: %w", id, err)
	}
	defer dir.Close()
	// Written whole under another name first, so a mangest stopped
	// meanwhile leaves the earlier file, or none, and no half of one.
	if err := dir.WriteFile(ansibleFileNew, b, 0o600); err != nil {
		return fmt.Errorf("note run %d's Ansible: %w", id, err)
	}
	if err := dir.Rename(ansibleFileNew, ansibleFile); err != nil {
		return fmt.Errorf("note run %d's Ansible: %w", id, err)
	}
	return nil
}

// forgetAnsible removes the run's ansibleFile once nothing of its Ansible
// is left running, and what is left of one being written.
func (s *Service) forgetAnsible(id int64) error {
	dir, err := s.openRunDir(id)
	if errors.Is(err, errMissing) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("remove run %d's %s: %w", id, ansibleFile, err)
	}
	defer dir.Close()
	var errs []error
	for _, name := range []string{ansibleFile, ansibleFileNew} {
		if err := dir.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, fmt.Errorf("remove run %d's %s: %w", id, name, err))
		}
	}
	return errors.Join(errs...)
}

// readAnsible reads the run's ansibleFile. It returns errMissing when the
// run has none, or no folder. The run's playbook could write to its
// folder, so the file is read as artifacts are: never through a link, and
// only if it is a plain file of a sensible size.
func (s *Service) readAnsible(id int64) (ansible.Identity, error) {
	dir, err := s.openRunDir(id)
	if err != nil {
		return ansible.Identity{}, err
	}
	defer dir.Close()
	f, _, err := openNoFollow(dir, ansibleFile, false)
	if err != nil {
		return ansible.Identity{}, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxAnsibleFile+1))
	if err != nil {
		return ansible.Identity{}, err
	}
	if len(b) > maxAnsibleFile {
		return ansible.Identity{}, errors.New("it is too long to be mangest's")
	}
	var ident ansible.Identity
	if err := json.Unmarshal(b, &ident); err != nil {
		return ansible.Identity{}, err
	}
	return ident, nil
}

// StuckRuns lists, in order, the runs an earlier mangest left running whose
// processes this one has not been able to stop yet. Each stays running,
// with its servers busy, and is tried again every 30 seconds.
func (s *Service) StuckRuns() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make([]int64, 0, len(s.stuck))
	for id := range s.stuck {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func (s *Service) isStuck(id int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.stuck[id]
	return ok
}

// setStuck lists run id as stuck with err. left, when not nil, replaces
// the record the next try starts from.
func (s *Service) setStuck(id int64, err error, left *ansible.Identity) {
	s.updateStuck(id, func(st *stuckRun) {
		st.err = err
		if left != nil {
			st.left = left
		}
	})
}

// updateStuck lists run id as stuck, as f leaves it.
func (s *Service) updateStuck(id int64, f func(*stuckRun)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.stuck[id]
	f(&st)
	s.stuck[id] = st
}

func (s *Service) clearStuck(id int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.stuck, id)
}

// leftRecord returns the record of run id's Ansible a try starts from:
// the one the last try left, or else the run's ansibleFile. unreadable is
// set when an earlier try found that file and could not read it.
func (s *Service) leftRecord(id int64) (ident ansible.Identity, unreadable bool, err error) {
	s.mu.Lock()
	st := s.stuck[id]
	s.mu.Unlock()
	if st.left != nil {
		return *st.left, st.unreadable, nil
	}
	ident, err = s.readAnsible(id)
	return ident, st.unreadable, err
}

// tryLeft tries to end run id, which an earlier mangest left running:
// first it stops what the run's Ansible left running, then it ends the run
// as failed with reason restarted. A run whose processes cannot be stopped,
// or whose ansibleFile cannot be read, stays running and is listed in
// StuckRuns. tryLeft reports whether it ended the run; its error is about
// the record. One try runs at a time.
func (s *Service) tryLeft(ctx context.Context, id int64) (bool, error) {
	select {
	case s.leftTry <- struct{}{}:
	case <-ctx.Done():
		return false, context.Cause(ctx)
	}
	defer func() { <-s.leftTry }()
	run, err := s.Get(ctx, id)
	if err != nil {
		return false, err
	}
	if run.Status != StatusRunning {
		// Ended by an earlier try.
		s.clearStuck(id)
		return false, nil
	}
	// What is stopped is recorded, even if the one who asked has gone.
	ctx = context.WithoutCancel(ctx)
	if err := s.recoverUnit(id); err != nil {
		s.setStuck(id, err, nil)
		return false, nil
	}
	ident, unreadable, err := s.leftRecord(id)
	switch {
	case errors.Is(err, errMissing) && unreadable:
		// An earlier try found the file and could not read it, so the
		// run's Ansible may have been running then, and may still be: the
		// file's going since does not end it. The run waits for a file
		// that can be read.
		s.setStuck(id, fmt.Errorf("run %d's %s, which could not be read, has gone, and the run's Ansible may still be running", id, ansibleFile), nil)
		return false, nil
	case errors.Is(err, errMissing):
		// Ansible runs only once the file is written, so the run's
		// Ansible never ran: it was started by a mangest that kept no
		// such file, or this one stopped before the file was written
		// and Ansible ended, held, with it. (Where the system gives
		// nothing to identify a process by, no file is kept and runs
		// are ended this way too.) The run is ended as such a run always
		// was, and the half of a file that may be left goes.
		_ = s.forgetAnsible(id)
	case err != nil:
		// The file is there, so the run's Ansible may still run. It
		// cannot be found without the file, and its servers stay busy
		// rather than take a second run while it may.
		err = fmt.Errorf("read run %d's %s: %w", id, ansibleFile, err)
		s.updateStuck(id, func(st *stuckRun) { st.err, st.unreadable = err, true })
		return false, nil
	default:
		left, _, err := s.stopLeft(ident)
		if err != nil {
			// What it found is written back too, so a mangest started
			// after this one starts from it as well. If that fails, the
			// file still names the run's Ansible.
			s.setStuck(id, errors.Join(err, s.writeAnsible(id, left)), &left)
			return false, nil
		}
		// Nothing of it is left, so a failure to remove the file loses
		// nothing: a run that has ended is not tried again.
		_ = s.forgetAnsible(id)
	}
	if err := s.endLeft(ctx, run); err != nil {
		s.setStuck(id, err, nil)
		return false, err
	}
	s.clearStuck(id)
	return true, nil
}

// retryStuck tries the stuck runs again every s.retryEvery, until none is
// left or Shutdown is called.
func (s *Service) retryStuck(done chan<- struct{}) {
	defer s.wg.Done()
	defer close(done)
	ticker := time.NewTicker(s.retryEvery)
	defer ticker.Stop()
	for {
		select {
		case <-s.quit.Done():
			return
		case <-ticker.C:
		}
		for _, id := range s.StuckRuns() {
			// A run that is still stuck stays listed, which is what
			// health reports, and is tried again at the next tick.
			_, _ = s.tryLeft(s.quit, id)
		}
		s.mu.Lock()
		if len(s.stuck) == 0 {
			s.retryDone = nil
			s.mu.Unlock()
			return
		}
		s.mu.Unlock()
	}
}

// startRetrying starts retryStuck unless it runs, no run is stuck, or
// Shutdown has been called.
func (s *Service) startRetrying() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.retryDone != nil || len(s.stuck) == 0 || s.stopping {
		return
	}
	done := make(chan struct{})
	s.retryDone = done
	s.wg.Add(1)
	go s.retryStuck(done)
}
