package tasks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"mangest/internal/audit"
)

// ErrStandardNeedsPins refuses a standard whose task has no pins: the pins
// say which servers it applies to (docs/api-slice-8.md, "Mark").
var ErrStandardNeedsPins = errors.New("tasks: a standard needs pins")

// SetStandard marks task id of project as a standard, or unmarks it. The
// mark is not part of the task's version. Setting the value the task has
// records nothing. Errors: ErrNotFound, ErrArchived and ErrStandardNeedsPins,
// the last two only when marking.
func (s *Service) SetStandard(ctx context.Context, project, id int64, on bool) (Task, error) {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		t, err := get(ctx, tx, project, id)
		if err != nil {
			return err
		}
		if t.Standard == on {
			return nil
		}
		if on {
			if t.ArchivedAt != nil {
				return ErrArchived
			}
			if len(t.Pins) == 0 {
				return ErrStandardNeedsPins
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO task_standards (task_id, marked_by, marked_at) VALUES (?, ?, ?)`,
				id, actorID(ctx), s.nowText())
		} else {
			_, err = tx.ExecContext(ctx, `DELETE FROM task_standards WHERE task_id = ?`, id)
		}
		if err != nil {
			return fmt.Errorf("mark task %d as a standard: %w", id, err)
		}
		return audit.Record(ctx, tx, audit.Event{
			ProjectID:   project,
			Action:      "task.standard_updated",
			SubjectType: "task",
			SubjectID:   id,
			SubjectName: t.Name,
			Changes:     audit.Changes{"standard": {t.Standard, on}},
		})
	})
	if err != nil {
		return Task{}, err
	}
	return s.Get(ctx, project, id)
}
