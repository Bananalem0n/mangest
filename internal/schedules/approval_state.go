package schedules

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"mangest/internal/approvals"
)

// fillApproval sets sch.Approval from whether it needs approval now and
// its latest request.
func (s *Service) fillApproval(ctx context.Context, q dbQuerier, sch *Schedule) error {
	needs, err := s.needsApproval(ctx, q, *sch)
	if err != nil {
		return err
	}
	if !needs {
		sch.Approval = Approval{Status: ApprovalNotNeeded}
		return nil
	}
	// ASSUMPTION: a schedule that needs approval and has no request (one
	// saved before approval existed, or before its environment asked for
	// it) is shown as pending; its next start makes the request.
	sch.Approval = Approval{Status: approvals.StatusPending}
	sch.Revision = RevisionState{}
	// M7: approval describes the revision in force when there is one; a
	// pending candidate shows only under revision.candidate.
	if sch.inForceID != nil {
		a, commit, err := s.readApproval(ctx, q, sch, *sch.inForceID)
		if err != nil {
			return err
		}
		sch.Approval = a
		sch.Revision.InForce = &RevisionRef{ApprovalID: *sch.inForceID, Commit: commit, TaskVersion: a.TaskVersion}
		var inputs string
		var verified int
		if err := q.QueryRowContext(ctx, `SELECT COALESCE(r.inputs_commit, ''), ts.in_force_verified FROM task_schedules ts
			JOIN tasks t ON t.id = ts.task_id LEFT JOIN repositories r ON r.id = t.repository_id WHERE ts.id = ?`, sch.ID).Scan(&inputs, &verified); err != nil {
			return fmt.Errorf("schedules: revision of schedule %d: %w", sch.ID, err)
		}
		v := verified != 0
		sch.Revision.InForce.Verified = &v
		var independent int
		if err := q.QueryRowContext(ctx, `SELECT independent FROM run_approvals WHERE id = ?`, *sch.inForceID).Scan(&independent); err == nil {
			ind := independent != 0
			sch.Revision.InForce.Independent = &ind
		}
		if sch.fallbackID != nil {
			var fc string
			if err := q.QueryRowContext(ctx, `SELECT commit_hash FROM run_approvals WHERE id = ?`, *sch.fallbackID).Scan(&fc); err != nil {
				return fmt.Errorf("schedules: fallback of schedule %d: %w", sch.ID, err)
			}
			sch.Revision.Fallback = &RevisionRef{ApprovalID: *sch.fallbackID, Commit: fc}
		}
		if sch.runningFallback {
			sch.Revision.RunningFallback = true
			sch.Revision.Note = FallbackNote
		}
		sch.NewerContent = (inputs != "" && inputs != commit) || (a.TaskVersion != nil && *a.TaskVersion != sch.taskVersion)
		if sch.approvalID != nil && *sch.approvalID != *sch.inForceID {
			c, commit, err := s.readApproval(ctx, q, sch, *sch.approvalID)
			if err != nil {
				return err
			}
			if c.Status == approvals.StatusPending {
				sch.Revision.Candidate = &RevisionRef{ApprovalID: *sch.approvalID, Status: c.Status, Commit: commit, TaskVersion: c.TaskVersion}
			}
		}
	} else if sch.approvalID != nil {
		a, _, err := s.readApproval(ctx, q, sch, *sch.approvalID)
		if err != nil {
			return err
		}
		// An approved request that is not in force was cleared (a pause, the
		// rule switched off, a hold whose fresh request could not be made):
		// nothing is approved for the schedule now, and a cleared revision is
		// never revived. It shows as one never asked for, so the page never
		// calls a schedule that cannot start fine.
		if a.Status != approvals.StatusApproved {
			sch.Approval = a
		}
	}
	if sch.HoldReason != "" && sch.HoldReason != HoldAwaiting {
		sch.Approval.Status = ApprovalHeld
	}
	return nil
}

// readApproval reads request id as the schedule object's approval.
func (s *Service) readApproval(ctx context.Context, q dbQuerier, sch *Schedule, id int64) (Approval, string, error) {
	var (
		status, deciderName, commit string
		version, decidedBy          sql.NullInt64
		decidedAt, expiresAt        sql.NullString
	)
	err := q.QueryRowContext(ctx, `SELECT status, task_version, decided_by, decider_name, decided_at, expires_at, commit_hash FROM run_approvals WHERE id = ?`,
		id).Scan(&status, &version, &decidedBy, &deciderName, &decidedAt, &expiresAt, &commit)
	if errors.Is(err, sql.ErrNoRows) {
		return Approval{Status: approvals.StatusPending}, "", nil
	}
	if err != nil {
		return Approval{}, "", fmt.Errorf("schedules: request of schedule %d: %w", sch.ID, err)
	}
	if status == approvals.StatusPending && expiresAt.Valid && expiresAt.String <= s.clock().UTC().Format(time.RFC3339) {
		status = approvals.StatusExpired
	}
	switch status {
	case approvals.StatusRejected, approvals.StatusCancelled:
		status = ApprovalRejected
	}
	idCopy := id
	a := Approval{Status: status, ApprovalID: &idCopy, DeciderName: &deciderName}
	if version.Valid {
		a.TaskVersion = &version.Int64
	}
	if decidedBy.Valid {
		a.DecidedBy = &decidedBy.Int64
	}
	if decidedAt.Valid && decidedAt.String != "" {
		if t, err := time.Parse(time.RFC3339, decidedAt.String); err == nil {
			a.DecidedAt = &t
		}
	}
	return a, commit, nil
}

// Approved reports whether sch may start now: it needs no approval, or it
// has a revision in force and is not held (docs/api-execution.md, 6.2).
// What the start runs is that revision, whatever the task's version now.
func (sch Schedule) Approved() bool {
	if sch.Approval.Status == ApprovalNotNeeded {
		return true
	}
	return sch.inForceID != nil && sch.HoldReason == ""
}
