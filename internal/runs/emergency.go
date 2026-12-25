package runs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"mangest/internal/access"
)

// StoppedAtGuardMessage is the message of a run its last guard ended
// because the project's emergency stop was turned on while it was prepared.
const StoppedAtGuardMessage = "The project's emergency stop was turned on while this run was being prepared, so nothing ran. Start it again once an admin has released the stop."

// StoppedError is a start refused by the project's emergency stop.
// Recorded says the run was already recorded: the last guard refused it,
// and it ends cancelled with StoppedAtGuardMessage.
type StoppedError struct {
	EngagedAt     string
	EngagedByName string // empty when the engager is unknown
	Recorded      bool
}

func (e *StoppedError) Error() string {
	return "runs: the project's emergency stop is on"
}

// checkStopped reads the project's stop in the caller's transaction, with
// no cache, so a stop set a moment ago is seen. A missing project or a read
// that fails refuses too: the stop fails closed.
func checkStopped(ctx context.Context, q access.Querier, projectID int64) error {
	var at, by sql.NullString
	err := q.QueryRowContext(ctx, `SELECT p.emergency_stop_at, u.display_name FROM projects p
		LEFT JOIN users u ON u.id = p.emergency_stop_by WHERE p.id = ?`, projectID).Scan(&at, &by)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("runs: read the emergency stop of project %d: no such project", projectID)
	}
	if err != nil {
		return fmt.Errorf("runs: read the emergency stop of project %d: %w", projectID, err)
	}
	if at.Valid {
		return &StoppedError{EngagedAt: at.String, EngagedByName: by.String}
	}
	return nil
}

// stoppedAtGuard marks a stop the last guard found, and makes Start end
// the recorded run cancelled through the path every refused run takes.
func stoppedAtGuard(err error) error {
	var se *StoppedError
	if !errors.As(err, &se) {
		return err
	}
	se.Recorded = true
	return errors.Join(&RefusedError{Message: StoppedAtGuardMessage, Cancel: true}, err)
}
