package approvals

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
)

// Querier is a database or a transaction.
type Querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// RequiredEnvironments returns the distinct names of protected environments
// among serverIDs in project that have require_approval = 1.
func (s *Service) RequiredEnvironments(ctx context.Context, project int64, serverIDs []int64) ([]string, error) {
	return RequiredEnvironmentsIn(ctx, s.db, project, serverIDs)
}

// RequiredEnvironmentsIn is RequiredEnvironments read through q.
func RequiredEnvironmentsIn(ctx context.Context, q Querier, project int64, serverIDs []int64) ([]string, error) {
	var names []string
	for _, sid := range serverIDs {
		var envName string
		var prot, reqApp int
		err := q.QueryRowContext(ctx, `SELECT e.name, e.protected, e.require_approval
			FROM servers srv
			JOIN environments e ON e.id = srv.environment_id
			WHERE srv.project_id = ? AND srv.id = ?`, project, sid).Scan(&envName, &prot, &reqApp)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("approvals: check server %d environment: %w", sid, err)
		}
		if prot != 0 && reqApp != 0 && !slices.Contains(names, envName) {
			names = append(names, envName)
		}
	}
	return names, nil
}

// Guarded is who the rule binds now in a project: the environments with
// require_approval on, and each server in one of them, still in its
// inventory, with its environment. Comparing two of them tells what a
// change loosened (D10): a server that left its followed file counts as
// one that left the environment.
type Guarded struct {
	Environments map[int64]string
	Servers      map[int64]int64
	// SelfReview holds the guarded environments whose review_by is self.
	SelfReview map[int64]bool
}

// GuardedNow reads the project's Guarded.
func (s *Service) GuardedNow(ctx context.Context, project int64) (Guarded, error) {
	g := Guarded{Environments: map[int64]string{}, Servers: map[int64]int64{}, SelfReview: map[int64]bool{}}
	rows, err := s.db.QueryContext(ctx, `SELECT e.id, e.name, e.review_by = 'self', srv.id FROM environments e
		LEFT JOIN servers srv ON srv.project_id = e.project_id AND srv.environment_id = e.id AND srv.in_inventory = 1
		WHERE e.project_id = ? AND e.protected = 1 AND e.require_approval = 1`, project)
	if err != nil {
		return Guarded{}, fmt.Errorf("approvals: read guarded servers: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			env  int64
			name string
			self bool
			srv  sql.NullInt64
		)
		if err := rows.Scan(&env, &name, &self, &srv); err != nil {
			return Guarded{}, fmt.Errorf("approvals: read guarded servers: %w", err)
		}
		g.Environments[env] = name
		if self {
			g.SelfReview[env] = true
		}
		if srv.Valid {
			g.Servers[srv.Int64] = env
		}
	}
	return g, rows.Err()
}

// Loosened compares before with after, a Guarded read after a change: off
// is whether an environment's rule went off, left whether a server left an
// environment whose rule is still on: moved elsewhere, gone, or no longer
// in its inventory file (D10).
func Loosened(before, after Guarded) (off, left bool) {
	for env := range before.Environments {
		if _, ok := after.Environments[env]; !ok {
			off = true
		}
	}
	for srv, env := range before.Servers {
		if _, still := after.Environments[env]; !still {
			continue // reported as off
		}
		if now, ok := after.Servers[srv]; !ok || now != env {
			left = true
		}
	}
	return off, left
}

// SelfReviewTurnedOn reports whether, from before to after, an environment
// that requires approval came to allow self-review: its review_by became
// self, or its rule came back on while it says self. Like switching the
// rule off, it lets one person approve their own run there, so it is
// announced (D10's notices).
func SelfReviewTurnedOn(before, after Guarded) bool {
	for env := range after.SelfReview {
		if _, guarded := before.Environments[env]; !guarded || !before.SelfReview[env] {
			return true
		}
	}
	return false
}
