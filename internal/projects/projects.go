// Package projects keeps projects and their environments
// (docs/api-slice-2.md, sections Projects and Environments). A project is
// the wall between teams; an environment is a name its admins choose and
// one switch, protected.
package projects

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"mangest/internal/audit"
	"mangest/internal/store"
)

var (
	// ErrNotFound means no project has the id.
	ErrNotFound = errors.New("no such project")
	// ErrEnvironmentNotFound means the project has no environment with
	// the id.
	ErrEnvironmentNotFound = errors.New("no such environment")
)

// NameTakenError means another record has the value of Field: a project's
// slug, or an environment's name in its project.
type NameTakenError struct {
	Field string
	Value string
}

func (e *NameTakenError) Error() string { return fmt.Sprintf("%s %q is taken", e.Field, e.Value) }

// InUseError means an environment cannot be deleted because something uses
// it.
type InUseError struct {
	Servers int
	Sources int
}

func (e *InUseError) Error() string {
	return fmt.Sprintf("environment used by %d servers and %d followed files", e.Servers, e.Sources)
}

// FieldError is a field that is missing or breaks its rule.
type FieldError struct {
	Field   string
	Message string
}

func (e *FieldError) Error() string { return e.Field + ": " + e.Message }

func fieldError(field, format string, args ...any) *FieldError {
	return &FieldError{Field: field, Message: fmt.Sprintf(format, args...)}
}

// Project is a project, without the acting person's role, which the API
// adds.
type Project struct {
	ID                 int64     `json:"id"`
	Slug               string    `json:"slug"`
	Name               string    `json:"name"`
	Description        string    `json:"description"`
	AdminsManageGroups bool      `json:"admins_manage_groups"`
	CreatedAt          time.Time `json:"created_at"`
	// EmergencyStop is nil while the stop is off; the revision is kept
	// either way (emergency.go).
	EmergencyStop         *EmergencyStop `json:"emergency_stop"`
	EmergencyStopRevision int64          `json:"emergency_stop_revision"`
}

// Environment is one of a project's environments.
type Environment struct {
	ID              int64  `json:"id"`
	Name            string `json:"name"`
	Protected       bool   `json:"protected"`
	RequireApproval bool   `json:"require_approval"`
	Position        int64  `json:"position"`
	// WhileReviewPending, ReviewBy and PolicyVersion are of
	// docs/api-execution.md, 8.7 and 19: what an approved schedule does while
	// newer content waits for review (continue or suspend), who may approve
	// (second_person or self), and the counter every binding holds.
	WhileReviewPending string `json:"while_review_pending"`
	ReviewBy           string `json:"review_by"`
	PolicyVersion      int64  `json:"policy_version"`
}

// The words of while_review_pending and review_by.
const (
	WhileReviewContinue = "continue"
	WhileReviewSuspend  = "suspend"
	ReviewBySecond      = "second_person"
	ReviewBySelf        = "self"
)

// Rules from docs/api-slice-2.md.
const (
	MaxProjectName     = 80
	MaxEnvironmentName = 60
	// DefaultEnvironment is the one environment a new project starts with.
	DefaultEnvironment = "default"
)

var slugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// Config is what a Service needs besides the database.
type Config struct {
	// Now gives the current time. Nil means time.Now.
	Now func() time.Time
}

// Service keeps projects and environments.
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

// NewProject is the body of POST /api/projects.
type NewProject struct {
	Name string
	// Slug is nil when it was not sent, to make one from Name. A slug that
	// is sent is checked as it is, so "" is refused.
	Slug        *string
	Description string
}

// ProjectChange is the body of PATCH /api/projects/{id}. A nil field is
// left as it is.
type ProjectChange struct {
	Name               *string
	Description        *string
	AdminsManageGroups *bool
}

// cleanName removes spaces at both ends of name and checks it is 1 to max
// characters with no control character.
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

// MakeSlug makes a slug from a name the way docs/api-slice-2.md says: lower
// case, each run of other characters becomes "-", and "-" is trimmed from
// both ends. It is cut to 63 characters. It is "" when name has no letter
// or digit a slug may hold.
func MakeSlug(name string) string {
	var b strings.Builder
	dash := false
	for _, c := range strings.ToLower(name) {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteRune(c)
			continue
		}
		dash = true
	}
	slug := b.String()
	if len(slug) > 63 {
		slug = strings.TrimRight(slug[:63], "-")
	}
	return slug
}

// Create validates in and records the project with one environment,
// DefaultEnvironment, not protected, and the event project.created.
// Errors: *FieldError, *NameTakenError for the slug.
func (s *Service) Create(ctx context.Context, in NewProject) (Project, error) {
	name, ferr := cleanName("name", in.Name, MaxProjectName, "project")
	if ferr != nil {
		return Project{}, ferr
	}
	var slug string
	if in.Slug == nil {
		slug = MakeSlug(name)
		if slug == "" {
			return Project{}, fieldError("slug", "slug is required for this name: it has no letter or digit to make one from. Send a slug such as field-sites.")
		}
	} else if slug = *in.Slug; !slugPattern.MatchString(slug) {
		return Project{}, fieldError("slug", "slug may hold only lowercase letters, digits and hyphens, must start with a letter or digit, and may be at most 63 characters long.")
	}
	if !utf8.ValidString(in.Description) {
		return Project{}, fieldError("description", "description must be valid UTF-8 text.")
	}
	p := Project{Slug: slug, Name: name, Description: in.Description, CreatedAt: s.now().UTC().Truncate(time.Second)}

	err := s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO projects (slug, name, description, created_by, created_at)
			VALUES (?, ?, ?, ?, ?)`, p.Slug, p.Name, p.Description, actorID(ctx), p.CreatedAt.Format(time.RFC3339))
		if isUniqueViolation(err) {
			return &NameTakenError{Field: "slug", Value: p.Slug}
		}
		if err != nil {
			return fmt.Errorf("insert project: %w", err)
		}
		if p.ID, err = res.LastInsertId(); err != nil {
			return fmt.Errorf("insert project: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO environments (project_id, name, protected, position)
			VALUES (?, ?, 0, 0)`, p.ID, DefaultEnvironment); err != nil {
			return fmt.Errorf("insert the default environment: %w", err)
		}
		return audit.Record(ctx, tx, audit.Event{ProjectID: p.ID, Action: "project.created",
			SubjectType: "project", SubjectID: p.ID, SubjectName: p.Name, At: p.CreatedAt})
	})
	if err != nil {
		return Project{}, err
	}
	return p, nil
}

// actorID is the user who makes a change, for a created_by column. Work
// mangest starts by itself is recorded as the first account's, as slice 1
// recorded every start as admin's.
func actorID(ctx context.Context) int64 {
	if id := audit.ActorOf(ctx).UserID; id != 0 {
		return id
	}
	return store.AdminUserID
}

const projectColumns = `id, slug, name, description, admins_manage_groups, created_at, ` + stopColumns

func scanProject(row interface{ Scan(...any) error }) (Project, error) {
	var (
		p       Project
		created string
		stop    stopRow
	)
	if err := row.Scan(append([]any{&p.ID, &p.Slug, &p.Name, &p.Description, &p.AdminsManageGroups, &created}, stop.dest()...)...); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Project{}, err
		}
		return Project{}, fmt.Errorf("read project: %w", err)
	}
	var err error
	if p.CreatedAt, err = time.Parse(time.RFC3339, created); err != nil {
		return Project{}, fmt.Errorf("project %d: created_at: %w", p.ID, err)
	}
	p.EmergencyStop, p.EmergencyStopRevision = stop.stop()
	return p, nil
}

// Get returns one project, or ErrNotFound.
func (s *Service) Get(ctx context.Context, id int64) (Project, error) {
	return getProject(ctx, s.db, id)
}

type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func getProject(ctx context.Context, q querier, id int64) (Project, error) {
	p, err := scanProject(q.QueryRowContext(ctx, `SELECT `+projectColumns+` FROM projects WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Project{}, ErrNotFound
	}
	return p, err
}

// List returns the projects ids names, ordered by id. Ids of no project
// are left out.
func (s *Service) List(ctx context.Context, ids []int64) ([]Project, error) {
	want := map[int64]bool{}
	for _, id := range ids {
		want[id] = true
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+projectColumns+` FROM projects ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	defer rows.Close()
	out := []Project{}
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		if want[p.ID] {
			out = append(out, p)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	return out, nil
}

// Update changes the fields in ch that are not nil and records the event
// project.updated with the fields that changed. A change that changes
// nothing records no event. Whether the person may change
// AdminsManageGroups is the caller's to check, before calling. Errors:
// ErrNotFound, *FieldError.
func (s *Service) Update(ctx context.Context, id int64, ch ProjectChange) (Project, error) {
	if ch.Name != nil {
		name, ferr := cleanName("name", *ch.Name, MaxProjectName, "project")
		if ferr != nil {
			return Project{}, ferr
		}
		ch.Name = &name
	}
	if ch.Description != nil && !utf8.ValidString(*ch.Description) {
		return Project{}, fieldError("description", "description must be valid UTF-8 text.")
	}
	var p Project
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		before, err := getProject(ctx, tx, id)
		if err != nil {
			return err
		}
		p = before
		if ch.Name != nil {
			p.Name = *ch.Name
		}
		if ch.Description != nil {
			p.Description = *ch.Description
		}
		if ch.AdminsManageGroups != nil {
			p.AdminsManageGroups = *ch.AdminsManageGroups
		}
		changes := audit.Changes{}
		changes.Note("name", before.Name, p.Name)
		changes.Note("description", before.Description, p.Description)
		changes.Note("admins_manage_groups", before.AdminsManageGroups, p.AdminsManageGroups)
		if len(changes) == 0 {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE projects SET name = ?, description = ?, admins_manage_groups = ?
			WHERE id = ?`, p.Name, p.Description, p.AdminsManageGroups, id); err != nil {
			return fmt.Errorf("update project %d: %w", id, err)
		}
		return audit.Record(ctx, tx, audit.Event{ProjectID: id, Action: "project.updated",
			SubjectType: "project", SubjectID: id, SubjectName: p.Name, Changes: changes, At: s.now()})
	})
	if err != nil {
		return Project{}, err
	}
	return p, nil
}

// NewEnvironment is the body of POST …/environments.
type NewEnvironment struct {
	Name            string
	Protected       bool
	RequireApproval bool
}

// EnvironmentChange is the body of PATCH …/environments/{id}. A nil field
// is left as it is.
type EnvironmentChange struct {
	Name               *string
	Protected          *bool
	RequireApproval    *bool
	Position           *int64
	WhileReviewPending *string
	ReviewBy           *string
}

const environmentColumns = `id, name, protected, require_approval, position, while_review_pending, review_by, policy_version`

func scanEnvironment(row interface{ Scan(...any) error }) (Environment, error) {
	var e Environment
	if err := row.Scan(&e.ID, &e.Name, &e.Protected, &e.RequireApproval, &e.Position, &e.WhileReviewPending, &e.ReviewBy, &e.PolicyVersion); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Environment{}, err
		}
		return Environment{}, fmt.Errorf("read environment: %w", err)
	}
	return e, nil
}

// Environments returns a project's environments, ordered by position, then
// id. Errors: ErrNotFound.
func (s *Service) Environments(ctx context.Context, project int64) ([]Environment, error) {
	return listEnvironments(ctx, s.db, project)
}

func listEnvironments(ctx context.Context, q querier, project int64) ([]Environment, error) {
	if _, err := getProject(ctx, q, project); err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT `+environmentColumns+` FROM environments
		WHERE project_id = ? ORDER BY position, id`, project)
	if err != nil {
		return nil, fmt.Errorf("list environments: %w", err)
	}
	defer rows.Close()
	out := []Environment{}
	for rows.Next() {
		e, err := scanEnvironment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list environments: %w", err)
	}
	return out, nil
}

// Environment returns one environment of project, or
// ErrEnvironmentNotFound, also when it belongs to another project.
func (s *Service) Environment(ctx context.Context, project, id int64) (Environment, error) {
	return getEnvironment(ctx, s.db, project, id)
}

func getEnvironment(ctx context.Context, q querier, project, id int64) (Environment, error) {
	e, err := scanEnvironment(q.QueryRowContext(ctx, `SELECT `+environmentColumns+` FROM environments
		WHERE project_id = ? AND id = ?`, project, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Environment{}, ErrEnvironmentNotFound
	}
	return e, err
}

// nameTaken reports whether another environment of project, not except,
// has name whatever the case. The column folds only ASCII letters, so the
// rule of the contract is checked here for every letter.
func nameTaken(ctx context.Context, tx *sql.Tx, project, except int64, name string) (bool, error) {
	list, err := listEnvironments(ctx, tx, project)
	if err != nil {
		return false, err
	}
	for _, e := range list {
		if e.ID != except && strings.EqualFold(e.Name, name) {
			return true, nil
		}
	}
	return false, nil
}

// CreateEnvironment validates in and adds it to project, placed last, with
// the event environment.created. Errors: ErrNotFound, *FieldError,
// *NameTakenError.
func (s *Service) CreateEnvironment(ctx context.Context, project int64, in NewEnvironment) (Environment, error) {
	name, ferr := cleanName("name", in.Name, MaxEnvironmentName, "environment")
	if ferr != nil {
		return Environment{}, ferr
	}
	if in.RequireApproval && !in.Protected {
		return Environment{}, fieldError("require_approval", "Only a protected environment can require two-person approval.")
	}
	e := Environment{Name: name, Protected: in.Protected, RequireApproval: in.RequireApproval,
		WhileReviewPending: WhileReviewContinue, ReviewBy: ReviewBySecond, PolicyVersion: 1}
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		taken, err := nameTaken(ctx, tx, project, 0, name)
		if err != nil {
			return err
		}
		if taken {
			return &NameTakenError{Field: "name", Value: name}
		}
		var last sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT max(position) FROM environments
			WHERE project_id = ?`, project).Scan(&last); err != nil {
			return fmt.Errorf("place environment: %w", err)
		}
		e.Position = placeLast(last)
		res, err := tx.ExecContext(ctx, `INSERT INTO environments (project_id, name, protected, require_approval, position)
			VALUES (?, ?, ?, ?, ?)`, project, e.Name, e.Protected, e.RequireApproval, e.Position)
		if isUniqueViolation(err) {
			return &NameTakenError{Field: "name", Value: name}
		}
		if err != nil {
			return fmt.Errorf("insert environment: %w", err)
		}
		if e.ID, err = res.LastInsertId(); err != nil {
			return fmt.Errorf("insert environment: %w", err)
		}
		return audit.Record(ctx, tx, audit.Event{ProjectID: project, Action: "environment.created",
			SubjectType: "environment", SubjectID: e.ID, SubjectName: e.Name, At: s.now()})
	})
	if err != nil {
		return Environment{}, err
	}
	return e, nil
}

// placeLast returns the position that puts a new environment after the
// others of its project, whose highest position is last. When that is
// already the largest a position can be, the new one shares it and still
// comes last: the order is position, then id, and AUTOINCREMENT gives a
// new row a higher id than every row before it.
func placeLast(last sql.NullInt64) int64 {
	switch {
	case !last.Valid:
		return 0
	case last.Int64 == math.MaxInt64:
		return last.Int64
	}
	return last.Int64 + 1
}

// UpdateEnvironment changes the fields in ch that are not nil and records
// the event environment.updated with the fields that changed. A change
// that changes nothing records no event. Errors: ErrNotFound,
// ErrEnvironmentNotFound, *FieldError, *NameTakenError.
func (s *Service) UpdateEnvironment(ctx context.Context, project, id int64, ch EnvironmentChange) (Environment, error) {
	if ch.Name != nil {
		name, ferr := cleanName("name", *ch.Name, MaxEnvironmentName, "environment")
		if ferr != nil {
			return Environment{}, ferr
		}
		ch.Name = &name
	}
	if ch.Position != nil && *ch.Position < 0 {
		return Environment{}, fieldError("position", "position must be 0 or more.")
	}
	var e Environment
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := getProject(ctx, tx, project); err != nil {
			return err
		}
		before, err := getEnvironment(ctx, tx, project, id)
		if err != nil {
			return err
		}
		e = before
		if ch.Name != nil {
			e.Name = *ch.Name
			taken, err := nameTaken(ctx, tx, project, id, e.Name)
			if err != nil {
				return err
			}
			if taken {
				return &NameTakenError{Field: "name", Value: e.Name}
			}
		}
		if ch.Protected != nil {
			e.Protected = *ch.Protected
			if !e.Protected {
				e.RequireApproval = false
			}
		}
		if ch.RequireApproval != nil {
			if *ch.RequireApproval && !e.Protected {
				return fieldError("require_approval", "Only a protected environment can require two-person approval.")
			}
			e.RequireApproval = *ch.RequireApproval
		}
		if ch.Position != nil {
			e.Position = *ch.Position
		}
		// docs/api-execution.md, 8.7 and 19: both are about who approves and
		// what an approved schedule does, so they mean something only where
		// the environment requires approval.
		if ch.WhileReviewPending != nil {
			if *ch.WhileReviewPending != WhileReviewContinue && *ch.WhileReviewPending != WhileReviewSuspend {
				return fieldError("while_review_pending", "while_review_pending must be continue or suspend.")
			}
			if !e.RequireApproval {
				return fieldError("while_review_pending", "Only an environment that requires approval says what an approved schedule does while newer content waits for review.")
			}
			e.WhileReviewPending = *ch.WhileReviewPending
		}
		if ch.ReviewBy != nil {
			if *ch.ReviewBy != ReviewBySecond && *ch.ReviewBy != ReviewBySelf {
				return fieldError("review_by", "review_by must be second_person or self.")
			}
			if !e.RequireApproval {
				return fieldError("review_by", "Only an environment that requires approval says who may approve.")
			}
			e.ReviewBy = *ch.ReviewBy
		}
		changes := audit.Changes{}
		changes.Note("name", before.Name, e.Name)
		changes.Note("protected", before.Protected, e.Protected)
		changes.Note("require_approval", before.RequireApproval, e.RequireApproval)
		changes.Note("position", before.Position, e.Position)
		changes.Note("while_review_pending", before.WhileReviewPending, e.WhileReviewPending)
		changes.Note("review_by", before.ReviewBy, e.ReviewBy)
		if len(changes) == 0 {
			return nil
		}
		// docs/api-execution.md, section 5: a change of the rule moves the
		// environment's policy_version, which every binding holds, so a rule
		// switched off and on again never revives an approval (finding H5).
		// So does while_review_pending (8.7). review_by does not: a
		// self-review is checked against the live environments at every
		// start and at the last guard instead, so a second person's approval
		// is not undone by allowing self-review, nor kept by forbidding it.
		bump := 0
		if before.Protected != e.Protected || before.RequireApproval != e.RequireApproval || before.WhileReviewPending != e.WhileReviewPending {
			bump = 1
		}
		e.PolicyVersion += int64(bump)
		_, err = tx.ExecContext(ctx, `UPDATE environments SET name = ?, protected = ?, require_approval = ?, position = ?,
			while_review_pending = ?, review_by = ?, policy_version = policy_version + ? WHERE project_id = ? AND id = ?`,
			e.Name, e.Protected, e.RequireApproval, e.Position, e.WhileReviewPending, e.ReviewBy, bump, project, id)
		if isUniqueViolation(err) {
			return &NameTakenError{Field: "name", Value: e.Name}
		}
		if err != nil {
			return fmt.Errorf("update environment %d: %w", id, err)
		}
		return audit.Record(ctx, tx, audit.Event{ProjectID: project, Action: "environment.updated",
			SubjectType: "environment", SubjectID: id, SubjectName: e.Name, Changes: changes, At: s.now()})
	})
	if err != nil {
		return Environment{}, err
	}
	return e, nil
}

// DeleteEnvironment removes an environment no server and no followed file
// uses, with the event environment.deleted. Errors: ErrNotFound,
// ErrEnvironmentNotFound, *InUseError.
func (s *Service) DeleteEnvironment(ctx context.Context, project, id int64) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := getProject(ctx, tx, project); err != nil {
			return err
		}
		e, err := getEnvironment(ctx, tx, project, id)
		if err != nil {
			return err
		}
		var inUse InUseError
		if err := tx.QueryRowContext(ctx, `SELECT
			(SELECT COUNT(*) FROM servers WHERE project_id = ?1 AND environment_id = ?2),
			(SELECT COUNT(*) FROM inventory_sources WHERE project_id = ?1 AND environment_id = ?2)`,
			project, id).Scan(&inUse.Servers, &inUse.Sources); err != nil {
			return fmt.Errorf("look up what uses environment %d: %w", id, err)
		}
		if inUse.Servers > 0 || inUse.Sources > 0 {
			return &inUse
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM environments WHERE project_id = ? AND id = ?`, project, id); err != nil {
			return fmt.Errorf("delete environment %d: %w", id, err)
		}
		return audit.Record(ctx, tx, audit.Event{ProjectID: project, Action: "environment.deleted",
			SubjectType: "environment", SubjectID: id, SubjectName: e.Name, At: s.now()})
	})
}

// inTx runs f in one transaction, committed when f returns nil and rolled
// back otherwise, so a change and its event are kept or lost together.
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
