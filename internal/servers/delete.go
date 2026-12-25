package servers

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"mangest/internal/audit"
)

// Delete removes a server of project with the event server.removed, or
// returns ErrNotFound, ErrFromInventory while a followed file lists the
// server, or a *BusyError while the server is in a running run.
func (s *Service) Delete(ctx context.Context, project, id int64) error {
	// The store begins every transaction with the write lock, so no run
	// can claim the server between the check and the delete.
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var (
			name     string
			fromFile bool
		)
		err := tx.QueryRowContext(ctx, `SELECT name, origin = 'inventory' AND in_inventory = 1 FROM servers
			WHERE project_id = ? AND id = ?`, project, id).Scan(&name, &fromFile)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("delete server: %w", err)
		}
		if fromFile {
			return ErrFromInventory
		}
		var runID int64
		err = tx.QueryRowContext(ctx, `SELECT rs.run_id FROM run_servers rs JOIN runs r ON r.id = rs.run_id
			WHERE rs.server_id = ? AND r.status = 'running' ORDER BY rs.run_id LIMIT 1`, id).Scan(&runID)
		switch {
		case err == nil:
			return &BusyError{ID: id, Name: name, RunID: runID}
		case !errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("delete server: %w", err)
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM servers WHERE id = ?`, id)
		if err != nil {
			return fmt.Errorf("delete server: %w", err)
		}
		if err := oneRow(res); err != nil {
			return err
		}
		return audit.Record(ctx, tx, audit.Event{ProjectID: project, Action: "server.removed",
			SubjectType: "server", SubjectID: id, SubjectName: name, At: s.now()})
	})
	if err != nil {
		return err
	}
	if err := s.DropHostKeys(ctx, project, id); err != nil {
		s.log.Warn("the host key file of a deleted server could not be deleted", "server", id, "error", err)
	}
	return nil
}
