package approvals

import (
	"context"
	"errors"
	"fmt"

	"mangest/internal/revisions"
)

// repositoryOf is the repository of the task of a request.
func repositoryOf(ctx context.Context, q revisions.Querier, project, task int64) (int64, error) {
	var repo int64
	if err := q.QueryRowContext(ctx, `SELECT repository_id FROM tasks WHERE project_id = ? AND id = ?`, project, task).Scan(&repo); err != nil {
		return 0, fmt.Errorf("approvals: read the task's repository: %w", err)
	}
	return repo, nil
}

// checkBoundIn fails unless app covers a revision whose snapshots are
// ready and whose binding the live rows still match: ErrUnbound,
// revisions.ErrUnavailable or *revisions.DriftError.
func (s *Service) checkBoundIn(ctx context.Context, q revisions.Querier, app Approval) error {
	if !app.Bound() {
		return ErrUnbound
	}
	if err := s.checkIndependenceIn(ctx, q, app); err != nil {
		return err
	}
	for _, id := range []int64{app.snapshotID, app.inventorySnapshotID} {
		if id == 0 {
			continue
		}
		if err := revisions.ReadyIn(ctx, q, id); err != nil {
			return err
		}
	}
	repo, err := repositoryOf(ctx, q, app.ProjectID, app.TaskID)
	if err != nil {
		return err
	}
	live, err := revisions.Read(ctx, q, app.BindingInput(repo), false)
	var de *revisions.DriftError
	if errors.As(err, &de) {
		return &revisions.DriftError{Changes: revisions.Diff(app.bindingJSON, live)}
	}
	if err != nil {
		return err
	}
	if live.Key != app.bindingKey {
		return &revisions.DriftError{Changes: revisions.Diff(app.bindingJSON, live)}
	}
	return nil
}

// ReadBinding reads a binding from the live rows (revisions.Read).
func (s *Service) ReadBinding(ctx context.Context, in revisions.Input, atRequest bool) (revisions.Binding, error) {
	return revisions.Read(ctx, s.db, in, atRequest)
}

// CheckBound is checkBoundIn read from the database.
func (s *Service) CheckBound(ctx context.Context, app Approval) error {
	return s.checkBoundIn(ctx, s.db, app)
}
