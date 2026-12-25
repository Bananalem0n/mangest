package runs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"mangest/internal/servers"
)

// A run holds its servers from the moment it is recorded running until it
// is recorded as ended, whatever it ended as: the claim is the run's own
// status, so no separate claim can be left behind.

// BusyServer is a chosen server that is in a running run.
type BusyServer struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	RunID int64  `json:"run_id"`
}

// BusyError means chosen servers are in running runs. Servers are in the
// order they were chosen.
type BusyError struct {
	Servers []BusyServer
}

func (e *BusyError) Error() string {
	parts := make([]string, len(e.Servers))
	for i, b := range e.Servers {
		parts[i] = fmt.Sprintf("server %d in run %d", b.ID, b.RunID)
	}
	return "busy: " + strings.Join(parts, ", ")
}

// Message tells the person who started the run what to do.
func (e *BusyError) Message() string {
	parts := make([]string, len(e.Servers))
	runs := map[int64]bool{}
	for i, b := range e.Servers {
		parts[i] = fmt.Sprintf("%s is in run %d", b.Name, b.RunID)
		runs[b.RunID] = true
	}
	if len(runs) == 1 {
		return joinAnd(parts) + ". Wait for it to finish or cancel it."
	}
	return joinAnd(parts) + ". Wait for those runs to finish or cancel them."
}

// UntrustedMessage tells the person who started a run which servers'
// host keys are not confirmed and what to do.
func UntrustedMessage(e *servers.UntrustedError) string {
	names := make([]string, len(e.Servers))
	for i, s := range e.Servers {
		names[i] = s.Name
	}
	switch {
	case e.Changed && len(names) == 1:
		return fmt.Sprintf("The host key of %s changed, so nothing ran. Look at the new key on the Servers page, then start the run again.", names[0])
	case e.Changed:
		return fmt.Sprintf("The host keys of %s changed, so nothing ran. Look at the new keys on the Servers page, then start the run again.", joinAnd(names))
	}
	if len(names) == 1 {
		return fmt.Sprintf("The host key of %s is not confirmed, so nothing ran. Confirm the key on the Servers page, then start the run again.", names[0])
	}
	return fmt.Sprintf("The host keys of %s are not confirmed, so nothing ran. Confirm each key on the Servers page, then start the run again.", joinAnd(names))
}

// Errors for records deleted while a run of them was being started.
var (
	ErrRepositoryDeleted = errors.New("the repository was deleted")
	ErrServerDeleted     = errors.New("a chosen server was deleted")
)

type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// busy returns the chosen servers that are in a running run. A server is
// in one running run at most; were it in more, the oldest is named.
func busy(ctx context.Context, q rowQuerier, chosen []servers.Server) ([]BusyServer, error) {
	var out []BusyServer
	for _, srv := range chosen {
		var runID int64
		err := q.QueryRowContext(ctx, `SELECT rs.run_id FROM run_servers rs JOIN runs r ON r.id = rs.run_id
			WHERE rs.server_id = ? AND r.status = ? ORDER BY rs.run_id LIMIT 1`, srv.ID, StatusRunning).Scan(&runID)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("check whether server %d is in a run: %w", srv.ID, err)
		}
		out = append(out, BusyServer{ID: srv.ID, Name: srv.Name, RunID: runID})
	}
	return out, nil
}

// claimable checks, inside the transaction that records a run, that the
// repository and every chosen server are still recorded and that no
// chosen server is in a running run or has lost its confirmed host key.
// Errors: ErrRepositoryDeleted, ErrServerDeleted, *BusyError,
// *servers.UntrustedError.
func claimable(ctx context.Context, tx *sql.Tx, c checked) error {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM repositories WHERE project_id = ? AND id = ?`,
		c.ProjectID, c.RepositoryID).Scan(&n); err != nil {
		return fmt.Errorf("look up repository %d: %w", c.RepositoryID, err)
	}
	if n == 0 {
		return ErrRepositoryDeleted
	}
	for _, srv := range c.Servers {
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM servers WHERE project_id = ? AND id = ?`,
			c.ProjectID, srv.ID).Scan(&n); err != nil {
			return fmt.Errorf("look up server %d: %w", srv.ID, err)
		}
		if n == 0 {
			return fmt.Errorf("%w: server %d", ErrServerDeleted, srv.ID)
		}
	}
	b, err := busy(ctx, tx, c.Servers)
	if err != nil {
		return err
	}
	if len(b) > 0 {
		return &BusyError{Servers: b}
	}
	// A key confirmed when the run was checked may have been lost since.
	return servers.CheckHostKeys(ctx, tx, c.ProjectID, c.Servers)
}
