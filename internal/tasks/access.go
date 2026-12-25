package tasks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"mangest/internal/audit"
)

// SetAccess replaces who may run a task besides admins, with the event
// task.access_changed. Errors: ErrNotFound, *FieldError,
// *GroupsNotInProjectError.
func (s *Service) SetAccess(ctx context.Context, project, id int64, runAccess string, groups []int64) (Task, error) {
	if runAccess != RunAccessOperators && runAccess != RunAccessGroups {
		return Task{}, fieldError("run_access", "run_access must be operators or groups.")
	}
	ids := slices.Clone(groups)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	for _, g := range ids {
		if g < 1 {
			return Task{}, fieldError("group_ids", "Each entry in group_ids must be a group's id, a whole number above 0.")
		}
	}
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		t, err := get(ctx, tx, project, id)
		if err != nil {
			return err
		}
		var missing []int64
		for _, g := range ids {
			var one int
			err := tx.QueryRowContext(ctx, `SELECT 1 FROM project_groups WHERE project_id = ? AND group_id = ?`, project, g).Scan(&one)
			if errors.Is(err, sql.ErrNoRows) {
				missing = append(missing, g)
				continue
			}
			if err != nil {
				return fmt.Errorf("look up group %d: %w", g, err)
			}
		}
		if len(missing) > 0 {
			return &GroupsNotInProjectError{IDs: missing}
		}
		before := []int64{}
		for _, g := range t.Groups {
			before = append(before, g.ID)
		}
		after := slices.Clip(append([]int64{}, ids...))
		if _, err := tx.ExecContext(ctx, `UPDATE tasks SET run_access = ? WHERE id = ?`, runAccess, id); err != nil {
			return fmt.Errorf("set who may run task %d: %w", id, err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM task_groups WHERE task_id = ?`, id); err != nil {
			return fmt.Errorf("set who may run task %d: %w", id, err)
		}
		now := s.nowText()
		who := actorID(ctx)
		for _, g := range ids {
			if _, err := tx.ExecContext(ctx, `INSERT INTO task_groups (project_id, task_id, group_id, added_by, added_at)
				VALUES (?, ?, ?, ?, ?)`, project, id, g, who, now); err != nil {
				return fmt.Errorf("hand task %d to group %d: %w", id, g, err)
			}
		}
		ch := audit.Changes{}
		if t.RunAccess != runAccess {
			ch["run_access"] = [2]any{t.RunAccess, runAccess}
		}
		if !slices.Equal(before, after) {
			ch["groups"] = [2]any{before, after}
		}
		if len(ch) == 0 {
			return nil
		}
		return audit.Record(ctx, tx, audit.Event{ProjectID: project, Action: "task.access_changed", SubjectType: "task",
			SubjectID: id, SubjectName: t.Name, Changes: ch})
	})
	if err != nil {
		return Task{}, err
	}
	return s.Get(ctx, project, id)
}

func (s *Service) validateFieldCredentials(ctx context.Context, project int64, fields []Field) error {
	for _, f := range fields {
		if f.Kind != KindCredential || f.CredentialID == nil || *f.CredentialID == 0 {
			continue
		}
		if s.creds == nil {
			return errors.New("tasks: credentials service is not configured")
		}
		if _, err := s.creds.ValidateRef(ctx, project, *f.CredentialID, f.CredentialKind); err != nil {
			return err
		}
	}
	return nil
}
