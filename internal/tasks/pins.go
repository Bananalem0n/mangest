package tasks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"mangest/internal/audit"
)

// SetPins replaces a task's pinned (environment_id, group_name) server groups.
func (s *Service) SetPins(ctx context.Context, project, taskID int64, pins []PinInput) (Task, error) {
	clean := make([]PinInput, 0, len(pins))
	seen := map[string]bool{}
	for i, p := range pins {
		if p.EnvironmentID < 1 {
			return Task{}, fieldError(fmt.Sprintf("pins.%d.environment_id", i), "Choose a valid environment.")
		}
		g := strings.TrimSpace(p.GroupName)
		if g == "" || len(g) > 120 {
			return Task{}, fieldError(fmt.Sprintf("pins.%d.group_name", i), "Give a server group name.")
		}
		key := fmt.Sprintf("%d:%s", p.EnvironmentID, g)
		if !seen[key] {
			seen[key] = true
			clean = append(clean, PinInput{EnvironmentID: p.EnvironmentID, GroupName: g})
		}
	}

	err := s.inTx(ctx, func(tx *sql.Tx) error {
		t, err := get(ctx, tx, project, taskID)
		if err != nil {
			return err
		}
		for _, p := range clean {
			var one int
			err := tx.QueryRowContext(ctx, `SELECT 1 FROM environments WHERE project_id = ? AND id = ?`, project, p.EnvironmentID).Scan(&one)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrEnvironmentNotFound
			}
			if err != nil {
				return fmt.Errorf("check environment %d: %w", p.EnvironmentID, err)
			}
		}
		if len(clean) > 0 {
			var (
				conds []string
				args  = []any{project}
			)
			for _, p := range clean {
				conds = append(conds, `(s.environment_id = ? AND sg.name = ?)`)
				args = append(args, p.EnvironmentID, p.GroupName)
			}
			q := `SELECT DISTINCT COALESCE(s.inventory_source_id, 0)
				FROM servers s
				JOIN server_groups sg ON sg.server_id = s.id
				WHERE s.project_id = ? AND s.in_inventory = 1 AND (` + strings.Join(conds, " OR ") + `)`
			rows, err := tx.QueryContext(ctx, q, args...)
			if err != nil {
				return fmt.Errorf("check pinned server sources: %w", err)
			}
			sources := 0
			for rows.Next() {
				var src int64
				if err := rows.Scan(&src); err != nil {
					rows.Close()
					return fmt.Errorf("scan pinned server source: %w", err)
				}
				sources++
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return fmt.Errorf("check pinned server sources: %w", err)
			}
			if sources > 1 {
				return &MixedPinSourcesError{}
			}
		}

		if _, err := tx.ExecContext(ctx, `DELETE FROM task_pins WHERE task_id = ?`, taskID); err != nil {
			return fmt.Errorf("clear task pins: %w", err)
		}
		for i, p := range clean {
			if _, err := tx.ExecContext(ctx, `INSERT INTO task_pins (task_id, position, environment_id, group_name) VALUES (?, ?, ?, ?)`,
				taskID, i, p.EnvironmentID, p.GroupName); err != nil {
				return fmt.Errorf("save task pin: %w", err)
			}
		}
		return audit.Record(ctx, tx, audit.Event{
			ProjectID:   project,
			Action:      "task.pins_updated",
			SubjectType: "task",
			SubjectID:   taskID,
			SubjectName: t.Name,
			Changes:     audit.Changes{"pins": {len(t.Pins), len(clean)}},
		})
	})
	if err != nil {
		return Task{}, err
	}
	return s.Get(ctx, project, taskID)
}
