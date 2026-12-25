// Package people keeps accounts, groups of people, and who has which role
// in a project (docs/api-slice-2.md, section People and groups). It keeps
// the records and their events; whether the acting person may change them
// is internal/access's to say. The caller asks it first, and a write to a
// group asks it again inside its own transaction, through the
// access.GroupCheck it is given.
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

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"mangest/internal/access"
	"mangest/internal/audit"
	"mangest/internal/store"
)

var (
	// ErrUserNotFound means no account has the id.
	ErrUserNotFound = errors.New("no such user")
	// ErrGroupNotFound means no group has the id, or the group is another
	// project's own group, which this project cannot use.
	ErrGroupNotFound = errors.New("no such group")
	// ErrLastOwner means the change would leave mangest with no owner who
	// can act.
	ErrLastOwner = errors.New("the only owner")
)

// NameTakenError means another record has the value of Field: a user's
// email, or the slug a group's name makes.
type NameTakenError struct {
	Field string
	Value string
}

func (e *NameTakenError) Error() string { return fmt.Sprintf("%s %q is taken", e.Field, e.Value) }

// FieldError is a field that is missing or breaks its rule.
type FieldError struct {
	Field   string
	Message string
}

func (e *FieldError) Error() string { return e.Field + ": " + e.Message }

func fieldError(field, format string, args ...any) *FieldError {
	return &FieldError{Field: field, Message: fmt.Sprintf(format, args...)}
}

// Rules from docs/api-slice-2.md.
const (
	MaxEmail       = 254
	MaxDisplayName = 80
	MaxGroupName   = 80
)

// Config is what a Service needs besides the database.
type Config struct {
	// Now gives the current time. Nil means time.Now.
	Now func() time.Time
}

// Service keeps people, groups and roles.
type Service struct {
	db  *sql.DB
	now func() time.Time
}

// New returns a Service keeping records in db, which must have the schema
// from the store's migrations.
func New(db *sql.DB, cfg Config) *Service {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Service{db: db, now: cfg.Now}
}

// stamp is the time a record is made or changed, as the database keeps it.
func (s *Service) stamp() time.Time { return s.now().UTC().Truncate(time.Second) }

// cleanName removes spaces at both ends of name and checks it is 1 to
// limit characters with no control character, as a project's name is.
func cleanName(field, name string, limit int, what string) (string, *FieldError) {
	name = strings.Trim(name, " ")
	switch n := utf8.RuneCountInString(name); {
	case !utf8.ValidString(name):
		return "", fieldError(field, "%s must be valid UTF-8 text.", field)
	case n == 0:
		return "", fieldError(field, "%s is required. Give the %s a name.", field, what)
	case n > limit:
		return "", fieldError(field, "%s is %d characters long; it may be at most %d.", field, n, limit)
	}
	if strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return "", fieldError(field, "%s may not hold a control character such as a tab or a line break.", field)
	}
	return name, nil
}

// actorID is the user who makes a change, for an added_by or created_by
// column.
func actorID(ctx context.Context) int64 {
	if id := audit.ActorOf(ctx).UserID; id != 0 {
		return id
	}
	return store.AdminUserID
}

// querier is a database or a transaction.
type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// inTx runs f in one transaction, committed when f returns nil and rolled
// back otherwise, so a change and its events are kept or lost together.
// The database begins every transaction with the write lock, so what f
// reads stays true until the commit.
func (s *Service) inTx(ctx context.Context, f func(*sql.Tx) error) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() {
		if err != nil {
			if rerr := tx.Rollback(); rerr != nil && !errors.Is(rerr, sql.ErrTxDone) {
				err = errors.Join(err, fmt.Errorf("roll back: %w", rerr))
			}
		}
	}()
	if err = f(tx); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

func isUniqueViolation(err error) bool {
	var se *sqlite.Error
	return errors.As(err, &se) && se.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE
}

// errNoCheck refuses a write to a group that was given no check, so none
// can skip internal/access.
var errNoCheck = errors.New("people: a change to a group needs the check of internal/access")

// mayKeep runs allowed for a group of project inside the write's own
// transaction, before the write changes anything.
func mayKeep(ctx context.Context, tx *sql.Tx, allowed access.GroupCheck, project int64) error {
	if allowed == nil {
		return errNoCheck
	}
	return allowed(ctx, tx, project)
}

// roleOrNil is a role as an event's changes hold it: its word, or nil for
// no role.
func roleOrNil(r access.Role) any {
	if r == access.None {
		return nil
	}
	return r.String()
}

// parseRole reads a role the database holds.
func parseRole(name string) (access.Role, error) {
	r, ok := access.ParseRole(name)
	if !ok {
		return access.None, fmt.Errorf("%q is not a role", name)
	}
	return r, nil
}
