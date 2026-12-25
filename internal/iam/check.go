package iam

import (
	"context"
	"database/sql"
	"errors"
)

// Check is a ceiling, never a substitute for the existing role check.
func Check(ctx context.Context, q Querier, state State, project, user, task int64, targets []Target) error {
	p, err := Parse(state.Policy, project)
	if err != nil {
		return ErrDenied
	}
	for _, t := range targets {
		var env int64
		err := q.QueryRowContext(ctx, `SELECT environment_id FROM servers WHERE project_id=? AND id=? AND in_inventory=1`, project, t.ID).Scan(&env)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrDenied
		}
		if err != nil {
			return err
		}
		if env != t.EnvironmentID {
			return ErrDenied
		}
	}
	rows, err := q.QueryContext(ctx, `SELECT pg.group_id FROM project_groups pg
 JOIN user_group_members m ON m.group_id=pg.group_id
 JOIN user_groups g ON g.id=pg.group_id
 WHERE pg.project_id=? AND m.user_id=? AND (g.project_id IS NULL OR g.project_id=pg.project_id)`, project, user)
	if err != nil {
		return err
	}
	defer rows.Close()
	var groups []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		groups = append(groups, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !p.Allows(user, groups, task, targets) {
		return ErrDenied
	}
	return nil
}
