package projects

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"mangest/internal/audit"
)

// The answers of ReleaseStop besides success (docs/api-emergency-stop.md).
var (
	ErrNotStopped  = errors.New("the emergency stop is off")
	ErrStopChanged = errors.New("the emergency stop changed since it was read")
)

// EmergencyStop is a project's stop while it is on. EngagedBy is nil, and
// EngagedByName empty, when the engager's account is gone.
type EmergencyStop struct {
	EngagedAt     string `json:"engaged_at"`
	EngagedBy     *int64 `json:"engaged_by"`
	EngagedByName string `json:"engaged_by_name"`
	Reason        string `json:"reason"`
	Revision      int64  `json:"revision"`
}

const maxStopReason = 500

// stopColumns follow projectColumns; the name is read here, so a stop is
// shown with no second query.
const stopColumns = `emergency_stop_at, emergency_stop_by,
	(SELECT display_name FROM users WHERE users.id = projects.emergency_stop_by),
	emergency_stop_reason, emergency_stop_revision`

type stopRow struct {
	at, name sql.NullString
	by       sql.NullInt64
	reason   string
	revision int64
}

func (r *stopRow) dest() []any { return []any{&r.at, &r.by, &r.name, &r.reason, &r.revision} }

func (r *stopRow) stop() (*EmergencyStop, int64) {
	if !r.at.Valid {
		return nil, r.revision
	}
	st := &EmergencyStop{EngagedAt: r.at.String, EngagedByName: r.name.String, Reason: r.reason, Revision: r.revision}
	if r.by.Valid && r.name.Valid {
		st.EngagedBy = &r.by.Int64
	}
	return st, r.revision
}

// stopReason trims reason and checks it: at most 500 characters, and no
// control character but a line break.
func stopReason(reason string, required bool) (string, error) {
	reason = strings.TrimSpace(reason)
	switch {
	case required && reason == "":
		return "", &FieldError{Field: "reason", Message: "Say why the stop can be released."}
	case utf8.RuneCountInString(reason) > maxStopReason:
		return "", &FieldError{Field: "reason", Message: fmt.Sprintf("The reason can be at most %d characters.", maxStopReason)}
	case strings.ContainsFunc(reason, func(r rune) bool { return r != '\n' && unicode.IsControl(r) }):
		return "", &FieldError{Field: "reason", Message: "The reason can hold line breaks but no other control characters."}
	}
	return reason, nil
}

// EngageStop turns project's stop on, or, when it is on, keeps its engager,
// time and reason and only raises the revision. Either way the event is
// recorded, in the same transaction.
func (s *Service) EngageStop(ctx context.Context, project int64, reason string) (*EmergencyStop, error) {
	stop, _, err := s.engageStop(ctx, project, reason, false)
	return stop, err
}

// EngageStopAndAsk records the stop and captures running run IDs in the same
// transaction. Caller asks those runs to stop only after this returns.
func (s *Service) EngageStopAndAsk(ctx context.Context, project int64, reason string) (*EmergencyStop, []int64, error) {
	return s.engageStop(ctx, project, reason, true)
}

func (s *Service) engageStop(ctx context.Context, project int64, reason string, capture bool) (*EmergencyStop, []int64, error) {
	reason, err := stopReason(reason, false)
	if err != nil {
		return nil, nil, err
	}
	var p Project
	var runIDs []int64
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		var name string
		var rev int64
		// Columns on the right are the row's old values.
		err := tx.QueryRowContext(ctx, `UPDATE projects SET
			emergency_stop_by = CASE WHEN emergency_stop_at IS NULL THEN ? ELSE emergency_stop_by END,
			emergency_stop_reason = CASE WHEN emergency_stop_at IS NULL THEN ? ELSE emergency_stop_reason END,
			emergency_stop_at = COALESCE(emergency_stop_at, ?),
			emergency_stop_revision = emergency_stop_revision + 1
			WHERE id = ? RETURNING name, emergency_stop_revision`,
			actorID(ctx), reason, s.now().UTC().Format("2006-01-02T15:04:05Z"), project).Scan(&name, &rev)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("engage the emergency stop of project %d: %w", project, err)
		}
		if p, err = getProject(ctx, tx, project); err != nil {
			return err
		}
		if capture {
			rows, queryErr := tx.QueryContext(ctx, `SELECT id FROM runs WHERE project_id = ? AND status = 'running' ORDER BY id`, project)
			if queryErr != nil {
				return fmt.Errorf("find running project runs: %w", queryErr)
			}
			defer rows.Close()
			for rows.Next() {
				var id int64
				if scanErr := rows.Scan(&id); scanErr != nil {
					return fmt.Errorf("find running project runs: %w", scanErr)
				}
				runIDs = append(runIDs, id)
			}
			if rowsErr := rows.Err(); rowsErr != nil {
				return fmt.Errorf("find running project runs: %w", rowsErr)
			}
		}
		return recordStop(ctx, tx, p, "project.emergency_stop_engaged", reason, rev)
	})
	if err != nil {
		return nil, nil, err
	}
	return p.EmergencyStop, runIDs, nil
}

// ReleaseStop turns project's stop off when revision is its revision now,
// and returns the new revision. ErrNotStopped comes before ErrStopChanged.
func (s *Service) ReleaseStop(ctx context.Context, project int64, reason string, revision int64) (int64, error) {
	reason, err := stopReason(reason, true)
	if err != nil {
		return 0, err
	}
	if revision < 0 {
		return 0, &FieldError{Field: "revision", Message: "revision is required: the stop's revision you last read, a whole number from 0."}
	}
	var rev int64
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		var name string
		err := tx.QueryRowContext(ctx, `UPDATE projects SET emergency_stop_at = NULL, emergency_stop_by = NULL,
			emergency_stop_reason = '', emergency_stop_revision = emergency_stop_revision + 1
			WHERE id = ? AND emergency_stop_at IS NOT NULL AND emergency_stop_revision = ?
			RETURNING name, emergency_stop_revision`, project, revision).Scan(&name, &rev)
		if errors.Is(err, sql.ErrNoRows) {
			p, gerr := getProject(ctx, tx, project)
			switch {
			case gerr != nil:
				return gerr
			case p.EmergencyStop == nil:
				return ErrNotStopped
			}
			return ErrStopChanged
		}
		if err != nil {
			return fmt.Errorf("release the emergency stop of project %d: %w", project, err)
		}
		return recordStop(ctx, tx, Project{ID: project, Name: name}, "project.emergency_stop_released", reason, rev)
	})
	return rev, err
}

func recordStop(ctx context.Context, tx *sql.Tx, p Project, action, reason string, rev int64) error {
	changes := audit.Changes{}
	changes.Note("reason", nil, reason)
	changes.Note("revision", rev-1, rev)
	return audit.Record(ctx, tx, audit.Event{ProjectID: p.ID, Action: action,
		SubjectType: "project", SubjectID: p.ID, SubjectName: p.Name, Changes: changes})
}
