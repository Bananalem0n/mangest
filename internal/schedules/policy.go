package schedules

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"mangest/internal/approvals"
	"mangest/internal/audit"
)

// Promotion's fallback, the outcome table and recovery holds
// (docs/api-execution.md, sections 8.3, 13 and 19).

// fallbackEligibleIn reports whether approval id may still run as a
// fallback: it is approved, not revoked, and its files are kept. Drift and
// the run-as person's rights are checked by the start that runs it.
func fallbackEligibleIn(ctx context.Context, q dbQuerier, id int64) (bool, error) {
	var ok bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM run_approvals a JOIN revision_snapshots rs ON rs.id = a.snapshot_id
		WHERE a.id = ? AND a.status = 'approved' AND rs.state = 'ready')`, id).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("schedules: is approval %d still a fallback: %w", id, err)
	}
	return ok, nil
}

// FallbackOf names, for a start of schedule id's fallback, the newer
// approval it stands in for and that approval's failed start
// (docs/api-execution.md, sections 13 and 21): the last start of one of the
// schedule's candidates that ended other than succeeded. It is 0 and nil
// when mangest no longer knows them.
func (s *Service) FallbackOf(ctx context.Context, project, id int64) (int64, *int64, error) {
	var run, app int64
	err := s.db.QueryRowContext(ctx, `SELECT r.id, r.approval_id FROM runs r JOIN run_approvals a ON a.id = r.approval_id
		WHERE a.project_id = ? AND a.schedule_id = ? AND r.revision_role = 'candidate' AND r.status NOT IN ('running', 'succeeded')
		ORDER BY r.id DESC LIMIT 1`, project, id).Scan(&run, &app)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil, nil
	}
	if err != nil {
		return 0, nil, fmt.Errorf("schedules: the start schedule %d falls back from: %w", id, err)
	}
	return app, &run, nil
}

// holdIn holds sch for one of the recovery reasons, in tx: its revision in
// force and its fallback are cleared, its pending candidate is withdrawn,
// and nothing is asked for: an admin asks for a fresh review once the
// servers are checked (request-review). The actor ctx carries does it.
func (s *Service) holdIn(ctx context.Context, tx *sql.Tx, sch Schedule, reason string, now time.Time) error {
	if err := s.clearIn(ctx, tx, sch, "held", now); err != nil {
		return err
	}
	if a := s.approvalsService(); a != nil && sch.approvalID != nil && (sch.inForceID == nil || *sch.approvalID != *sch.inForceID) {
		actor := audit.ActorOf(ctx)
		if err := a.CancelIn(ctx, tx, sch.ProjectID, *sch.approvalID, actor.UserID, actor.Name); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE task_schedules SET hold_reason = ?, next_run_at = NULL, running_fallback = 0, updated_at = ? WHERE id = ?`,
		reason, now.Format(time.RFC3339), sch.ID); err != nil {
		return fmt.Errorf("schedules: hold schedule %d: %w", sch.ID, err)
	}
	if reason == sch.HoldReason {
		return nil
	}
	return audit.Record(ctx, tx, audit.Event{
		ProjectID: sch.ProjectID, Action: "task.schedule_held", SubjectType: "task", SubjectID: sch.TaskID, SubjectName: sch.TaskName,
		Changes: audit.Changes{"schedule": [2]any{sch.Name, sch.Name}, "hold_reason": [2]any{sch.HoldReason, reason}}, At: now,
	})
}

// HoldFor holds schedule id for a recovery reason, as mangest (holdIn).
func (s *Service) HoldFor(ctx context.Context, project, id int64, reason string) error {
	defer s.releaseAfter(ctx)
	return s.inTx(ctx, func(tx *sql.Tx) error {
		sch, err := scanSchedule(tx.QueryRowContext(ctx, selectCols+` WHERE ts.project_id = ? AND ts.id = ?`, project, id))
		if err != nil {
			return err
		}
		return s.holdIn(audit.WithActor(ctx, audit.Mangest), tx, sch, reason, s.clock().UTC().Truncate(time.Second))
	})
}

// ApplyOutcomes takes the end of the last start of schedule id's revision
// in force into account (docs/api-execution.md, 13), once it has ended:
//
//   - succeeded: the revision is verified and the fallback let go; a
//     fallback that ran once stays in force;
//   - a run of a verified revision that did not succeed: nothing (O1);
//   - stopped by a person: hold run_stopped;
//   - a first approval, or a fresh one after a hold, not verified yet and
//     never handed to Ansible: nothing, the next occurrence tries again;
//     handed and not succeeded: hold uncertain_state
//     below, like a candidate, since zero recorded changes proves nothing;
//   - a newly approved candidate never handed to Ansible (a prepare error,
//     a damaged copy, the last guard): its eligible fallback is put in force
//     for the next occurrence, never at once; with none, hold
//     candidate_failed;
//   - a fallback never handed: hold candidate_failed;
//   - anything else handed that did not succeed: hold uncertain_state.
//
// It is safe to call any number of times: a start it has taken into
// account changes the schedule so it is not taken again.
func (s *Service) ApplyOutcomes(ctx context.Context, project, id int64) error {
	defer s.releaseAfter(ctx)
	return s.inTx(ctx, func(tx *sql.Tx) error {
		sch, err := scanSchedule(tx.QueryRowContext(ctx, selectCols+` WHERE ts.project_id = ? AND ts.id = ?`, project, id))
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if sch.inForceID == nil {
			return nil
		}
		var appRole string
		if err := tx.QueryRowContext(ctx, `SELECT role FROM run_approvals WHERE id = ?`, *sch.inForceID).Scan(&appRole); err != nil {
			return fmt.Errorf("schedules: role of approval %d: %w", *sch.inForceID, err)
		}
		role := approvals.RunApproved
		switch {
		case sch.runningFallback:
			role = approvals.RunFallback
		case appRole == approvals.RoleCandidate && !sch.inForceVerified:
			role = approvals.RunCandidate
		}
		if role == approvals.RunApproved && sch.inForceVerified {
			return nil
		}
		// Only the schedule's latest bound start counts, and only when it was
		// a start of the revision in force in its present role. An earlier
		// start of the same approval in the same role, such as the fallback
		// start of an earlier episode, says nothing about this one;
		// a start still running has no outcome yet.
		var (
			runID           int64
			runApproval     int64
			runRole         sql.NullString
			status, message string
			handed          sql.NullString
		)
		err = tx.QueryRowContext(ctx, `SELECT r.id, r.approval_id, r.revision_role, r.status, r.message, r.handed_at
			FROM runs r JOIN run_approvals a ON a.id = r.approval_id
			WHERE a.schedule_id = ? ORDER BY r.id DESC LIMIT 1`, id).Scan(&runID, &runApproval, &runRole, &status, &message, &handed)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("schedules: last start of schedule %d: %w", id, err)
		}
		if runApproval != *sch.inForceID || runRole.String != role || status == "running" {
			return nil
		}
		now := s.clock().UTC().Truncate(time.Second)
		byMangest := audit.WithActor(ctx, audit.Mangest)
		switch {
		case status == "succeeded":
			_, err := tx.ExecContext(ctx, `UPDATE task_schedules SET in_force_verified = 1, running_fallback = 0, fallback_approval_id = NULL WHERE id = ?`, id)
			if err != nil {
				return fmt.Errorf("schedules: verify schedule %d: %w", id, err)
			}
			return nil
		case status == "cancelled" && message != StoppedAtGuard:
			return s.holdIn(byMangest, tx, sch, HoldRunStopped, now)
		case role == approvals.RunApproved && !handed.Valid:
			// A first or fresh approval that failed cleanly keeps its place:
			// nothing reached a server, and it has no fallback to run.
			return nil
		case !handed.Valid && role == approvals.RunCandidate && sch.fallbackID != nil:
			ok, err := fallbackEligibleIn(ctx, tx, *sch.fallbackID)
			if err != nil {
				return err
			}
			if !ok {
				return s.holdIn(byMangest, tx, sch, HoldCandidateFailed, now)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE task_schedules SET in_force_approval_id = ?, fallback_approval_id = NULL, in_force_verified = 1,
				running_fallback = 1, updated_at = ? WHERE id = ?`, *sch.fallbackID, now.Format(time.RFC3339), id); err != nil {
				return fmt.Errorf("schedules: fall back on schedule %d: %w", id, err)
			}
			return audit.Record(byMangest, tx, audit.Event{
				ProjectID: sch.ProjectID, Action: "task.schedule_fell_back", SubjectType: "task", SubjectID: sch.TaskID, SubjectName: sch.TaskName,
				Changes: audit.Changes{"schedule": [2]any{sch.Name, sch.Name}, "approval_id": [2]any{*sch.inForceID, *sch.fallbackID},
					"failed_run_id": [2]any{nil, runID}, "note": [2]any{nil, FallbackNote}}, At: now,
			})
		case !handed.Valid:
			return s.holdIn(byMangest, tx, sch, HoldCandidateFailed, now)
		default:
			return s.holdIn(byMangest, tx, sch, HoldUncertain, now)
		}
	})
}

// ApplyRunOutcome is ApplyOutcomes for the schedule whose start run runID
// was, if any. The runs service calls it once a run's end is recorded.
func (s *Service) ApplyRunOutcome(ctx context.Context, runID int64) error {
	var project, schedule int64
	err := s.db.QueryRowContext(ctx, `SELECT a.project_id, a.schedule_id FROM runs r JOIN run_approvals a ON a.id = r.approval_id
		WHERE r.id = ? AND a.kind = 'schedule' AND a.schedule_id IS NOT NULL`, runID).Scan(&project, &schedule)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("schedules: schedule of run %d: %w", runID, err)
	}
	return s.ApplyOutcomes(ctx, project, schedule)
}

// ApplyAllOutcomes is ApplyOutcomes for every schedule whose revision in
// force is not verified yet or is a fallback start, at mangest's start: a
// run that ended while mangest was down, or as restarted, is taken into
// account before any start.
func (s *Service) ApplyAllOutcomes(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `SELECT project_id, id FROM task_schedules
		WHERE in_force_approval_id IS NOT NULL AND (in_force_verified = 0 OR running_fallback = 1) ORDER BY id`)
	if err != nil {
		return fmt.Errorf("schedules: schedules with an outcome to take: %w", err)
	}
	type ref struct{ project, id int64 }
	var list []ref
	for rows.Next() {
		var r ref
		if err := rows.Scan(&r.project, &r.id); err != nil {
			rows.Close()
			return err
		}
		list = append(list, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var errs []error
	for _, r := range list {
		if err := s.ApplyOutcomes(ctx, r.project, r.id); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// RevokedIn lets go of approval id, revoked in tx, in every schedule of
// project: one running it holds with revoked; one keeping it as its
// fallback drops it (docs/api-execution.md, 8.3).
func (s *Service) RevokedIn(ctx context.Context, tx *sql.Tx, project, id int64) error {
	rows, err := tx.QueryContext(ctx, selectCols+` WHERE ts.project_id = ? AND (ts.in_force_approval_id = ? OR ts.fallback_approval_id = ?) ORDER BY ts.id`,
		project, id, id)
	if err != nil {
		return fmt.Errorf("schedules: schedules of approval %d: %w", id, err)
	}
	var list []Schedule
	for rows.Next() {
		sch, err := scanSchedule(rows)
		if err != nil {
			rows.Close()
			return err
		}
		list = append(list, sch)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	now := s.clock().UTC().Truncate(time.Second)
	for _, sch := range list {
		if sch.inForceID != nil && *sch.inForceID == id {
			if err := s.holdIn(ctx, tx, sch, HoldRevoked, now); err != nil {
				return err
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE task_schedules SET fallback_approval_id = NULL WHERE id = ? AND fallback_approval_id = ?`, sch.ID, id); err != nil {
			return fmt.Errorf("schedules: drop the fallback of schedule %d: %w", sch.ID, err)
		}
	}
	return nil
}

// sweepIndependentIn holds, in tx, sch when its revision in force was a
// self-review and an environment it runs in now needs a second person: a
// self-review never stands in for one (docs/api-execution.md, 19).
func (s *Service) sweepIndependentIn(ctx context.Context, tx *sql.Tx, sch Schedule, now time.Time) error {
	a := s.approvalsService()
	if a == nil || sch.inForceID == nil {
		return nil
	}
	var independent int
	if err := tx.QueryRowContext(ctx, `SELECT independent FROM run_approvals WHERE id = ?`, *sch.inForceID).Scan(&independent); err != nil {
		return fmt.Errorf("schedules: approval of schedule %d: %w", sch.ID, err)
	}
	if independent != 0 {
		return nil
	}
	in, err := a.GetIn(ctx, tx, sch.ProjectID, *sch.inForceID)
	if err != nil {
		return err
	}
	ok, err := a.SelfReviewAllowedIn(ctx, tx, in)
	if err != nil || ok {
		return err
	}
	return s.holdIn(audit.WithActor(ctx, audit.Mangest), tx, sch, HoldIndependent, now)
}
