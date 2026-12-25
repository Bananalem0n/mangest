package runs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"mangest/internal/ansible"
	"mangest/internal/sandbox"
	"mangest/internal/servers"
)

func (s *Service) launchUnit(ctx context.Context, id int64, c checked, call ansible.PlaybookCall, out *output, notes []string, a *active) (err error) {
	spec := sandbox.Spec{Playbook: call.Playbook, Config: call.Config != "", Tags: call.Tags, SkipTags: call.SkipTags, Check: call.Check, Diff: call.Diff, SSH: call.SSH}
	if c.File != nil {
		// unitFile wrote the file's limit, overlay, settings and vault
		// password in ro.
		spec.File = filepath.ToSlash(c.filePath)
	}
	dir := s.Dir(id)
	for _, srv := range c.Servers {
		if srv.Connection == servers.ConnectionLocal {
			if err := rejectLocalBecome(filepath.Join(dir, "src"), call.Playbook); err != nil {
				return errors.Join(err, out.close())
			}
			break
		}
	}
	unit, err := s.prepareUnit(ctx, id, c, &spec, out)
	if err != nil {
		return errors.Join(err, out.close())
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, unit.Close(), out.close())
		}
	}()
	select {
	case <-a.stopRequested:
		return errStopRequested
	default:
	}
	if err = s.systemd.Ready(ctx, id); err != nil {
		return &isolationError{reason: err.Error()}
	}
	select {
	case <-a.stopRequested:
		return errStopRequested
	default:
	}
	if err = s.authorizeLaunch(context.WithoutCancel(ctx), id, c); err != nil {
		return err
	}
	if err = s.recordExecution(context.WithoutCancel(ctx), id, c, spec.Call()); err != nil {
		return err
	}
	// As with the direct release gate, a stop that won before handoff
	// prevents dispatch. After handoff the guard owns cancellation.
	a.stopMu.Lock()
	defer a.stopMu.Unlock()
	if a.stopReason != "" {
		return errStopRequested
	}
	unit.OnObservation(func(o sandbox.Observation) error {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		return s.recordUnitObservation(ctx, id, o)
	})
	s.wg.Add(2)
	go func() {
		defer s.wg.Done()
		defer close(a.guarded)
		a.guardErr = guard(a, unit, time.Duration(c.TimeoutSeconds)*time.Second)
	}()
	go func() {
		defer s.wg.Done()
		a.err = s.follow(id, c, unit, out, filepath.Join(dir, "src"), notes, a)
		s.mu.Lock()
		delete(s.active, id)
		s.mu.Unlock()
		close(a.done)
		if errors.Is(a.err, sandbox.ErrUnconfirmed) {
			s.startRetrying()
		}
	}()
	return nil
}

// Only replace the provisional isolation block on this handoff. Preserve
// launch-time facts and never upgrade historical or already verified evidence.
func (s *Service) recordUnitObservation(ctx context.Context, id int64, o sandbox.Observation) error {
	if !o.ValidFor(id) {
		return errors.New("invalid runner observation")
	}
	body, err := json.Marshal(Isolation{
		Sandbox: "systemd", Mode: s.isolation, OSUser: "dynamic", UID: &o.UID,
		Network: "loopback_and_metadata_denied", Unit: o.Unit, InvocationID: o.InvocationID,
		TemplateSHA256: o.TemplateSHA256, Properties: o.Properties,
		Note: "Ansible ran as a separate user. systemd reported rules denying loopback and metadata access, not all outbound connections.",
	})
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE run_evidence SET execution_json=json_set(execution_json,'$.isolation',json(?))
 WHERE run_id=? AND execution_json<>'' AND json_extract(execution_json,'$.v')=2
 AND json_extract(execution_json,'$.isolation.sandbox')='none'
 AND json_extract(execution_json,'$.isolation.os_user')='unknown'
 AND json_extract(execution_json,'$.isolation.mode')=?`, string(body), id, s.isolation)
	if err != nil {
		return fmt.Errorf("record runner observation for run %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("missing provisional runner evidence")
	}
	return nil
}

func (s *Service) cleanUnit(id int64) error {
	var err error
	for _, name := range []string{"out.fifo", "ro", "spec.json"} {
		err = errors.Join(err, os.RemoveAll(filepath.Join(s.Dir(id), name)))
	}
	return err
}

// A spec is created before dispatch and removed only after a confirmed stop.
// Never fall through to PID recovery when the unit cannot be checked.
func (s *Service) recoverUnit(id int64) error {
	dir, err := s.openRunDir(id)
	if errors.Is(err, errMissing) {
		return nil
	}
	if err != nil {
		return err
	}
	defer dir.Close()
	f, _, err := openNoFollow(dir, "spec.json", false)
	if errors.Is(err, errMissing) {
		return nil
	}
	if err != nil {
		return err
	}
	f.Close()
	if err := s.systemd.Stop(id); err != nil {
		return err
	}
	return s.cleanUnit(id)
}
