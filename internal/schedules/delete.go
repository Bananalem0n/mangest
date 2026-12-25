package schedules

import (
	"context"
	"fmt"
	"time"

	"mangest/internal/audit"
)

// Delete removes a schedule from project and withdraws its pending
// request.
func (s *Service) Delete(ctx context.Context, project, id int64) error {
	defer s.releaseAfter(ctx)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("schedules: begin delete: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	cur, err := scanSchedule(tx.QueryRowContext(ctx, selectCols+` WHERE ts.project_id = ? AND ts.id = ?`, project, id))
	if err != nil {
		return err
	}
	if a := s.approvalsService(); a != nil && cur.approvalID != nil {
		actor := audit.ActorOf(ctx)
		if err := a.CancelIn(ctx, tx, project, *cur.approvalID, actor.UserID, actor.Name); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM task_schedules WHERE project_id = ? AND id = ?`, project, id); err != nil {
		return fmt.Errorf("schedules: delete: %w", err)
	}
	if err := audit.Record(ctx, tx, audit.Event{
		ProjectID:   project,
		Action:      "task.schedule_deleted",
		SubjectType: "task",
		SubjectID:   cur.TaskID,
		SubjectName: cur.TaskName,
		Changes:     audit.Changes{"schedule": [2]any{cur.Name, nil}},
		At:          s.clock().UTC().Truncate(time.Second),
	}); err != nil {
		return err
	}
	return tx.Commit()
}
