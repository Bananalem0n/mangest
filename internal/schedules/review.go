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

// SweepNotNeeded clears the revision in force of each schedule of project
// that no longer needs approval: its environments switched the rule off,
// or its servers left them (docs/api-execution.md, 6.3). It
// does not depend on webhooks. A cleared revision is never revived; the
// rule switched on again means a fresh request.
func (s *Service) SweepNotNeeded(ctx context.Context, project int64) error {
	if s.approvalsService() == nil {
		return nil
	}
	defer s.releaseAfter(ctx)
	return s.inTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, selectCols+` WHERE ts.project_id = ? AND ts.in_force_approval_id IS NOT NULL ORDER BY ts.id`, project)
		if err != nil {
			return fmt.Errorf("schedules: list schedules with a revision in force: %w", err)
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
			needs, err := s.needsApproval(ctx, tx, sch)
			if err != nil {
				return err
			}
			if needs {
				// Still needed: a self-review holds only while every
				// environment says self (docs/api-execution.md, 19).
				if err := s.sweepIndependentIn(ctx, tx, sch, now); err != nil {
					return err
				}
				continue
			}
			if err := s.clearIn(audit.WithActor(ctx, audit.Mangest), tx, sch, "not_needed", now); err != nil {
				return err
			}
		}
		return nil
	})
}

// RequestReview asks, for a held schedule, a fresh request at the last
// complete sync (docs/api-execution.md, 8.5): the hold becomes
// awaiting_approval, a legacy hold included. The asker is chosen as at a
// start (D6), never the admin who asked; the events are mangest's (O12).
//
// It refuses a schedule that needs no approval (ErrApprovalNotNeeded) and
// one that runs its approved revision unheld (ErrNotHeld). The check, the
// fresh request and the new reason are one transaction; when no request
// can be made, nothing changes and the hold keeps its reason.
func (s *Service) RequestReview(ctx context.Context, project, id int64) error {
	sch, err := s.Get(ctx, project, id)
	if err != nil {
		return err
	}
	if err := s.reviewable(ctx, s.db, sch); err != nil {
		return err
	}
	if sch.RunAsUserID == nil {
		return &PauseError{Reason: NoMakerReason}
	}
	return s.hold(ctx, project, id, HoldAwaiting, *sch.RunAsUserID, sch.RunAsName, true)
}

// EnsureCandidate makes sure schedule id, which runs a revision in force,
// has one pending candidate request for the newest complete sync and the
// task's version now (docs/api-execution.md, 6.2 step 5). A newer
// candidate cancels the older one. The revision in force keeps running;
// nothing is promoted until a second person approves the candidate.
func (s *Service) EnsureCandidate(ctx context.Context, project, id, runAsID int64, runAsName string) error {
	a := s.approvalsService()
	if a == nil {
		return nil
	}
	pre, err := s.Get(ctx, project, id)
	if err != nil || pre.inForceID == nil {
		return err
	}
	bound, err := s.bind(ctx, pre)
	if err != nil {
		return err
	}
	defer s.drop(ctx, bound)
	if bound == nil {
		return nil
	}
	defer s.releaseAfter(ctx)
	return s.inTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanSchedule(tx.QueryRowContext(ctx, selectCols+` WHERE ts.project_id = ? AND ts.id = ?`, project, id))
		if err != nil {
			return err
		}
		if cur.inForceID == nil || cur.HoldReason != "" {
			return nil
		}
		// The candidate pending for the same revision is kept; one a person
		// refused is not asked again for the same content. An expired one
		// is asked again.
		var same int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM run_approvals WHERE schedule_id = ? AND status IN ('pending', 'rejected') AND role = 'candidate'
			AND snapshot_id = ? AND task_version = ? AND binding_key = ?`, id, bound.Snapshot.SnapshotID, cur.taskVersion, bound.Binding.Key).Scan(&same); err != nil {
			return err
		}
		var inForceSnap int64
		var inForceVersion sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(snapshot_id, 0), task_version FROM run_approvals WHERE id = ?`, *cur.inForceID).
			Scan(&inForceSnap, &inForceVersion); err != nil {
			return err
		}
		if same > 0 || (inForceSnap == bound.Snapshot.SnapshotID && inForceVersion.Int64 == cur.taskVersion) {
			return nil
		}
		byMangest := audit.WithActor(ctx, audit.Mangest)
		asker, err := s.askerAtStart(ctx, tx, cur, audit.Actor{UserID: runAsID, Name: runAsName})
		if err != nil {
			return err
		}
		appID, err := s.request(byMangest, tx, cur, asker, bound, approvals.RoleCandidate)
		if err != nil {
			return err
		}
		if cur.approvalID != nil && *cur.approvalID != *cur.inForceID {
			if err := a.CancelIn(byMangest, tx, project, *cur.approvalID, 0, audit.Mangest.Name); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE run_approvals SET superseded_by = ? WHERE id = ? AND status = 'cancelled'`,
				appID, *cur.approvalID); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE task_schedules SET approval_id = ? WHERE id = ?`, appID, id)
		return err
	})
}

// ReaskStale replaces each pending request of project's schedules that was
// made for an older version of its task than the one it has now, so a
// schedule whose task changed while it waited is not left stuck: a waiting
// schedule has no next start, and no start would come to ask again
// (docs/api-slice-7.md, "Each start", step 3). The new
// request is asked as AwaitApproval asks it. Call it after anything that
// may save a new task version.
func (s *Service) ReaskStale(ctx context.Context, project int64) error {
	if s.approvalsService() == nil {
		return nil
	}
	list, err := s.queryList(ctx, `WHERE ts.project_id = ? AND ts.approval_id IS NOT NULL ORDER BY ts.id`, project)
	if err != nil {
		return err
	}
	var errs []error
	for _, sch := range list {
		a := sch.Approval
		if a.Status != approvals.StatusPending || a.ApprovalID == nil || a.TaskVersion == nil || *a.TaskVersion == sch.taskVersion {
			continue
		}
		// With no one to run as, its next start pauses it (Q3); there is
		// nobody to ask for it here.
		if sch.RunAsUserID == nil {
			continue
		}
		if err := s.AwaitApproval(ctx, project, sch.ID, *sch.RunAsUserID, sch.RunAsName); err != nil {
			errs = append(errs, fmt.Errorf("schedules: ask again for schedule %d: %w", sch.ID, err))
		}
	}
	return errors.Join(errs...)
}

// askerAtStart is who asks for the request a start makes (D6): the person
// who saved the task's current version, when the task changed since the
// schedule's latest request (or, with none, since the schedule was made)
// and that person is known; otherwise runAs, since nothing was edited.
func (s *Service) askerAtStart(ctx context.Context, tx *sql.Tx, sch Schedule, runAs audit.Actor) (audit.Actor, error) {
	var since sql.NullInt64
	if sch.approvalID != nil {
		err := tx.QueryRowContext(ctx, `SELECT task_version FROM run_approvals WHERE id = ?`, *sch.approvalID).Scan(&since)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return audit.Actor{}, fmt.Errorf("schedules: version of schedule %d's request: %w", sch.ID, err)
		}
	}
	if !since.Valid {
		// The version the task had when the schedule was made. Times are in
		// whole seconds: a version saved in the same second counts as after,
		// so a doubt goes to the editor, who then cannot approve.
		if err := tx.QueryRowContext(ctx, `SELECT max(version) FROM task_versions WHERE task_id = ? AND saved_at < ?`,
			sch.TaskID, sch.CreatedAt.UTC().Format(time.RFC3339)).Scan(&since); err != nil {
			return audit.Actor{}, fmt.Errorf("schedules: task version when schedule %d was made: %w", sch.ID, err)
		}
	}
	if since.Valid && sch.taskVersion <= since.Int64 {
		return runAs, nil
	}
	var editor audit.Actor
	err := tx.QueryRowContext(ctx, `SELECT u.id, u.display_name FROM tasks t JOIN users u ON u.id = t.updated_by
		WHERE t.project_id = ? AND t.id = ?`, sch.ProjectID, sch.TaskID).Scan(&editor.UserID, &editor.Name)
	if errors.Is(err, sql.ErrNoRows) {
		return runAs, nil // saved by mangest from a task file, or no such account
	}
	if err != nil {
		return audit.Actor{}, fmt.Errorf("schedules: who saved the task of schedule %d: %w", sch.ID, err)
	}
	return editor, nil
}
