package standards

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"mangest/internal/audit"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// Exception states computed at read time.
const (
	ExceptionStateActive  = "active"
	ExceptionStateExpired = "expired"
	ExceptionStateRevoked = "revoked"
)

const (
	maxExceptionReasonBytes = 500
	maxExceptionDays        = 365
)

// PersonRef is a user id and display name in exception and reference replies.
type PersonRef struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// ControlException is a decision to accept one not_met control on one server.
type ControlException struct {
	ID        int64      `json:"id"`
	ControlID string     `json:"control_id"`
	ServerID  int64      `json:"server_id"`
	Reason    string     `json:"reason"`
	Owner     PersonRef  `json:"owner"`
	ExpiresAt time.Time  `json:"expires_at"`
	CreatedAt time.Time  `json:"created_at"`
	CreatedBy PersonRef  `json:"created_by"`
	State     string     `json:"state"`
	RevokedAt *time.Time `json:"revoked_at"`
	RevokedBy *PersonRef `json:"revoked_by"`
}

// NewException is the input to CreateException.
type NewException struct {
	ControlID   string
	ServerID    int64
	Reason      string
	OwnerUserID int64
	ExpiresAt   string
}

// CreateException validates and creates an exception for one control on one
// server, revoking any expired open exception for the same key in one
// transaction.
func (s *Service) CreateException(ctx context.Context, project, taskID int64, in NewException) (ControlException, error) {
	for attempt := 0; attempt < 3; attempt++ {
		exc, err := s.createExceptionOnce(ctx, project, taskID, in)
		if err == nil || !isSQLiteBusy(err) || attempt == 2 {
			return exc, err
		}
		select {
		case <-ctx.Done():
			return ControlException{}, ctx.Err()
		case <-time.After(time.Duration(attempt+1) * 10 * time.Millisecond):
		}
	}
	return ControlException{}, fmt.Errorf("create exception retries exhausted")
}

func (s *Service) createExceptionOnce(ctx context.Context, project, taskID int64, in NewException) (ControlException, error) {
	_, cat, err := s.taskCatalog(ctx, project, taskID)
	if err != nil {
		return ControlException{}, err
	}
	if cat == nil {
		return ControlException{}, ErrTaskHasNoCatalog
	}
	if !cat.Has(in.ControlID) {
		return ControlException{}, ErrControlNotInCatalog
	}
	if err := s.ensureServer(ctx, project, in.ServerID); err != nil {
		return ControlException{}, err
	}
	selected, err := s.serverSelectedByTask(ctx, project, taskID, in.ServerID)
	if err != nil {
		return ControlException{}, err
	}
	if !selected {
		return ControlException{}, ErrServerNotSelected
	}
	reason, err := cleanExceptionReason(in.Reason)
	if err != nil {
		return ControlException{}, err
	}
	owner, err := s.findProjectMember(ctx, project, in.OwnerUserID)
	if err != nil {
		return ControlException{}, err
	}

	now := s.now().UTC()
	exp, err := parseExceptionExpiry(in.ExpiresAt, now)
	if err != nil {
		return ControlException{}, err
	}
	nowStamp := now.Truncate(time.Second).Format(time.RFC3339)
	expStamp := exp.UTC().Format(time.RFC3339)
	if expStamp <= nowStamp {
		return ControlException{}, ErrExceptionExpiryInvalid
	}

	actor := audit.ActorOf(ctx)
	var actorID any
	if actor.UserID != 0 {
		actorID = actor.UserID
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ControlException{}, fmt.Errorf("begin create exception: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var (
		openID     int64
		openExpStr string
	)
	err = tx.QueryRowContext(ctx, `SELECT id, expires_at
		FROM control_exceptions
		WHERE project_id = ? AND task_id = ? AND control_id = ? AND server_id = ? AND revoked_at IS NULL`,
		project, taskID, in.ControlID, in.ServerID).Scan(&openID, &openExpStr)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return ControlException{}, fmt.Errorf("check open exception: %w", err)
	}
	if err == nil {
		openExp, perr := time.Parse(time.RFC3339, openExpStr)
		if perr != nil {
			return ControlException{}, fmt.Errorf("parse open exception expires_at: %w", perr)
		}
		if openExp.After(now) {
			return ControlException{}, ErrExceptionAlreadyActive
		}
		if _, err := tx.ExecContext(ctx, `UPDATE control_exceptions
			SET revoked_by = ?, revoked_at = ?
			WHERE id = ? AND project_id = ?`, actorID, nowStamp, openID, project); err != nil {
			return ControlException{}, fmt.Errorf("revoke expired exception %d: %w", openID, err)
		}
		if err := audit.Record(ctx, tx, audit.Event{
			ProjectID: project, Action: "control_exception.revoked", SubjectType: "task",
			SubjectID: taskID, SubjectName: in.ControlID,
			Changes: audit.Changes{
				"exception_id": {nil, openID}, "control_id": {nil, in.ControlID},
				"server_id": {nil, in.ServerID}, "revoked_at": {nil, nowStamp},
			}, At: now,
		}); err != nil {
			return ControlException{}, err
		}
	}

	res, err := tx.ExecContext(ctx, `INSERT INTO control_exceptions
		(project_id, task_id, control_id, server_id, reason, owner_user_id, expires_at, created_by, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		project, taskID, in.ControlID, in.ServerID, reason, owner.ID, expStamp, actorID, nowStamp)
	if err != nil {
		if isUniqueConstraint(err) {
			return ControlException{}, ErrExceptionAlreadyActive
		}
		return ControlException{}, fmt.Errorf("insert control exception: %w", err)
	}
	excID, err := res.LastInsertId()
	if err != nil {
		return ControlException{}, fmt.Errorf("exception id: %w", err)
	}
	if err := audit.Record(ctx, tx, audit.Event{
		ProjectID:   project,
		Action:      "control_exception.created",
		SubjectType: "task",
		SubjectID:   taskID,
		SubjectName: in.ControlID,
		Changes: audit.Changes{
			"exception_id":  {nil, excID},
			"control_id":    {nil, in.ControlID},
			"server_id":     {nil, in.ServerID},
			"owner_user_id": {nil, owner.ID},
			"expires_at":    {nil, expStamp},
		},
		At: now,
	}); err != nil {
		return ControlException{}, err
	}
	created, err := scanExceptionRow(ctx, tx, project, taskID, excID, now)
	if err != nil {
		return ControlException{}, err
	}
	if err := tx.Commit(); err != nil {
		return ControlException{}, fmt.Errorf("commit create exception: %w", err)
	}
	return created, nil
}

// RevokeException revokes an exception on taskID in project. An already
// revoked exception returns the stored row and writes nothing.
func (s *Service) RevokeException(ctx context.Context, project, taskID, exceptionID int64) (ControlException, error) {
	if _, _, err := s.taskCatalog(ctx, project, taskID); err != nil {
		return ControlException{}, err
	}
	now := s.now().UTC()
	nowStamp := now.Truncate(time.Second).Format(time.RFC3339)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ControlException{}, fmt.Errorf("begin revoke exception: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	exc, err := scanExceptionRow(ctx, tx, project, taskID, exceptionID, now)
	if err != nil {
		return ControlException{}, err
	}
	if exc.RevokedAt != nil {
		return exc, nil
	}

	actor := audit.ActorOf(ctx)
	var actorID any
	if actor.UserID != 0 {
		actorID = actor.UserID
	}
	if _, err := tx.ExecContext(ctx, `UPDATE control_exceptions
		SET revoked_by = ?, revoked_at = ?
		WHERE id = ? AND project_id = ? AND task_id = ?`,
		actorID, nowStamp, exceptionID, project, taskID); err != nil {
		return ControlException{}, fmt.Errorf("revoke exception %d: %w", exceptionID, err)
	}
	if err := audit.Record(ctx, tx, audit.Event{
		ProjectID:   project,
		Action:      "control_exception.revoked",
		SubjectType: "task",
		SubjectID:   taskID,
		SubjectName: exc.ControlID,
		Changes: audit.Changes{
			"exception_id": {nil, exceptionID},
			"control_id":   {nil, exc.ControlID},
			"server_id":    {nil, exc.ServerID},
			"revoked_at":   {nil, nowStamp},
		},
		At: now,
	}); err != nil {
		return ControlException{}, err
	}
	updated, err := scanExceptionRow(ctx, tx, project, taskID, exceptionID, now)
	if err != nil {
		return ControlException{}, err
	}
	if err := tx.Commit(); err != nil {
		return ControlException{}, fmt.Errorf("commit revoke exception: %w", err)
	}
	return updated, nil
}

// ListExceptions returns all exceptions for taskID in project, newest first.
func (s *Service) ListExceptions(ctx context.Context, project, taskID int64) ([]ControlException, error) {
	if _, _, err := s.taskCatalog(ctx, project, taskID); err != nil {
		return nil, err
	}
	now := s.now().UTC()
	rows, err := s.q.QueryContext(ctx, exceptionSelect+`
		WHERE ce.project_id = ? AND ce.task_id = ?
		ORDER BY ce.created_at DESC, ce.id DESC`, project, taskID)
	if err != nil {
		return nil, fmt.Errorf("list exceptions for task %d: %w", taskID, err)
	}
	defer rows.Close()
	out := []ControlException{}
	for rows.Next() {
		exc, err := scanException(rows, now)
		if err != nil {
			return nil, fmt.Errorf("scan exception for task %d: %w", taskID, err)
		}
		out = append(out, exc)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list exceptions for task %d: %w", taskID, err)
	}
	return out, nil
}

func (s *Service) activeExceptionsForServer(ctx context.Context, project, taskID, serverID int64, now time.Time) (map[string]ControlException, error) {
	rows, err := s.q.QueryContext(ctx, exceptionSelect+`
		WHERE ce.project_id = ? AND ce.task_id = ? AND ce.server_id = ?
			AND ce.revoked_at IS NULL AND ce.expires_at > ?`,
		project, taskID, serverID, now.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, fmt.Errorf("read active exceptions for task %d server %d: %w", taskID, serverID, err)
	}
	defer rows.Close()
	out := map[string]ControlException{}
	for rows.Next() {
		exc, err := scanException(rows, now)
		if err != nil {
			return nil, fmt.Errorf("scan active exception: %w", err)
		}
		if exc.State == ExceptionStateActive {
			out[exc.ControlID] = exc
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read active exceptions for task %d server %d: %w", taskID, serverID, err)
	}
	return out, nil
}

const exceptionSelect = `SELECT ce.id, ce.control_id, ce.server_id, ce.reason,
	ce.owner_user_id, uo.display_name,
	ce.expires_at, ce.created_at,
	ce.created_by, uc.display_name,
	ce.revoked_at, ce.revoked_by, COALESCE(ur.display_name, '')
	FROM control_exceptions ce
	JOIN users uo ON uo.id = ce.owner_user_id
	JOIN users uc ON uc.id = ce.created_by
	LEFT JOIN users ur ON ur.id = ce.revoked_by`

func scanExceptionRow(ctx context.Context, q querier, project, taskID, exceptionID int64, now time.Time) (ControlException, error) {
	row := q.QueryRowContext(ctx, exceptionSelect+`
		WHERE ce.id = ? AND ce.project_id = ? AND ce.task_id = ?`, exceptionID, project, taskID)
	exc, err := scanException(row, now)
	if errors.Is(err, sql.ErrNoRows) {
		return ControlException{}, ErrExceptionNotFound
	}
	if err != nil {
		return ControlException{}, fmt.Errorf("read exception %d: %w", exceptionID, err)
	}
	return exc, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanException(s rowScanner, now time.Time) (ControlException, error) {
	var (
		exc                ControlException
		expStr, createdStr string
		revokedAtStr       sql.NullString
		revokedByID        sql.NullInt64
		revokedByName      string
	)
	if err := s.Scan(
		&exc.ID, &exc.ControlID, &exc.ServerID, &exc.Reason,
		&exc.Owner.ID, &exc.Owner.Name,
		&expStr, &createdStr,
		&exc.CreatedBy.ID, &exc.CreatedBy.Name,
		&revokedAtStr, &revokedByID, &revokedByName,
	); err != nil {
		return ControlException{}, err
	}
	exp, err := time.Parse(time.RFC3339, expStr)
	if err != nil {
		return ControlException{}, fmt.Errorf("parse expires_at: %w", err)
	}
	created, err := time.Parse(time.RFC3339, createdStr)
	if err != nil {
		return ControlException{}, fmt.Errorf("parse created_at: %w", err)
	}
	exc.ExpiresAt = exp.UTC()
	exc.CreatedAt = created.UTC()
	if revokedAtStr.Valid {
		rev, err := time.Parse(time.RFC3339, revokedAtStr.String)
		if err != nil {
			return ControlException{}, fmt.Errorf("parse revoked_at: %w", err)
		}
		revUTC := rev.UTC()
		exc.RevokedAt = &revUTC
		exc.RevokedBy = &PersonRef{ID: revokedByID.Int64, Name: revokedByName}
		exc.State = ExceptionStateRevoked
	} else if !exc.ExpiresAt.After(now) {
		exc.State = ExceptionStateExpired
	} else {
		exc.State = ExceptionStateActive
	}
	return exc, nil
}

func (s *Service) serverSelectedByTask(ctx context.Context, project, taskID, serverID int64) (bool, error) {
	var one int
	err := s.q.QueryRowContext(ctx, `SELECT 1
		FROM servers s
		JOIN server_groups sg ON sg.server_id = s.id
		JOIN task_pins tp ON tp.environment_id = s.environment_id AND tp.group_name = sg.name
		WHERE tp.task_id = ? AND s.project_id = ? AND s.id = ? AND s.in_inventory = 1
		LIMIT 1`, taskID, project, serverID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check task pins for server %d: %w", serverID, err)
	}
	return true, nil
}

func (s *Service) findProjectMember(ctx context.Context, project, userID int64) (Member, error) {
	if s.members == nil || userID < 1 {
		return Member{}, ErrExceptionOwnerNotMember
	}
	list, err := s.members.Members(ctx, project)
	if err != nil {
		return Member{}, fmt.Errorf("read members of project %d: %w", project, err)
	}
	for _, m := range list {
		if m.ID == userID {
			return m, nil
		}
	}
	return Member{}, ErrExceptionOwnerNotMember
}

func cleanExceptionReason(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", &FieldError{Field: "reason", Message: "reason must be valid UTF-8 text."}
	}
	for _, r := range raw {
		if unicode.IsControl(r) && r != '\n' {
			return "", &FieldError{Field: "reason", Message: "reason may not contain control characters."}
		}
	}
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) < 1 || len(trimmed) > maxExceptionReasonBytes {
		return "", &FieldError{Field: "reason", Message: fmt.Sprintf("reason must be 1 to %d bytes.", maxExceptionReasonBytes)}
	}
	return trimmed, nil
}

func isUniqueConstraint(err error) bool {
	var se *sqlite.Error
	return errors.As(err, &se) && se.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE
}

func isSQLiteBusy(err error) bool {
	var se *sqlite.Error
	if !errors.As(err, &se) {
		return false
	}
	return se.Code() == sqlite3.SQLITE_BUSY || se.Code() == sqlite3.SQLITE_LOCKED
}

func parseExceptionExpiry(raw string, now time.Time) (time.Time, error) {
	exp, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, ErrExceptionExpiryInvalid
	}
	if !exp.After(now) || exp.After(now.Add(maxExceptionDays*24*time.Hour)) {
		return time.Time{}, ErrExceptionExpiryInvalid
	}
	return exp.UTC(), nil
}
