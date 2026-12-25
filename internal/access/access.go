// Package access answers every question of the form "what may this person
// do here" (docs/api-slice-2.md, sections "Who is asking" and "Who may call
// what"). No handler works a role out by itself.
package access

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"time"

	"mangest/internal/store"
)

// Role is a person's role in a project. The order matters: a higher role
// may do everything a lower one may.
type Role int

const (
	// None means the person has no role, and the project is not found.
	None Role = iota
	Viewer
	Operator
	Admin
)

var roleNames = map[Role]string{Viewer: "viewer", Operator: "operator", Admin: "admin"}

// String is the role's word in the contract, or "" for None.
func (r Role) String() string { return roleNames[r] }

// MarshalText writes the role's word.
func (r Role) MarshalText() ([]byte, error) {
	name, ok := roleNames[r]
	if !ok {
		return nil, fmt.Errorf("access: role %d has no name", int(r))
	}
	return []byte(name), nil
}

// ParseRole reads a role's word.
func ParseRole(s string) (Role, bool) {
	for r, name := range roleNames {
		if name == s {
			return r, true
		}
	}
	return None, false
}

// NeedsOwner is the details.needs of a call only an owner may make.
const NeedsOwner = "owner"

var (
	// ErrProjectNotFound means the project does not exist or the person
	// has no role in it. The two are answered alike, so a person cannot
	// learn which projects exist.
	ErrProjectNotFound = errors.New("access: no such project")
	// ErrNoPerson means the acting person has no account.
	ErrNoPerson = errors.New("access: the acting person has no account")
)

// ForbiddenError means the person's role does not allow the call.
type ForbiddenError struct {
	// Needs is "operator", "admin" or "owner".
	Needs string
}

func (e *ForbiddenError) Error() string { return "access: the call needs " + e.Needs }

// Person is an account, as the contract's user object shows it.
type Person struct {
	ID          int64     `json:"id"`
	Email       string    `json:"email"`
	DisplayName string    `json:"display_name"`
	IsOwner     bool      `json:"is_owner"`
	Disabled    bool      `json:"disabled"`
	CreatedAt   time.Time `json:"created_at"`
}

// Owner reports whether p has an owner's rights: the mark, and not
// disabled, since a disabled person has no rights anywhere.
func (p Person) Owner() bool { return p.IsOwner && !p.Disabled }

// Identify finds the id of the person who makes a request.
type Identify func(r *http.Request) (userID int64, err error)

// FirstUser is the Identify of this slice, which has no sign-in: every
// request acts as user 1, the owner migration 0006 creates.
func FirstUser(*http.Request) (int64, error) { return store.AdminUserID, nil }

// Config is what a Service needs besides the database.
type Config struct {
	// Identify finds the acting person. Nil means FirstUser. Tests replace
	// it to act as someone else; sign-in will replace it for good.
	Identify Identify
}

// Service looks up people and their roles.
type Service struct {
	db       *sql.DB
	identify Identify
}

// New returns a Service reading db, which must have the schema from the
// store's migrations.
func New(db *sql.DB, cfg Config) *Service {
	if cfg.Identify == nil {
		cfg.Identify = FirstUser
	}
	return &Service{db: db, identify: cfg.Identify}
}

// Acting returns the person who makes r.
func (s *Service) Acting(r *http.Request) (Person, error) {
	id, err := s.identify(r)
	if err != nil {
		return Person{}, fmt.Errorf("access: find the acting person: %w", err)
	}
	return s.Person(r.Context(), id)
}

// Querier is a database or a transaction. A check that a write makes
// inside its own transaction reads through it, so the answer and the write
// see the same records.
type Querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// Person returns the account with id, or ErrNoPerson.
func (s *Service) Person(ctx context.Context, id int64) (Person, error) {
	return personIn(ctx, s.db, id)
}

func personIn(ctx context.Context, q Querier, id int64) (Person, error) {
	p, err := ScanPerson(q.QueryRowContext(ctx, `SELECT `+PersonColumns+` FROM users WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Person{}, fmt.Errorf("%w: user %d", ErrNoPerson, id)
	}
	if err != nil {
		return Person{}, fmt.Errorf("access: %w", err)
	}
	return p, nil
}

// PersonColumns are the columns of users that ScanPerson reads, in its
// order.
const PersonColumns = `id, email, display_name, is_owner, created_at, disabled_at`

// ScanPerson reads a row of PersonColumns. sql.ErrNoRows passes through
// unwrapped.
func ScanPerson(row interface{ Scan(...any) error }) (Person, error) {
	var (
		p        Person
		created  string
		disabled sql.NullString
	)
	if err := row.Scan(&p.ID, &p.Email, &p.DisplayName, &p.IsOwner, &created, &disabled); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Person{}, err
		}
		return Person{}, fmt.Errorf("read user: %w", err)
	}
	p.Disabled = disabled.Valid
	var err error
	if p.CreatedAt, err = time.Parse(time.RFC3339, created); err != nil {
		return Person{}, fmt.Errorf("user %d: created_at: %w", p.ID, err)
	}
	return p, nil
}

// GroupCounts is true for a row pg of project_groups joined to its group
// g when the group's role counts: a shared group anywhere, a project's own
// group only in its own project. The calls never give an own group a role
// elsewhere, and every reader of roles applies this too, to make sure.
const GroupCounts = `(g.project_id IS NULL OR g.project_id = pg.project_id)`

// roleRows lists (project, role) for every role p has by name and through
// a group, in every project.
const roleRows = `
	SELECT project_id, role FROM project_members WHERE user_id = ?1
	UNION ALL
	SELECT pg.project_id, pg.role FROM project_groups pg
	JOIN user_group_members m ON m.group_id = pg.group_id
	JOIN user_groups g ON g.id = pg.group_id
	WHERE m.user_id = ?1 AND ` + GroupCounts

// Projects returns p's role in each project where p has one. An owner is
// an admin in every project; a disabled person has no role anywhere.
func (s *Service) Projects(ctx context.Context, p Person) (map[int64]Role, error) {
	roles := map[int64]Role{}
	if p.Disabled {
		return roles, nil
	}
	if p.IsOwner {
		rows, err := s.db.QueryContext(ctx, `SELECT id FROM projects`)
		if err != nil {
			return nil, fmt.Errorf("access: list projects: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return nil, fmt.Errorf("access: list projects: %w", err)
			}
			roles[id] = Admin
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("access: list projects: %w", err)
		}
		return roles, nil
	}
	rows, err := s.db.QueryContext(ctx, roleRows, p.ID)
	if err != nil {
		return nil, fmt.Errorf("access: roles of user %d: %w", p.ID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			project int64
			name    string
		)
		if err := rows.Scan(&project, &name); err != nil {
			return nil, fmt.Errorf("access: roles of user %d: %w", p.ID, err)
		}
		r, ok := ParseRole(name)
		if !ok {
			return nil, fmt.Errorf("access: user %d has role %q in project %d, which is not a role", p.ID, name, project)
		}
		roles[project] = max(roles[project], r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("access: roles of user %d: %w", p.ID, err)
	}
	return roles, nil
}

// Role returns p's role in project: the highest of the role given to them
// by name and the roles of the groups they are in. An owner is an admin in
// every project. None for a disabled person and for a project that does
// not exist.
func (s *Service) Role(ctx context.Context, p Person, project int64) (Role, error) {
	return roleIn(ctx, s.db, p, project)
}

func roleIn(ctx context.Context, q Querier, p Person, project int64) (Role, error) {
	if p.Disabled {
		return None, nil
	}
	var exists bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM projects WHERE id = ?)`, project).Scan(&exists); err != nil {
		return None, fmt.Errorf("access: look up project %d: %w", project, err)
	}
	if !exists {
		return None, nil
	}
	if p.IsOwner {
		return Admin, nil
	}
	rows, err := q.QueryContext(ctx, `SELECT role FROM (`+roleRows+`) WHERE project_id = ?2`, p.ID, project)
	if err != nil {
		return None, fmt.Errorf("access: role of user %d in project %d: %w", p.ID, project, err)
	}
	defer rows.Close()
	role := None
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return None, fmt.Errorf("access: role of user %d in project %d: %w", p.ID, project, err)
		}
		r, ok := ParseRole(name)
		if !ok {
			return None, fmt.Errorf("access: user %d has role %q in project %d, which is not a role", p.ID, name, project)
		}
		role = max(role, r)
	}
	if err := rows.Err(); err != nil {
		return None, fmt.Errorf("access: role of user %d in project %d: %w", p.ID, project, err)
	}
	return role, nil
}

// Require returns p's role in project when it is need or higher.
// Otherwise it returns ErrProjectNotFound when p has no role there, and a
// *ForbiddenError naming need when the role is too low.
func (s *Service) Require(ctx context.Context, p Person, project int64, need Role) (Role, error) {
	if need == None {
		return None, errors.New("access: a call must need at least the viewer role")
	}
	role, err := s.Role(ctx, p, project)
	if err != nil {
		return None, err
	}
	if role == None {
		return None, ErrProjectNotFound
	}
	if role < need {
		return role, &ForbiddenError{Needs: need.String()}
	}
	return role, nil
}

// RequireOwner returns nil when p is an owner, and a *ForbiddenError
// naming the owner otherwise.
func RequireOwner(p Person) error {
	if !p.Owner() {
		return &ForbiddenError{Needs: NeedsOwner}
	}
	return nil
}
