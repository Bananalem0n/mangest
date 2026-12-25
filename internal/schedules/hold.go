package schedules

import (
	"context"
	"errors"
	"fmt"
	"time"

	"mangest/internal/approvals"
	"mangest/internal/audit"
	"mangest/internal/revisions"
)

// AwaitApproval stops schedule id, which needs approval it does not have
// for the task's version now, until a second person approves it: a new
// request is made, unless one is already pending for this version
// (docs/api-slice-7.md, "Each start", step 3). It is asked by the person
// who saved the task's current version when the task was edited since the
// schedule's latest request, or since it was made; otherwise, or when that
// person is unknown, by runAsID, the person it runs as (D6).
func (s *Service) AwaitApproval(ctx context.Context, project, id, runAsID int64, runAsName string) error {
	return s.Hold(ctx, project, id, HoldAwaiting, runAsID, runAsName)
}

// Hold holds schedule id for reason until a second person approves it
// again (docs/api-execution.md, 6.2): no next start, its revision in force
// cleared, and a fresh request bound to the last complete sync, unless one
// is already pending for the task's version now. A legacy hold keeps its
// reason until the fresh request is approved. When the request cannot be
// captured (sync incomplete, no files), the schedule still holds, with no
// new request, and the error is returned after the hold is committed.
func (s *Service) Hold(ctx context.Context, project, id int64, reason string, runAsID int64, runAsName string) error {
	return s.hold(ctx, project, id, reason, runAsID, runAsName, false)
}

// ErrNotHeld: request-review on a schedule that runs its approved revision
// normally; asking again would throw that approval away.
var ErrNotHeld = errors.New("schedules: the schedule is not held and runs its approved revision")

// ErrApprovalNotNeeded: request-review on a schedule none of whose servers
// needs approval; a request would stop a schedule nothing protects.
var ErrApprovalNotNeeded = errors.New("schedules: the schedule needs no approval")

// reviewable is the condition of request-review (docs/api-execution.md,
// 8.5): the schedule needs approval and has nothing in force, or is held.
func (s *Service) reviewable(ctx context.Context, q dbQuerier, sch Schedule) error {
	needs, err := s.needsApproval(ctx, q, sch)
	if err != nil {
		return err
	}
	if !needs {
		return ErrApprovalNotNeeded
	}
	if sch.HoldReason == "" && sch.inForceID != nil {
		return ErrNotHeld
	}
	return nil
}

// hold is Hold. explicit is request-review: the schedule must be
// reviewable, nothing is written unless a fresh request is made, and then
// the hold, a legacy or recovery one included, becomes awaiting_approval
// in the same transaction. A failed capture is returned with nothing
// changed, so a recovery hold keeps its reason.
func (s *Service) hold(ctx context.Context, project, id int64, reason string, runAsID int64, runAsName string, explicit bool) error {
	a := s.approvalsService()
	if a == nil {
		return errors.New("schedules: no approvals service")
	}
	defer s.releaseAfter(ctx)
	pre, err := s.Get(ctx, project, id)
	if err != nil {
		return err
	}
	if explicit {
		if err := s.reviewable(ctx, s.db, pre); err != nil {
			return err
		}
	}
	waiting := pre.Approval.Status == approvals.StatusPending && pre.Approval.TaskVersion != nil && *pre.Approval.TaskVersion == pre.taskVersion &&
		pre.inForceID == nil && reason == HoldAwaiting
	var bound *approvals.Bound
	var captureErr error
	if !waiting {
		bound, captureErr = s.bind(ctx, pre)
		defer s.drop(ctx, bound)
		if explicit && captureErr != nil {
			return captureErr
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("schedules: begin await approval: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	cur, err := scanSchedule(tx.QueryRowContext(ctx, selectCols+` WHERE ts.project_id = ? AND ts.id = ?`, project, id))
	if err != nil {
		return err
	}
	if err := s.fillApproval(ctx, tx, &cur); err != nil {
		return err
	}
	if explicit {
		// Checked again where it is written: a start or an approval may
		// have come between.
		if err := s.reviewable(ctx, tx, cur); err != nil {
			return err
		}
	}
	now := s.clock().UTC().Truncate(time.Second)
	byMangest := audit.WithActor(ctx, audit.Mangest)
	if err := s.clearIn(byMangest, tx, cur, "held", now); err != nil {
		return err
	}
	keep := reason
	if cur.HoldReason == HoldLegacy && reason == HoldAwaiting {
		keep = HoldLegacy
	}
	waiting = cur.Approval.Status == approvals.StatusPending && cur.Approval.TaskVersion != nil && *cur.Approval.TaskVersion == cur.taskVersion &&
		cur.inForceID == nil && reason == HoldAwaiting
	if explicit {
		// Only a fresh request ends a hold; without one the reason stays.
		keep = cur.HoldReason
		if keep == "" {
			keep = HoldAwaiting
		}
	}
	if !waiting && captureErr == nil {
		if cur.approvalID != nil {
			if err := a.CancelIn(byMangest, tx, project, *cur.approvalID, 0, audit.Mangest.Name); err != nil {
				return err
			}
		}
		asker, err := s.askerAtStart(ctx, tx, cur, audit.Actor{UserID: runAsID, Name: runAsName})
		if err != nil {
			return err
		}
		appID, err := s.request(byMangest, tx, cur, asker, bound, approvals.RoleRequest)
		var si *revisions.SyncIncompleteError
		switch {
		case errors.As(err, &si) && explicit:
			return err // nothing written: the hold keeps its reason
		case errors.As(err, &si):
			captureErr = err
		case err != nil:
			return err
		default:
			cur.approvalID = &appID
			if explicit {
				keep = HoldAwaiting
			}
		}
	}
	if keep != cur.HoldReason {
		if err := audit.Record(byMangest, tx, audit.Event{
			ProjectID: project, Action: "task.schedule_held", SubjectType: "task", SubjectID: cur.TaskID, SubjectName: cur.TaskName,
			Changes: audit.Changes{"schedule": [2]any{cur.Name, cur.Name}, "hold_reason": [2]any{cur.HoldReason, keep}}, At: now,
		}); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE task_schedules SET approval_id = ?, next_run_at = NULL, hold_reason = ? WHERE id = ?`,
		cur.approvalID, keep, id); err != nil {
		return fmt.Errorf("schedules: hold schedule %d for approval: %w", id, err)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return captureErr
}
