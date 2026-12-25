package people

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"mangest/internal/access"
	"mangest/internal/audit"
	"mangest/internal/projects"
)

// Group is a group of people, as GET /api/groups lists it.
type Group struct {
	ID int64 `json:"id"`
	// ProjectID is nil for a shared group, and the project's id for a
	// project's own group.
	ProjectID   *int64    `json:"project_id"`
	Slug        string    `json:"slug"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	MemberCount int       `json:"member_count"`
	CreatedAt   time.Time `json:"created_at"`
}

// Project is the project whose own group g is, or 0 for a shared group.
func (g Group) Project() int64 {
	if g.ProjectID == nil {
		return 0
	}
	return *g.ProjectID
}

// GroupRole is a project a group has a role in.
type GroupRole struct {
	ID   int64       `json:"id"`
	Slug string      `json:"slug"`
	Name string      `json:"name"`
	Role access.Role `json:"role"`
}

// ProjectGroup is a group with a role in one project, as GET …/access
// lists it.
type ProjectGroup struct {
	ID              int64       `json:"id"`
	ProjectID       *int64      `json:"project_id"`
	Slug            string      `json:"slug"`
	Name            string      `json:"name"`
	Description     string      `json:"description"`
	MemberCount     int         `json:"member_count"`
	Role            access.Role `json:"role"`
	MayRunProtected bool        `json:"may_run_protected"`
}

// NewGroup is the body of POST /api/groups.
type NewGroup struct {
	Name        string
	Description string
	// ProjectID is 0 for a shared group.
	ProjectID int64
}

// GroupChange is the body of PATCH /api/groups/{id}. A nil field is left
// as it is. A group's project and slug never change.
type GroupChange struct {
	Name        *string
	Description *string
}

// GroupFilter chooses the groups Groups lists.
type GroupFilter struct {
	// Project, when not 0, keeps only that project's own groups.
	Project int64
	// Seen, when not nil, keeps only the shared groups and the own groups
	// of the projects it holds: those the acting person has a role in.
	Seen map[int64]bool
}

const groupColumns = `g.id, g.project_id, g.slug, g.name, g.description,
	(SELECT COUNT(*) FROM user_group_members m WHERE m.group_id = g.id), g.created_at`

func scanGroup(row interface{ Scan(...any) error }) (Group, error) {
	var (
		g       Group
		project sql.NullInt64
		created string
	)
	if err := row.Scan(&g.ID, &project, &g.Slug, &g.Name, &g.Description, &g.MemberCount, &created); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Group{}, err
		}
		return Group{}, fmt.Errorf("read group: %w", err)
	}
	if project.Valid {
		g.ProjectID = &project.Int64
	}
	var err error
	if g.CreatedAt, err = time.Parse(time.RFC3339, created); err != nil {
		return Group{}, fmt.Errorf("group %d: created_at: %w", g.ID, err)
	}
	return g, nil
}

// Groups returns the groups f chooses, ordered by id.
func (s *Service) Groups(ctx context.Context, f GroupFilter) ([]Group, error) {
	query := `SELECT ` + groupColumns + ` FROM user_groups g ORDER BY g.id`
	var args []any
	if f.Project != 0 {
		query = `SELECT ` + groupColumns + ` FROM user_groups g WHERE g.project_id = ? ORDER BY g.id`
		args = append(args, f.Project)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list groups: %w", err)
	}
	defer rows.Close()
	out := []Group{}
	for rows.Next() {
		g, err := scanGroup(rows)
		if err != nil {
			return nil, err
		}
		if p := g.Project(); f.Seen != nil && p != 0 && !f.Seen[p] {
			continue
		}
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list groups: %w", err)
	}
	return out, nil
}

// Group returns one group, or ErrGroupNotFound.
func (s *Service) Group(ctx context.Context, id int64) (Group, error) {
	return getGroup(ctx, s.db, id)
}

func getGroup(ctx context.Context, q querier, id int64) (Group, error) {
	g, err := scanGroup(q.QueryRowContext(ctx, `SELECT `+groupColumns+` FROM user_groups g WHERE g.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Group{}, ErrGroupNotFound
	}
	return g, err
}

// Members returns the people in a group, disabled ones too, ordered by id.
func (s *Service) Members(ctx context.Context, group int64) ([]access.Person, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+access.PersonColumns+` FROM users
		WHERE id IN (SELECT user_id FROM user_group_members WHERE group_id = ?) ORDER BY id`, group)
	if err != nil {
		return nil, fmt.Errorf("list the members of group %d: %w", group, err)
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
		return nil, fmt.Errorf("list the members of group %d: %w", group, err)
	}
	return out, nil
}

// Roles returns the projects a group has a role in, ordered by id.
func (s *Service) Roles(ctx context.Context, group int64) ([]GroupRole, error) {
	return groupRoles(ctx, s.db, group)
}

func groupRoles(ctx context.Context, q querier, group int64) ([]GroupRole, error) {
	rows, err := q.QueryContext(ctx, `SELECT p.id, p.slug, p.name, pg.role FROM project_groups pg
		JOIN projects p ON p.id = pg.project_id
		JOIN user_groups g ON g.id = pg.group_id
		WHERE pg.group_id = ? AND `+access.GroupCounts+` ORDER BY p.id`, group)
	if err != nil {
		return nil, fmt.Errorf("list the roles of group %d: %w", group, err)
	}
	defer rows.Close()
	out := []GroupRole{}
	for rows.Next() {
		var (
			r    GroupRole
			role string
		)
		if err := rows.Scan(&r.ID, &r.Slug, &r.Name, &role); err != nil {
			return nil, fmt.Errorf("list the roles of group %d: %w", group, err)
		}
		if r.Role, err = parseRole(role); err != nil {
			return nil, fmt.Errorf("group %d in project %d: %w", group, r.ID, err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the roles of group %d: %w", group, err)
	}
	return out, nil
}

// cleanDescription checks a group's description, which may be empty.
func cleanDescription(description string) *FieldError {
	if !utf8.ValidString(description) {
		return fieldError("description", "description must be valid UTF-8 text.")
	}
	return nil
}

// CreateGroup validates in and records the group, with a slug made from
// its name, and the event group.created: in the group's project for a
// project's own group, in no project for a shared one. allowed says, inside
// the write's transaction, whether the acting person may make a group of
// in.ProjectID, and whether that is a project they have a role in. Errors:
// *FieldError, *NameTakenError for the name, and allowed's own.
func (s *Service) CreateGroup(ctx context.Context, in NewGroup, allowed access.GroupCheck) (Group, error) {
	name, ferr := cleanName("name", in.Name, MaxGroupName, "group")
	if ferr != nil {
		return Group{}, ferr
	}
	slug := projects.MakeSlug(name)
	if slug == "" {
		return Group{}, fieldError("name", "name needs at least one letter from a to z or a digit, from which the group's short name is made.")
	}
	if ferr := cleanDescription(in.Description); ferr != nil {
		return Group{}, ferr
	}
	g := Group{Slug: slug, Name: name, Description: in.Description, MemberCount: 0, CreatedAt: s.stamp()}
	var project any
	if in.ProjectID != 0 {
		g.ProjectID = &in.ProjectID
		project = in.ProjectID
	}
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if err := mayKeep(ctx, tx, allowed, in.ProjectID); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO user_groups (slug, name, description, created_by, created_at, project_id)
			VALUES (?, ?, ?, ?, ?, ?)`, g.Slug, g.Name, g.Description, actorID(ctx), g.CreatedAt.Format(time.RFC3339), project)
		if isUniqueViolation(err) {
			return &NameTakenError{Field: "name", Value: g.Name}
		}
		if err != nil {
			return fmt.Errorf("insert group: %w", err)
		}
		if g.ID, err = res.LastInsertId(); err != nil {
			return fmt.Errorf("insert group: %w", err)
		}
		return audit.Record(ctx, tx, audit.Event{ProjectID: in.ProjectID, Action: "group.created",
			SubjectType: "group", SubjectID: g.ID, SubjectName: g.Name, At: g.CreatedAt})
	})
	if err != nil {
		return Group{}, err
	}
	return g, nil
}

// UpdateGroup changes the fields in ch that are not nil and records the
// event group.updated with the fields that changed, or nothing when
// nothing changed. allowed says, inside the write's transaction, whether
// the acting person may change the group. Errors: ErrGroupNotFound,
// *FieldError, and allowed's own.
func (s *Service) UpdateGroup(ctx context.Context, id int64, ch GroupChange, allowed access.GroupCheck) (Group, error) {
	if ch.Name != nil {
		name, ferr := cleanName("name", *ch.Name, MaxGroupName, "group")
		if ferr != nil {
			return Group{}, ferr
		}
		ch.Name = &name
	}
	if ch.Description != nil {
		if ferr := cleanDescription(*ch.Description); ferr != nil {
			return Group{}, ferr
		}
	}
	var g Group
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		before, err := getGroup(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := mayKeep(ctx, tx, allowed, before.Project()); err != nil {
			return err
		}
		g = before
		if ch.Name != nil {
			g.Name = *ch.Name
		}
		if ch.Description != nil {
			g.Description = *ch.Description
		}
		changes := audit.Changes{}
		changes.Note("name", before.Name, g.Name)
		changes.Note("description", before.Description, g.Description)
		if len(changes) == 0 {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE user_groups SET name = ?, description = ? WHERE id = ?`,
			g.Name, g.Description, id); err != nil {
			return fmt.Errorf("update group %d: %w", id, err)
		}
		return audit.Record(ctx, tx, audit.Event{ProjectID: g.Project(), Action: "group.updated",
			SubjectType: "group", SubjectID: id, SubjectName: g.Name, Changes: changes, At: s.now()})
	})
	if err != nil {
		return Group{}, err
	}
	return g, nil
}

// DeleteGroup deletes a group, the list of its people and its role in
// every project, and records the one event group.deleted, in the group's
// own project or, for a shared group, in none. allowed says, inside the
// write's transaction, whether the acting person may delete it. Errors:
// ErrGroupNotFound, and allowed's own.
func (s *Service) DeleteGroup(ctx context.Context, id int64, allowed access.GroupCheck) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		g, err := getGroup(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := mayKeep(ctx, tx, allowed, g.Project()); err != nil {
			return err
		}
		// user_group_members and project_groups go with it: ON DELETE CASCADE.
		if _, err := tx.ExecContext(ctx, `DELETE FROM user_groups WHERE id = ?`, id); err != nil {
			return fmt.Errorf("delete group %d: %w", id, err)
		}
		return audit.Record(ctx, tx, audit.Event{ProjectID: g.Project(), Action: "group.deleted",
			SubjectType: "group", SubjectID: id, SubjectName: g.Name, At: s.now()})
	})
}

// AddToGroup puts a person in a group and records group.person_added. A
// person already in it is left as they are, with no event. allowed says,
// inside the write's transaction, whether the acting person may change who
// is in the group. Errors: ErrGroupNotFound, ErrUserNotFound, and
// allowed's own.
func (s *Service) AddToGroup(ctx context.Context, group, user int64, allowed access.GroupCheck) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		g, p, err := groupAndUser(ctx, tx, group, user, allowed)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO user_group_members (group_id, user_id, added_by, added_at)
			VALUES (?, ?, ?, ?) ON CONFLICT DO NOTHING`, group, user, actorID(ctx), s.stamp().Format(time.RFC3339))
		if err != nil {
			return fmt.Errorf("add user %d to group %d: %w", user, group, err)
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		return audit.Record(ctx, tx, audit.Event{ProjectID: g.Project(), Action: "group.person_added", SubjectType: "group",
			SubjectID: group, SubjectName: g.Name, Changes: audit.Changes{"person": {nil, p.DisplayName}}, At: s.now()})
	})
}

// RemoveFromGroup takes a person out of a group and records
// group.person_removed. A person who was not in it is no error, and
// records nothing. allowed is as for AddToGroup. Errors: ErrGroupNotFound,
// ErrUserNotFound, and allowed's own.
func (s *Service) RemoveFromGroup(ctx context.Context, group, user int64, allowed access.GroupCheck) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		g, p, err := groupAndUser(ctx, tx, group, user, allowed)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM user_group_members WHERE group_id = ? AND user_id = ?`, group, user)
		if err != nil {
			return fmt.Errorf("remove user %d from group %d: %w", user, group, err)
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		return audit.Record(ctx, tx, audit.Event{ProjectID: g.Project(), Action: "group.person_removed", SubjectType: "group",
			SubjectID: group, SubjectName: g.Name, Changes: audit.Changes{"person": {p.DisplayName, nil}}, At: s.now()})
	})
}

// groupAndUser reads the group and, once allowed lets the acting person
// change it, the user, so a refused person learns nothing about the user.
func groupAndUser(ctx context.Context, tx *sql.Tx, group, user int64, allowed access.GroupCheck) (Group, access.Person, error) {
	g, err := getGroup(ctx, tx, group)
	if err != nil {
		return Group{}, access.Person{}, err
	}
	if err := mayKeep(ctx, tx, allowed, g.Project()); err != nil {
		return Group{}, access.Person{}, err
	}
	p, err := getUser(ctx, tx, user)
	if err != nil {
		return Group{}, access.Person{}, err
	}
	return g, p, nil
}
