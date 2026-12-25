package runs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"mangest/internal/audit"
	"mangest/internal/sandbox"
	"mangest/internal/servers"
)

// errStopRequested means the run was asked to stop before its Ansible
// started.
var errStopRequested = errors.New("the run was asked to stop before Ansible started")

type runningProcess interface {
	Wait() (int, error)
	Stop(time.Duration) (bool, error)
}

// guard stops the run's Ansible when the run is asked to stop or runs past
// limit. It returns once Ansible has exited by itself, or has been stopped
// with what it started.
func guard(a *active, p runningProcess, limit time.Duration) error {
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-a.exited:
		return nil
	case <-timer.C:
		if _, ok := a.requestStop(ReasonTimedOut); !ok {
			return nil
		}
	case <-a.stopRequested:
	}
	_, err := p.Stop(stopGrace)
	return err
}

// follow waits for Ansible to end, deletes the run's copy of the
// repository, and records how the run ended.
func (s *Service) follow(id int64, c checked, p runningProcess, out *output, src string, notes []string, a *active) error {
	code, waitErr := p.Wait()
	if errors.Is(waitErr, sandbox.ErrTimeout) {
		a.requestStop(ReasonTimedOut)
	}
	reason := a.markEnding()
	close(a.exited)
	// A stopped run ends once what Ansible started is stopped too.
	<-a.guarded
	// Removed before the run is recorded as ended, so a run that is still
	// recorded as running after a crash has the file only while its
	// Ansible may run.
	if errors.Is(waitErr, sandbox.ErrUnconfirmed) {
		err := errors.Join(waitErr, out.close())
		s.setStuck(id, err, nil)
		return err
	}
	forgetErr := s.forgetAnsible(id)
	if c.unit {
		forgetErr = errors.Join(forgetErr, s.cleanUnit(id))
	}
	hosts, _ := out.recap.Hosts()
	// What Ansible said it could not match is what the playbook asked for,
	// templates filled in and imported plays included. The scan's hosts
	// values stand in when it said nothing. A template may have been
	// filled in with a secret.
	patterns := out.hideText(out.recap.Unmatched())
	if len(patterns) == 0 {
		patterns = c.PlaybookHosts
	}
	oc := decide(chosenOf(c.Servers), hosts, code, patterns)
	if errors.Is(waitErr, sandbox.ErrMemory) {
		oc.Status, oc.Reason, oc.Message = StatusFailed, ReasonAnsibleError, "The run exceeded its memory limit. Reduce its workload before trying again."
	}
	if reason != "" {
		oc = stoppedOutcome(oc, reason, c.TimeoutSeconds)
		if reason == ReasonCancelled && a.emergencyStopNote() {
			notes = append(notes, "Stopped by the project's emergency stop.")
		}
	}
	if err := out.close(); err != nil {
		notes = append(notes, "mangest could not write all of Ansible's output to the run's log, so the output shown may be incomplete. Check the free space in mangest's data folder.")
	}
	if err := removeTree(src); err != nil {
		notes = append(notes, srcLeftNote)
	}
	notes = s.dropSecrets(id, notes)
	var ranForReal []string
	if c.DryRun {
		ranForReal = out.hideText(out.tasks.Names())
		notes = append(dryRunNotes(ranForReal, a.untrusted), notes...)
	}
	var exitCode *int
	if code >= 0 {
		exitCode = &code
	}
	endErr := s.commitEnd(context.Background(), id, oc, exitCode, notes, ranForReal)
	var ingestErr, changeErr error
	if endErr == nil {
		ingestErr = s.ingestFindings(context.Background(), id, out.values, true)
		changeErr = s.notifyStandardChanged(context.Background(), id)
		s.notifyFinished(id)
	}
	err := errors.Join(waitErr, a.guardErr, forgetErr, out.summaryErr, endErr, ingestErr, changeErr)
	s.seeRefusedKeys(c, out.keyRefused)
	return err
}

// seeRefusedKeys hands the run's servers that ssh refused over their host
// key to Config.SeeHostKeys, as the person who started the run. A scan that
// fails changes nothing and is not the run's failure.
func (s *Service) seeRefusedKeys(c checked, refused map[string]bool) {
	if s.seeHostKeys == nil || len(refused) == 0 {
		return
	}
	var ids []int64
	for _, srv := range c.Servers {
		if refused[srv.Name] && srv.Connection == servers.ConnectionSSH {
			ids = append(ids, srv.ID)
		}
	}
	if len(ids) == 0 {
		return
	}
	name := c.StartedBy
	if name == "" {
		name = DefaultStartedBy
	}
	ctx := audit.WithActor(context.Background(), audit.Actor{UserID: c.StartedByUserID, Name: name})
	_ = s.seeHostKeys(ctx, c.ProjectID, ids, "run")
}

// end records how a run ended, ingests any structured findings without failing
// the run's end, and notifies onFinished. ranForReal is nil for a run that is
// not a dry run.
func (s *Service) end(ctx context.Context, id int64, oc outcome, exitCode *int, notes, ranForReal []string) error {
	if err := s.commitEnd(ctx, id, oc, exitCode, notes, ranForReal); err != nil {
		return err
	}
	// The run's secret values are gone here, so no findings file is read;
	// this only records that an incomplete run's findings were not taken.
	_ = s.ingestFindings(ctx, id, nil, false)
	s.notifyFinished(id)
	return nil
}

func (s *Service) commitEnd(ctx context.Context, id int64, oc outcome, exitCode *int, notes, ranForReal []string) (err error) {
	var reason any
	if oc.Reason != "" {
		reason = oc.Reason
	}
	notesJSON, _ := json.Marshal(notes)
	ranJSON, _ := json.Marshal(append([]string{}, ranForReal...))
	now := s.now().UTC().Truncate(time.Second)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("end run %d: %w", id, err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, rollback(tx))
		}
	}()
	res, err := tx.ExecContext(ctx, `UPDATE runs SET status = ?, reason = ?, message = ?, notes_json = ?,
		finished_at = ?, exit_code = ?, ran_for_real_json = ? WHERE id = ? AND status = ?`,
		oc.Status, reason, oc.Message, string(notesJSON), now.Format(time.RFC3339), exitCode, string(ranJSON),
		id, StatusRunning)
	if err != nil {
		return fmt.Errorf("end run %d: %w", id, err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errors.Join(fmt.Errorf("end run %d: it is no longer running", id), err)
	}
	for i, r := range oc.Results {
		c := r.Counts
		if _, err = tx.ExecContext(ctx, `UPDATE run_servers SET status = ?, ok = ?, changed = ?,
			unreachable = ?, failed = ?, skipped = ?, rescued = ?, ignored = ?
			WHERE run_id = ? AND position = ?`,
			r.Status, c.OK, c.Changed, c.Unreachable, c.Failed, c.Skipped, c.Rescued, c.Ignored, id, i); err != nil {
			return fmt.Errorf("end run %d: %w", id, err)
		}
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("end run %d: %w", id, err)
	}
	return nil
}

func (s *Service) notifyFinished(id int64) {
	s.mu.Lock()
	fn := s.onFinished
	s.mu.Unlock()
	if fn != nil {
		fn(id)
	}
}

// SetOnFinished registers a callback invoked whenever a run finishes.
func (s *Service) SetOnFinished(fn func(runID int64)) {
	s.mu.Lock()
	s.onFinished = fn
	s.mu.Unlock()
}

func chosenOf(list []servers.Server) []chosen {
	out := make([]chosen, len(list))
	for i, s := range list {
		out[i] = chosen{ID: s.ID, Name: s.Name, Groups: s.Groups}
	}
	return out
}
