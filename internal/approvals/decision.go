package approvals

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"mangest/internal/audit"
)

// Finish records the run an approved request started, and the approval
// itself in the trail, as done by the approver ctx carries.
func (s *Service) Finish(ctx context.Context, project, id, runID int64) (Approval, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Approval{}, fmt.Errorf("approvals: begin finish: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	cur, err := scanApproval(tx.QueryRowContext(ctx, selectCols+` WHERE a.project_id = ? AND a.id = ?`, project, id))
	if err != nil {
		return Approval{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE run_approvals SET run_id = ? WHERE project_id = ? AND id = ?`, runID, project, id); err != nil {
		return Approval{}, fmt.Errorf("approvals: attach run: %w", err)
	}
	if err := audit.Record(ctx, tx, audit.Event{
		ProjectID: project, Action: "task.run_approved", SubjectType: "task", SubjectID: cur.TaskID, SubjectName: cur.TaskName,
		Changes: decisionChanges(cur, StatusApproved), At: s.now().UTC().Truncate(time.Second),
	}); err != nil {
		return Approval{}, err
	}
	if err := tx.Commit(); err != nil {
		return Approval{}, fmt.Errorf("approvals: commit finish: %w", err)
	}
	s.release(ctx)
	return s.Get(ctx, project, id)
}

// RevertPending puts back a request whose approved run could not start, so
// it stays undecided (docs/api-slice-7.md, "Approve").
func (s *Service) RevertPending(ctx context.Context, project, id int64) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE run_approvals SET status = 'pending', decided_by = NULL, decider_name = '', note = '', decided_at = NULL,
		independent = 1 WHERE project_id = ? AND id = ? AND status = 'approved' AND run_id IS NULL`, project, id); err != nil {
		return fmt.Errorf("approvals: put request %d back: %w", id, err)
	}
	return nil
}

// Reject marks a pending request cancelled when its asker withdraws it, and
// rejected when anyone else refuses it.
func (s *Service) Reject(ctx context.Context, project, id, actorID int64, actorName, note string) (Approval, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Approval{}, fmt.Errorf("approvals: begin reject: %w", err)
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
	next, action := StatusRejected, "task.run_rejected"
	if actorID == cur.RequestedBy {
		next, action = StatusCancelled, "task.run_approval_cancelled"
	}
	if err := s.decide(ctx, tx, cur, next, action, actorID, actorName, note); err != nil {
		return Approval{}, err
	}
	if err := tx.Commit(); err != nil {
		return Approval{}, fmt.Errorf("approvals: commit %s: %w", next, err)
	}
	s.release(ctx)
	return s.Get(ctx, project, id)
}

// mark moves a pending request to status, decided by actorID (0: nobody).
func (s *Service) mark(ctx context.Context, tx *sql.Tx, cur Approval, status string, actorID int64, actorName, note string) error {
	var decidedBy any
	if actorID != 0 {
		decidedBy = actorID
	}
	res, err := tx.ExecContext(ctx, `UPDATE run_approvals
		SET status = ?, decided_by = ?, decider_name = ?, note = ?, decided_at = ?
		WHERE project_id = ? AND id = ? AND status = 'pending'`,
		status, decidedBy, actorName, strings.TrimSpace(note), s.now().UTC().Truncate(time.Second).Format(time.RFC3339),
		cur.ProjectID, cur.ID)
	if err != nil {
		return fmt.Errorf("approvals: mark %s: %w", status, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotPending
	}
	// A decided request's review tokens are spent.
	if _, err := tx.ExecContext(ctx, `DELETE FROM approval_reviews WHERE approval_id = ?`, cur.ID); err != nil {
		return fmt.Errorf("approvals: drop the reviews of %d: %w", cur.ID, err)
	}
	return nil
}

// decide is mark with its event in the trail.
func (s *Service) decide(ctx context.Context, tx *sql.Tx, cur Approval, status, action string, actorID int64, actorName, note string) error {
	if err := s.mark(ctx, tx, cur, status, actorID, actorName, note); err != nil {
		return err
	}
	return audit.Record(ctx, tx, audit.Event{
		ProjectID: cur.ProjectID, Action: action, SubjectType: "task", SubjectID: cur.TaskID, SubjectName: cur.TaskName,
		Changes: decisionChanges(cur, status), At: s.now().UTC().Truncate(time.Second),
	})
}

func decisionChanges(cur Approval, status string) audit.Changes {
	changes := audit.Changes{"approval_id": [2]any{cur.ID, cur.ID}, "kind": [2]any{cur.Kind, cur.Kind}, "status": [2]any{StatusPending, status}}
	if cur.ScheduleID != nil {
		changes["schedule_id"] = [2]any{*cur.ScheduleID, *cur.ScheduleID}
	}
	if status == StatusApproved && !cur.Independent {
		// A self-review is told apart in the trail too.
		changes["independent"] = [2]any{nil, false}
	}
	return changes
}

// expire marks expired every pending request past its expires_at (D3).
// It writes only when there is one, so most reads take no write lock.
func (s *Service) expire(ctx context.Context) error {
	var due bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM run_approvals WHERE status = 'pending' AND expires_at <= ?)`,
		s.now().UTC().Format(time.RFC3339)).Scan(&due); err != nil {
		return fmt.Errorf("approvals: look for expired requests: %w", err)
	}
	if !due {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("approvals: begin expire: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.expireIn(ctx, tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("approvals: commit expire: %w", err)
	}
	s.release(ctx)
	return nil
}

func (s *Service) expireIn(ctx context.Context, tx *sql.Tx) error {
	now := s.now().UTC().Truncate(time.Second)
	rows, err := tx.QueryContext(ctx, selectCols+` WHERE a.status = 'pending' AND a.expires_at <= ? ORDER BY a.id`, now.Format(time.RFC3339))
	if err != nil {
		return fmt.Errorf("approvals: list expired requests: %w", err)
	}
	var due []Approval
	for rows.Next() {
		app, err := scanApproval(rows)
		if err != nil {
			rows.Close()
			return err
		}
		due = append(due, app)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("approvals: list expired requests: %w", err)
	}
	byMangest := audit.WithActor(ctx, audit.Mangest)
	for _, app := range due {
		if _, err := tx.ExecContext(ctx, `UPDATE run_approvals SET status = 'expired' WHERE id = ? AND status = 'pending'`, app.ID); err != nil {
			return fmt.Errorf("approvals: expire request %d: %w", app.ID, err)
		}
		if err := audit.Record(byMangest, tx, audit.Event{
			ProjectID: app.ProjectID, Action: "task.run_approval_expired", SubjectType: "task", SubjectID: app.TaskID, SubjectName: app.TaskName,
			Changes: audit.Changes{"approval_id": [2]any{app.ID, app.ID}, "status": [2]any{StatusPending, StatusExpired}}, At: now,
		}); err != nil {
			return err
		}
	}
	return nil
}
