package schedules

import (
	"context"
	"database/sql"
	"time"

	"mangest/internal/approvals"
	"mangest/internal/audit"
)

// RecordLegacy records, at mangest's first start after migration 0032, the
// events of what the migration did, once (docs/api-execution.md, 10.2):
// task.run_approval_cancelled for each request it cancelled, and
// task.schedule_held for each schedule it held, as mangest. It returns the
// counts. It never catches up a missed start.
func (s *Service) RecordLegacy(ctx context.Context) (cancelled, held int, err error) {
	byMangest := audit.WithActor(ctx, audit.Mangest)
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		now := s.clock().UTC().Truncate(time.Second)
		type row struct {
			id, project, task, schedule int64
			name, kind, taskName        string
		}
		var reqs []row
		rows, err := tx.QueryContext(ctx, `SELECT a.id, a.project_id, a.task_id, COALESCE(a.schedule_id, 0), a.kind, t.name
			FROM run_approvals a JOIN tasks t ON t.id = a.task_id WHERE a.legacy_cancel = 1 ORDER BY a.id`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.id, &r.project, &r.task, &r.schedule, &r.kind, &r.taskName); err != nil {
				rows.Close()
				return err
			}
			reqs = append(reqs, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, r := range reqs {
			changes := audit.Changes{"approval_id": [2]any{r.id, r.id}, "kind": [2]any{r.kind, r.kind}, "status": [2]any{nil, approvals.StatusCancelled}}
			if r.schedule != 0 {
				changes["schedule_id"] = [2]any{r.schedule, r.schedule}
			}
			if err := audit.Record(byMangest, tx, audit.Event{ProjectID: r.project, Action: "task.run_approval_cancelled",
				SubjectType: "task", SubjectID: r.task, SubjectName: r.taskName, Changes: changes, At: now}); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE run_approvals SET legacy_cancel = 0 WHERE legacy_cancel = 1`); err != nil {
			return err
		}
		var schs []row
		rows, err = tx.QueryContext(ctx, `SELECT ts.id, ts.project_id, ts.task_id, ts.name, t.name FROM task_schedules ts
			JOIN tasks t ON t.id = ts.task_id WHERE ts.legacy_hold = 1 ORDER BY ts.id`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.schedule, &r.project, &r.task, &r.name, &r.taskName); err != nil {
				rows.Close()
				return err
			}
			schs = append(schs, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, r := range schs {
			if err := audit.Record(byMangest, tx, audit.Event{ProjectID: r.project, Action: "task.schedule_held", SubjectType: "task",
				SubjectID: r.task, SubjectName: r.taskName, Changes: audit.Changes{"schedule": [2]any{r.name, r.name},
					"hold_reason": [2]any{"", HoldLegacy}}, At: now}); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE task_schedules SET legacy_hold = 0 WHERE legacy_hold = 1`); err != nil {
			return err
		}
		cancelled, held = len(reqs), len(schs)
		return nil
	})
	return cancelled, held, err
}
