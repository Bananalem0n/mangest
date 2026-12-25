package access

import (
	"context"
	"database/sql"
	"errors"

	"mangest/internal/iam"
)

func (s *Service) ExecutionPolicy(ctx context.Context, project int64) (iam.State, error) {
	return iam.Load(ctx, s.db, project)
}

func (s *Service) SaveExecutionPolicy(ctx context.Context, project, actor int64, update iam.State) (iam.State, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return iam.State{}, err
	}
	defer tx.Rollback()
	person, err := personIn(ctx, tx, actor)
	if err != nil {
		return iam.State{}, err
	}
	role, err := roleIn(ctx, tx, person, project)
	if err != nil {
		return iam.State{}, err
	}
	if role < Admin {
		return iam.State{}, iam.ErrDenied
	}
	next, err := iam.Append(ctx, tx, project, actor, update.Revision, update.Policy)
	if err != nil {
		return iam.State{}, err
	}
	return next, tx.Commit()
}

func (s *Service) CheckExecution(ctx context.Context, project, user, task int64, targets []iam.Target) error {
	return CheckExecutionIn(ctx, s.db, project, user, task, targets)
}

func CheckExecutionIn(ctx context.Context, q Querier, project, user, task int64, targets []iam.Target) error {
	state, err := iam.Load(ctx, q, project)
	if err != nil || state.Policy == nil {
		return err
	}
	return authorize(ctx, q, state, project, user, task, targets, false)
}

// FinalExecutionIn runs in the same transaction as the launch decision. A
// policy can only restrict rights, so disabling it must not skip revocation.
func FinalExecutionIn(ctx context.Context, q *sql.Tx, project, user, task int64, targets []iam.Target) (iam.State, error) {
	state, err := iam.Load(ctx, q, project)
	if err != nil {
		return state, err
	}
	return state, authorize(ctx, q, state, project, user, task, targets, true)
}

func authorize(ctx context.Context, q Querier, state iam.State, project, user, task int64, targets []iam.Target, final bool) error {
	person, err := personIn(ctx, q, user)
	if errors.Is(err, ErrNoPerson) {
		return iam.ErrDenied
	}
	if err != nil {
		return err
	}
	role, err := roleIn(ctx, q, person, project)
	if err != nil {
		return err
	}
	allowed := role >= Operator
	if task > 0 {
		allowed, err = mayRunTaskIn(ctx, q, person, role, project, task)
		if err != nil {
			return err
		}
	}
	if !allowed || person.Disabled {
		return iam.ErrDenied
	}
	if final {
		if len(targets) == 0 {
			return iam.ErrDenied
		}
		protected := false
		for _, t := range targets {
			var live bool
			err := q.QueryRowContext(ctx, `SELECT e.protected FROM servers s JOIN environments e ON e.project_id=s.project_id AND e.id=s.environment_id WHERE s.project_id=? AND s.id=? AND s.environment_id=? AND s.in_inventory=1`, project, t.ID, t.EnvironmentID).Scan(&live)
			if errors.Is(err, sql.ErrNoRows) {
				return iam.ErrDenied
			}
			if err != nil {
				return err
			}
			protected = protected || live
		}
		if protected {
			if task > 0 {
				allowed, err = mayRunTaskProtectedIn(ctx, q, person, role, project, task)
			} else {
				allowed, err = mayRunProtectedIn(ctx, q, person, role, project)
			}
			if err != nil {
				return err
			}
			if !allowed {
				return iam.ErrDenied
			}
		}
	}
	if state.Policy == nil {
		return nil
	}
	return iam.Check(ctx, q, state, project, user, task, targets)
}
