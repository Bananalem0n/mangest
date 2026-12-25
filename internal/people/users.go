package people

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"mangest/internal/access"
	"mangest/internal/audit"
)

// NewUser is the body of POST /api/users. It holds no password: no call
// takes one in this slice.
type NewUser struct {
	Email       string
	DisplayName string
	IsOwner     bool
}

// UserChange is the body of PATCH /api/users/{id}. A nil field is left as
// it is. The email cannot be changed.
type UserChange struct {
	DisplayName *string
	IsOwner     *bool
	Disabled    *bool
}

// cleanEmail checks email against the contract's rule and returns it in
// lower case, the form it is stored and compared in.
func cleanEmail(email string) (string, *FieldError) {
	switch n := utf8.RuneCountInString(email); {
	case !utf8.ValidString(email):
		return "", fieldError("email", "email must be valid UTF-8 text.")
	case n == 0:
		return "", fieldError("email", "email is required. Give the person's email address, such as sari@example.test.")
	case n > MaxEmail:
		return "", fieldError("email", "email is %d characters long; it may be at most %d.", n, MaxEmail)
	}
	local, domain, _ := strings.Cut(email, "@")
	if strings.Count(email, "@") != 1 || local == "" || domain == "" {
		return "", fieldError("email", "email must hold one @ with text on both sides, such as sari@example.test.")
	}
	if strings.IndexFunc(email, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return "", fieldError("email", "email may not hold a space, a tab or a line break.")
	}
	return strings.ToLower(email), nil
}

// Users returns every account, disabled ones too, ordered by id.
func (s *Service) Users(ctx context.Context) ([]access.Person, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+access.PersonColumns+` FROM users ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	defer rows.Close()
	out := []access.Person{}
	for rows.Next() {
		p, err := access.ScanPerson(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	return out, nil
}

// User returns one account, or ErrUserNotFound.
func (s *Service) User(ctx context.Context, id int64) (access.Person, error) {
	return getUser(ctx, s.db, id)
}

func getUser(ctx context.Context, q querier, id int64) (access.Person, error) {
	p, err := access.ScanPerson(q.QueryRowContext(ctx, `SELECT `+access.PersonColumns+` FROM users WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return access.Person{}, ErrUserNotFound
	}
	return p, err
}

// CreateUser validates in and records the account, with no password, and
// the event user.created, which belongs to no project. Errors:
// *FieldError, *NameTakenError for the email.
func (s *Service) CreateUser(ctx context.Context, in NewUser) (access.Person, error) {
	email, ferr := cleanEmail(in.Email)
	if ferr != nil {
		return access.Person{}, ferr
	}
	name, ferr := cleanName("display_name", in.DisplayName, MaxDisplayName, "person")
	if ferr != nil {
		return access.Person{}, ferr
	}
	p := access.Person{Email: email, DisplayName: name, IsOwner: in.IsOwner, CreatedAt: s.stamp()}
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO users (email, display_name, is_owner, created_at) VALUES (?, ?, ?, ?)`,
			p.Email, p.DisplayName, p.IsOwner, p.CreatedAt.Format(time.RFC3339))
		if isUniqueViolation(err) {
			return &NameTakenError{Field: "email", Value: p.Email}
		}
		if err != nil {
			return fmt.Errorf("insert user: %w", err)
		}
		if p.ID, err = res.LastInsertId(); err != nil {
			return fmt.Errorf("insert user: %w", err)
		}
		// An owner is made rarely and matters, so the trail says so.
		changes := audit.Changes{}
		changes.Note("is_owner", false, p.IsOwner)
		return audit.Record(ctx, tx, audit.Event{Action: "user.created", SubjectType: "user",
			SubjectID: p.ID, SubjectName: p.DisplayName, Changes: changes, At: p.CreatedAt})
	})
	if err != nil {
		return access.Person{}, err
	}
	return p, nil
}

// UpdateUser changes the fields in ch that are not nil and records the
// event user.updated with the fields that changed, or nothing when nothing
// changed. Taking away the owner mark of the only owner who can act, or
// disabling them, is ErrLastOwner. Errors: ErrUserNotFound, *FieldError,
// ErrLastOwner.
func (s *Service) UpdateUser(ctx context.Context, id int64, ch UserChange) (access.Person, error) {
	if ch.DisplayName != nil {
		name, ferr := cleanName("display_name", *ch.DisplayName, MaxDisplayName, "person")
		if ferr != nil {
			return access.Person{}, ferr
		}
		ch.DisplayName = &name
	}
	var p access.Person
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		before, err := getUser(ctx, tx, id)
		if err != nil {
			return err
		}
		p = before
		if ch.DisplayName != nil {
			p.DisplayName = *ch.DisplayName
		}
		if ch.IsOwner != nil {
			p.IsOwner = *ch.IsOwner
		}
		if ch.Disabled != nil {
			p.Disabled = *ch.Disabled
		}
		changes := audit.Changes{}
		changes.Note("display_name", before.DisplayName, p.DisplayName)
		changes.Note("is_owner", before.IsOwner, p.IsOwner)
		changes.Note("disabled", before.Disabled, p.Disabled)
		if len(changes) == 0 {
			return nil
		}
		// The transaction holds the write lock from its start, so no other
		// change of an owner can slip between this count and the update.
		if before.Owner() && !p.Owner() {
			var owners int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE is_owner = 1 AND disabled_at IS NULL`).Scan(&owners); err != nil {
				return fmt.Errorf("count owners: %w", err)
			}
			if owners <= 1 {
				return ErrLastOwner
			}
		}
		// A person disabled before keeps the time it was first done.
		if _, err := tx.ExecContext(ctx, `UPDATE users SET display_name = ?, is_owner = ?,
			disabled_at = CASE WHEN ? THEN COALESCE(disabled_at, ?) END WHERE id = ?`,
			p.DisplayName, p.IsOwner, p.Disabled, s.stamp().Format(time.RFC3339), id); err != nil {
			return fmt.Errorf("update user %d: %w", id, err)
		}
		if p.Disabled {
			if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, id); err != nil {
				return fmt.Errorf("revoke sessions of user %d: %w", id, err)
			}
		}
		return audit.Record(ctx, tx, audit.Event{Action: "user.updated", SubjectType: "user",
			SubjectID: id, SubjectName: p.DisplayName, Changes: changes, At: s.now()})
	})
	if err != nil {
		return access.Person{}, err
	}
	return p, nil
}
