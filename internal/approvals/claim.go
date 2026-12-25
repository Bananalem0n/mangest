package approvals

import (
	"context"
	"database/sql"
	"fmt"
)

// ClaimApprove marks a pending request approved by approverID when the task
// is still at the version asked for and review is the approver's own fresh
// review of it (docs/api-execution.md, 8.2, M8). The asker, or the saver of
// the version, may approve only as a self-review, where every environment
// of the request says so; it is recorded as not independent (section 19).
// For a schedule, then runs in the same transaction and the decision is
// recorded at once; for a run, call Finish once it started, or
// RevertPending when it could not.
func (s *Service) ClaimApprove(ctx context.Context, project, id, approverID int64, approverName, note string, review Review,
	then func(ctx context.Context, tx *sql.Tx, app Approval) error) (Approval, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Approval{}, fmt.Errorf("approvals: begin approve: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.expireIn(ctx, tx); err != nil {
		return Approval{}, err
	}
	cur, err := scanApproval(tx.QueryRowContext(ctx, selectCols+` WHERE a.project_id = ? AND a.id = ?`, project, id))
	if err != nil {
		return Approval{}, err
	}
	if cur.Status != StatusPending {
		return Approval{}, &NotPendingError{Status: cur.Status}
	}
	// D12, then section 23: read in this write transaction, so a change
	// committed after the approver's review still counts.
	selfReview := false
	own := cur.SelfApproval(approverID)
	changed, err := changedTargetIn(ctx, tx, cur, approverID)
	if err != nil {
		return Approval{}, err
	}
	if own || changed {
		ok, err := s.selfReviewAllowedIn(ctx, tx, cur)
		if err != nil {
			return Approval{}, err
		}
		if !ok && own {
			return Approval{}, ErrSelfApproval
		}
		if !ok {
			return Approval{}, ErrChangedTarget
		}
		selfReview = true
	}
	if !cur.Pinned() {
		return Approval{}, &TaskChangedError{Version: cur.CurrentTaskVersion}
	}
	if err := s.checkReviewIn(ctx, tx, cur, approverID, review); err != nil {
		return Approval{}, err
	}
	// docs/api-execution.md, 6.1 step 2: the revision is kept, and the live
	// rows still bind what was approved. A request that covers none never
	// starts anything (fail closed).
	if err := s.checkBoundIn(ctx, tx, cur); err != nil {
		return Approval{}, err
	}
	if cur.Kind == KindRun {
		cur.LaunchClaim = newClaim()
		if err := s.holdLaunchIn(ctx, tx, cur, cur.LaunchClaim); err != nil {
			return Approval{}, err
		}
	}
	if selfReview {
		cur.Independent = false
		if _, err := tx.ExecContext(ctx, `UPDATE run_approvals SET independent = 0 WHERE id = ?`, cur.ID); err != nil {
			return Approval{}, fmt.Errorf("approvals: record a self-review: %w", err)
		}
	}
	if cur.Kind == KindSchedule {
		if err := s.decide(ctx, tx, cur, StatusApproved, "task.run_approved", approverID, approverName, note); err != nil {
			return Approval{}, err
		}
	} else if err := s.mark(ctx, tx, cur, StatusApproved, approverID, approverName, note); err != nil {
		return Approval{}, err
	}
	// The window of the schedule's next request starts here, if this
	// approval is independent (section 23).
	if _, err := tx.ExecContext(ctx, `UPDATE run_approvals SET target_change_mark = (SELECT COALESCE(max(id), 0) FROM target_changes)
		WHERE id = ?`, cur.ID); err != nil {
		return Approval{}, fmt.Errorf("approvals: record the target change mark of %d: %w", cur.ID, err)
	}
	if then != nil {
		cur.Status = StatusApproved
		if err := then(ctx, tx, cur); err != nil {
			return Approval{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Approval{}, fmt.Errorf("approvals: commit approve: %w", err)
	}
	s.release(ctx)
	out, err := s.Get(ctx, project, id)
	out.LaunchClaim = cur.LaunchClaim
	return out, err
}
