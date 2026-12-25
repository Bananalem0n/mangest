package iam

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

type Querier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func Load(ctx context.Context, q Querier, project int64) (State, error) {
	var state State
	var doc sql.NullString
	err := q.QueryRowContext(ctx, `SELECT revision,policy FROM iam_execution_policy_history
 WHERE project_id=? ORDER BY revision DESC LIMIT 1`, project).Scan(&state.Revision, &doc)
	if errors.Is(err, sql.ErrNoRows) {
		return State{}, nil
	}
	if err != nil {
		return State{}, fmt.Errorf("load execution policy: %w", err)
	}
	if doc.Valid {
		state.Policy = json.RawMessage(doc.String)
		if _, err := Parse(state.Policy, project); err != nil {
			return State{}, ErrDenied
		}
	}
	return state, nil
}

// Append runs inside the same write transaction as the admin check. Never
// update the previous version: disabling a policy must also be attributable.
func Append(ctx context.Context, tx *sql.Tx, project, actor, expected int64, raw []byte) (State, error) {
	var revision int64
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(max(revision),0) FROM iam_execution_policy_history WHERE project_id=?`, project).Scan(&revision); err != nil {
		return State{}, err
	}
	if revision != expected {
		return State{}, ErrConflict
	}
	next := State{Revision: revision + 1}
	var value any
	if raw != nil {
		policy, err := Parse(raw, project)
		if err != nil {
			return State{}, err
		}
		if err = policy.validateReferences(ctx, tx, project); err != nil {
			return State{}, err
		}
		var compact bytes.Buffer
		if err = json.Compact(&compact, raw); err != nil {
			return State{}, ErrInvalid
		}
		next.Policy = compact.Bytes()
		value = compact.String()
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO iam_execution_policy_history(project_id,revision,policy,actor,created_at) VALUES(?,?,?,?,?)`, project, next.Revision, value, actor, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return State{}, fmt.Errorf("append execution policy: %w", err)
	}
	return next, nil
}

func (p *Policy) validateReferences(ctx context.Context, tx *sql.Tx, project int64) error {
	users, groups, tasks, envs, servers := p.References()
	for _, ref := range []struct {
		ids   []int64
		query string
	}{
		{users, `SELECT 1 FROM users u WHERE id=?2 AND disabled_at IS NULL AND (is_owner=1 OR EXISTS(SELECT 1 FROM project_members WHERE project_id=?1 AND user_id=u.id) OR EXISTS(SELECT 1 FROM project_groups pg JOIN user_group_members m ON m.group_id=pg.group_id JOIN user_groups g ON g.id=pg.group_id WHERE pg.project_id=?1 AND m.user_id=u.id AND (g.project_id IS NULL OR g.project_id=?1)))`},
		{groups, `SELECT 1 FROM project_groups pg JOIN user_groups g ON g.id=pg.group_id WHERE pg.project_id=?1 AND pg.group_id=?2 AND (g.project_id IS NULL OR g.project_id=?1)`},
		{tasks, `SELECT 1 FROM tasks WHERE project_id=? AND id=? AND archived_at IS NULL`},
		{envs, `SELECT 1 FROM environments WHERE project_id=? AND id=?`},
		{servers, `SELECT 1 FROM servers WHERE project_id=? AND id=? AND in_inventory=1`},
	} {
		for _, id := range ref.ids {
			var found int
			err := tx.QueryRowContext(ctx, ref.query, project, id).Scan(&found)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrInvalid
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}
