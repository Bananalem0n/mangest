package runs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"

	"mangest/internal/ansible"
)

// cancelledMessage is the message of a run someone cancelled.
const cancelledMessage = "The run was cancelled, so mangest stopped Ansible before the playbook finished. The run's output shows how far it got: a server may have been partly changed."

// timedOutMessage is the message of a run that ran past its time limit.
const timedOutMessage = "The run took longer than its time limit of %d seconds, so mangest stopped it, and a server may have been partly changed. Check the run's output, and if the playbook needs more time, start it again with a longer time limit."

// stoppedOutcome is how a run ends that mangest stopped for reason. Each
// server's result is still what Ansible's summary said, if it said
// anything; a server it had not named yet is stopped, not not_targeted
// (docs/api-slice-2.md, "Run object").
func stoppedOutcome(oc outcome, reason string, timeoutSeconds int) outcome {
	for i := range oc.Results {
		if oc.Results[i].Status == ResultNotTargeted {
			oc.Results[i].Status = ResultStopped
		}
	}
	switch reason {
	case ReasonCancelled:
		oc.Status, oc.Reason, oc.Message = StatusCancelled, ReasonCancelled, cancelledMessage
	case ReasonTimedOut:
		oc.Status, oc.Reason, oc.Message = StatusTimedOut, ReasonTimedOut, fmt.Sprintf(timedOutMessage, timeoutSeconds)
	default:
		oc.Status, oc.Reason, oc.Message = StatusFailed, ReasonRestarted, RestartedMessage
	}
	return oc
}

// Cancel asks a running run to stop, and returns the run as recorded,
// still running. Its Ansible is interrupted, then killed with everything
// it started if it has not stopped within a few seconds, and the run ends
// cancelled; a run cancelled while it is prepared ends cancelled without
// starting Ansible. Cancel returns ErrNotFound for no such run, and
// ErrNotRunning, once the run is recorded as ended, for a run that has
// ended or will end otherwise: its Ansible has exited, or its time limit
// or mangest's shutdown stopped it first. On a run an earlier mangest left
// running whose processes could not be stopped (StuckRuns), Cancel tries
// again at once and returns the run as that leaves it: failed with reason
// restarted, or still running.
// AskToStop requests cancellation on active runs only. It never waits or reads
// the database; returned IDs are the requests accepted by active handles.
func (s *Service) AskToStop(ids []int64) []int64 {
	asked := make([]int64, 0, len(ids))
	for _, id := range ids {
		s.mu.Lock()
		a := s.active[id]
		s.mu.Unlock()
		if a == nil {
			continue
		}
		if _, ok := a.requestStop(ReasonCancelled, true); ok {
			asked = append(asked, id)
		}
	}
	return asked
}

func (s *Service) Cancel(ctx context.Context, id int64) (Run, error) {
	s.mu.Lock()
	a := s.active[id]
	s.mu.Unlock()
	if a == nil {
		run, err := s.Get(ctx, id)
		if err != nil {
			return Run{}, err
		}
		if run.Status != StatusRunning {
			return Run{}, ErrNotRunning
		}
		if s.isStuck(id) {
			// Left running by an earlier mangest, whose processes could
			// not be stopped so far: try again now. The run is returned
			// as the try leaves it, ended as failed with reason
			// restarted or still running, and is tried again later.
			if _, err := s.tryLeft(ctx, id); err != nil {
				return Run{}, err
			}
			return s.Get(ctx, id)
		}
		// Recorded running but not started by this Service: Recover has
		// not run, or the record was written by another mangest. There
		// is no Ansible here to stop.
		return Run{}, fmt.Errorf("runs: cancel run %d: it was not started by this mangest", id)
	}
	if owner, ok := a.requestStop(ReasonCancelled); !ok || owner != ReasonCancelled {
		// The run ends some other way. Answer once it is recorded, so
		// the answer and the record agree.
		select {
		case <-a.done:
		case <-ctx.Done():
			return Run{}, context.Cause(ctx)
		}
		return Run{}, ErrNotRunning
	}
	run, err := s.Get(ctx, id)
	if err != nil {
		return Run{}, err
	}
	return run, nil
}

// Shutdown stops every run this Service started and waits for each to be
// recorded as ended, failed with reason restarted, or for ctx to end.
// Each run's Ansible is stopped as Cancel stops it. No run starts after
// Shutdown is called, and stuck runs are no longer tried again.
func (s *Service) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.stopping = true
	list := make([]*active, 0, len(s.active))
	for _, a := range s.active {
		list = append(list, a)
	}
	retryDone := s.retryDone
	s.mu.Unlock()
	s.stopQuit()
	for _, a := range list {
		a.requestStop(ReasonRestarted)
	}
	var errs []error
	for _, a := range list {
		select {
		case <-a.done:
			errs = append(errs, a.err)
		case <-ctx.Done():
			return fmt.Errorf("runs: stop running runs: %w", context.Cause(ctx))
		}
	}
	if retryDone != nil {
		select {
		case <-retryDone:
		case <-ctx.Done():
			return fmt.Errorf("runs: stop trying stuck runs again: %w", context.Cause(ctx))
		}
	}
	return errors.Join(errs...)
}

// Recover ends every run recorded as running that this Service did not
// start: mangest stopped while it ran, so nothing is following it any
// more. It first stops what the run's Ansible left running, then ends the
// run as failed with reason restarted, and its servers are free again. A
// run whose processes it cannot stop stays running, with its servers
// busy, is listed by StuckRuns, and is tried again every 30 seconds until
// Shutdown. Call Recover once at start, before the API serves requests.
// It returns the ids of the runs it ended.
func (s *Service) Recover(ctx context.Context) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM runs WHERE status = ? ORDER BY id`, StatusRunning)
	if err != nil {
		return nil, fmt.Errorf("runs: find runs left running: %w", err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, fmt.Errorf("runs: find runs left running: %w", err)
		}
		ids = append(ids, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, fmt.Errorf("runs: find runs left running: %w", err)
	}
	var ended []int64
	for _, id := range ids {
		s.mu.Lock()
		mine := s.active[id] != nil
		s.mu.Unlock()
		if mine {
			continue
		}
		ok, err := s.tryLeft(ctx, id)
		if err != nil {
			return ended, fmt.Errorf("runs: end run %d left running: %w", id, err)
		}
		if ok {
			ended = append(ended, id)
		}
	}
	s.startRetrying()
	return ended, nil
}

// endLeft ends run, left running by an earlier mangest, as failed with
// reason restarted, once nothing of its Ansible is left running. A server
// Ansible's summary named keeps its result; the others are stopped.
func (s *Service) endLeft(ctx context.Context, run Run) error {
	id := run.ID
	oc := outcome{Status: StatusFailed, Reason: ReasonRestarted, Message: RestartedMessage,
		Results: make([]Result, len(run.ServerIDs))}
	named := s.summaryAfterRestart(ctx, run)
	for i := range oc.Results {
		if c, ok := named[i]; ok {
			oc.Results[i].Status, oc.Results[i].Counts = resultStatus(c), c
		} else {
			oc.Results[i].Status = ResultStopped
		}
	}
	notes := run.Notes
	var ranForReal []string
	// A dry run an older mangest started carries olderDryRunNote, read
	// from the note it stored at the start. Its log has no markers, so
	// it cannot say which tasks ran for real.
	if run.DryRun && !slices.Contains(notes, olderDryRunNote) {
		var dry []string
		dry, ranForReal = s.dryRunAfterRestart(id)
		notes = append(dry, notes...)
	}
	if err := removeTree(filepath.Join(s.Dir(id), "src")); err != nil {
		notes = append(notes, srcLeftNote)
	}
	// Nothing of the run's Ansible runs any more, so nothing needs its
	// secrets, and only an abrupt stop leaves them.
	notes = s.dropSecrets(id, notes)
	return s.end(ctx, id, oc, nil, notes, ranForReal)
}

// unreadAfterRestartNote is noted on a dry run left running when mangest
// cannot read all that would say what it did.
const unreadAfterRestartNote = "mangest cannot tell whether every task of this dry run ran in dry-run mode: when it restarted, it could not read all of the run's output or of its copy of the repository. Check the run's output before you rely on this dry run."

// dryRunAfterRestart returns the dry-run notes and the tasks that ran for
// real of a dry run left running, read from what its folder still holds.
// A task cut off before its banner was written is not in its log. The run
// is ended whatever cannot be read, with a note that says so.
func (s *Service) dryRunAfterRestart(id int64) (notes, ranForReal []string) {
	ranForReal, logErr := s.realTasksInLog(id)
	untrusted, scanErr := ansible.UntrustedCheckMode(filepath.Join(s.Dir(id), "src"))
	notes = dryRunNotes(ranForReal, untrusted)
	if logErr != nil && len(ranForReal) == 0 {
		// Not known: the part of the log that could not be read may
		// name a task that ran for real.
		notes = notes[1:]
	}
	if logErr != nil || scanErr != nil {
		notes = append(notes, unreadAfterRestartNote)
	}
	return notes, ranForReal
}

// realTasksInLog reads the tasks that ran for real from the output.log of
// a dry run that no Service follows. A run with no log has none. On an
// error it returns what it read before it.
func (s *Service) realTasksInLog(id int64) ([]string, error) {
	var tasks ansible.RealTasks
	dir, err := s.openRunDir(id)
	if errors.Is(err, errMissing) {
		return tasks.Names(), nil
	}
	if err != nil {
		return tasks.Names(), fmt.Errorf("read the output of run %d: %w", id, err)
	}
	defer dir.Close()
	f, info, err := openNoFollow(dir, "output.log", false)
	if errors.Is(err, errMissing) {
		return tasks.Names(), nil
	}
	if err != nil {
		return tasks.Names(), fmt.Errorf("read the output of run %d: %w", id, err)
	}
	defer f.Close()
	if err := readLines(io.LimitReader(f, info.Size()), tasks.Line); err != nil {
		return tasks.Names(), fmt.Errorf("read the output of run %d: %w", id, err)
	}
	return tasks.Names(), nil
}
