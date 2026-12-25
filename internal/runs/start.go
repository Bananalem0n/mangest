package runs

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"mangest/internal/ansible"
	"mangest/internal/servers"
)

// Start records a run and starts Ansible for it, and returns the run as
// recorded, running. The run goes on after Start returns and after ctx
// ends; Wait waits for its end. A run asked to stop before its Ansible
// started is returned as it is then, ended as asked, with no error.
//
// Errors before the run is recorded leave nothing behind: ErrInvalidRequest,
// *BusyError, *servers.UntrustedError, ErrRepositoryDeleted, ErrServerDeleted,
// ansible.ErrPlaybookNotInstalled, or a failure to build the inventory or
// reach the database. When the run is recorded but cannot be prepared or
// started, it is ended as failed with reason ansible_error, and Start
// returns that run with the error.
func (s *Service) Start(ctx context.Context, req Request) (Run, error) {
	c, err := req.check()
	if err != nil {
		return Run{}, err
	}
	// docs/api.md checks the servers before it starts Ansible, so a busy
	// server is reported even when Ansible is missing. record checks
	// again, for a run started meanwhile.
	if b, err := busy(ctx, s.db, c.Servers); err != nil {
		return Run{}, err
	} else if len(b) > 0 {
		return Run{}, &BusyError{Servers: b}
	}
	// No run reaches a server by ssh whose host key an admin has not
	// confirmed for its present address and port (ruling D13).
	if err := servers.HostKeyError(c.Servers); err != nil {
		return Run{}, err
	}
	// Every way a run starts comes through here, before any process that
	// runs Ansible or reads the repository. A refused run is recorded and
	// ended below like any run that could not be prepared.
	isolationErr := s.checkIsolation(&c)
	var versions ansible.Versions
	if isolationErr == nil && !c.unit {
		if versions, err = ansible.PlaybookVersions(ctx, s.runsDir); err != nil {
			return Run{}, err
		}
	}
	version := versions.Core
	c.versions = versions
	hosts := make([]ansible.Host, len(c.Servers))
	ssh := false
	for i, srv := range c.Servers {
		hosts[i] = srv.AnsibleHost()
		ssh = ssh || srv.Connection == servers.ConnectionSSH
	}
	// Servers from a followed file are read from that file instead
	// (launch).
	var inventory []byte
	// launch builds a unit SSH inventory once the run ID names its credentials.
	if c.File == nil && isolationErr == nil && !(c.unit && ssh) {
		buildInventory := ansible.Inventory
		if c.unit {
			buildInventory = ansible.UnitInventory
		}
		if inventory, err = buildInventory(hosts); err != nil {
			return Run{}, fmt.Errorf("runs: inventory: %w", err)
		}
	}
	// A dry run's notes on what it did are written when it ends, once
	// that is known (dryRunNotes).
	notes := []string{}
	if c.UsedLastCommit {
		notes = append(notes, fmt.Sprintf(usedLastCommitNote, c.Commit))
	}
	a := newActive()
	id, err := s.record(ctx, c, version, notes, a)
	if err != nil {
		return Run{}, err
	}

	// The run as recorded, read before Ansible starts: Ansible can end, and
	// the run with it, before Start returns.
	started, err := s.Get(ctx, id)
	if err == nil {
		err = isolationErr
	}
	if err == nil {
		err = s.launch(ctx, id, c, inventory, ssh, notes, a)
	}
	if err != nil {
		oc := decide(chosenOf(c.Servers), nil, -1, nil)
		oc.Message = "mangest could not prepare or start this run on this machine, so nothing ran. Check that mangest's data folder can be written to and that Ansible is installed, then start the run again."
		var pe *prepareError
		if errors.As(err, &pe) {
			oc.Message = pe.message
		}
		var ie *isolationError
		if errors.As(err, &ie) {
			// ponytail: reason stays ansible_error, as for every run that
			// could not be prepared. A reason of its own needs the runs
			// table rebuilt (its CHECK lists the reasons); do that when a
			// caller has to tell this refusal apart without the message.
			oc.Message = IsolationUnavailableMessage
		}
		var re *RefusedError
		if errors.As(err, &re) {
			oc.Message = re.Message
			if re.Cancel {
				oc.Status, oc.Reason = StatusCancelled, ReasonCancelled
				for i := range oc.Results {
					if oc.Results[i].Status == ResultNotTargeted {
						oc.Results[i].Status = ResultStopped
					}
				}
			}
		}
		// A run asked to stop before its end was decided ends as asked,
		// whatever went wrong meanwhile: the one who asked was told it
		// would. Stopping it may itself be what ended its preparation.
		if reason := a.markEnding(); reason != "" {
			oc = stoppedOutcome(oc, reason, c.TimeoutSeconds)
			err = nil
		}
		if !c.unit && isolationErr == nil {
			if rerr := removeTree(filepath.Join(s.Dir(id), "src")); rerr != nil {
				notes = append(notes, srcLeftNote)
			}
			notes = s.dropSecrets(id, notes)
		}
		// No task ran, so none ran for real.
		if c.DryRun {
			notes = append(dryRunNotes(nil, a.untrusted), notes...)
		}
		// The run is never left running: if this fails too, mangest's
		// next start ends it.
		endErr := s.end(context.WithoutCancel(ctx), id, oc, nil, notes, nil)
		s.mu.Lock()
		delete(s.active, id)
		s.mu.Unlock()
		close(a.done)
		run, gerr := s.Get(context.WithoutCancel(ctx), id)
		if err != nil {
			err = fmt.Errorf("runs: start run %d: %w", id, err)
		}
		if err == nil && endErr == nil && gerr == nil {
			// Stopped before Ansible started: the run as it is now,
			// ended as asked (docs/api-slice-2.md, "Start a run").
			return run, nil
		}
		return run, errors.Join(err, endErr, gerr)
	}
	if s.launched != nil {
		s.launched(id)
	}
	return started, nil
}

// prepareError is a reason a run could not be prepared that the person who
// started it can fix. Its message is the run's.
type prepareError struct {
	message string
}

func (e *prepareError) Error() string { return e.message }

// srcLeftNote is noted on a run whose copy of the repository could not be
// deleted when it ended.
const srcLeftNote = "mangest could not delete this run's copy of the repository's files when it ended. They are in the src folder of the run's folder, and can be deleted by hand."

// secretsLeftNote is noted on a run whose decrypted secrets could not be
// deleted when it ended.
const secretsLeftNote = "mangest could not delete decrypted run secrets when the run ended. Cleanup failed; inspect this run before deleting its files by hand."

// dropSecrets deletes the secrets decrypted for run id, and returns notes
// with secretsLeftNote added if they could not be deleted. Every way a run
// ends calls it: follow, a start that failed, and endLeft for a run an
// earlier mangest left running.
func (s *Service) dropSecrets(id int64, notes []string) []string {
	if err := removeTree(filepath.Join(s.Dir(id), ".secrets")); err != nil {
		return append(notes, secretsLeftNote)
	}
	return notes
}

// usedLastCommitNote is noted on a run that started without a sync, on
// the commit mangest already had.
const usedLastCommitNote = "mangest could not sync the repository before this run, so the run used the last commit mangest had, %.12s."
