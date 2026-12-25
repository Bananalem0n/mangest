package runs

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"mangest/internal/access"
	"mangest/internal/iam"
)

func checkExecutionPolicy(ctx context.Context, q access.Querier, c checked) error {
	return access.CheckExecutionIn(ctx, q, c.ProjectID, c.StartedByUserID, c.TaskID, policyTargets(c))
}

func policyTargets(c checked) []iam.Target {
	targets := make([]iam.Target, 0, len(c.Servers))
	for _, srv := range c.Servers {
		targets = append(targets, iam.Target{ID: srv.ID, EnvironmentID: srv.Environment.ID})
	}
	return targets
}

// Only the final decision belongs in evidence, not the earlier policy seen
// when reserving the servers. Legacy manifests have no policy field.
func finalDecision(ctx context.Context, tx *sql.Tx, id int64, c checked) error {
	if err := checkStopped(ctx, tx, c.ProjectID); err != nil {
		return err
	}
	if c.StartedByUserID == 0 {
		// Accountless local callers predate the API's run-as identities.
		return checkExecutionPolicy(ctx, tx, c)
	}
	state, err := access.FinalExecutionIn(ctx, tx, c.ProjectID, c.StartedByUserID, c.TaskID, policyTargets(c))
	if err != nil {
		return err
	}
	data, err := json.Marshal(struct {
		Revision int64 `json:"revision"`
		Active   bool  `json:"active"`
	}{state.Revision, state.Policy != nil})
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE run_evidence SET manifest_json=json_set(manifest_json,'$.policy',json(?)) WHERE run_id=? AND json_type(manifest_json,'$.policy') IS NULL`, string(data), id)
	if err != nil {
		return fmt.Errorf("record execution decision: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return fmt.Errorf("expected one new execution decision for run %d", id)
	}
	return nil
}

func (s *Service) authorizeLaunch(ctx context.Context, id int64, c checked) error {
	decide := func(tx *sql.Tx) error { return finalDecision(ctx, tx, id, c) }
	if c.Handoff != nil {
		return stoppedAtGuard(c.Handoff(ctx, id, decide))
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := decide(tx); err != nil {
		return stoppedAtGuard(err)
	}
	return tx.Commit()
}
