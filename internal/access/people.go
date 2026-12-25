package access

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// RequireAdminSomewhere returns nil when p is an owner or an admin of at
// least one project: the people who may read the lists of users and
// groups, to choose whom to give a role. Anyone else gets a
// *ForbiddenError naming admin.
func (s *Service) RequireAdminSomewhere(ctx context.Context, p Person) error {
	if p.Owner() {
		return nil
	}
	roles, err := s.Projects(ctx, p)
	if err != nil {
		return err
	}
	for _, r := range roles {
		if r == Admin {
			return nil
		}
	}
	return &ForbiddenError{Needs: Admin.String()}
}

// SeesGroup reports whether p may see a group of project, which is 0 for a
// shared group. Anyone may see a shared group; a project's own group is
// seen by those with a role in the project.
func (s *Service) SeesGroup(ctx context.Context, p Person, project int64) (bool, error) {
	if project == 0 {
		return true, nil
	}
	role, err := s.Role(ctx, p, project)
	return role != None, err
}

// RequireGroupKeeper returns nil when p may make a group of project, which
// is 0 for a shared group, or change one: its name, whether it exists, and
// who is in it. An owner keeps every group. A project's admins keep its own
// groups while the project has admins_manage_groups.
//
// Otherwise it returns ErrProjectNotFound when p has no role in project, so
// the caller can answer as for a group or project that does not exist, and
// a *ForbiddenError naming what would be enough: admin while the project
// allows its admins to keep groups, owner when it does not or the group is
// shared.
//
// A handler asks it before it reads the request's body, so a refusal comes
// first. The write itself asks again with GroupKeeper.
func (s *Service) RequireGroupKeeper(ctx context.Context, p Person, project int64) error {
	return requireGroupKeeper(ctx, s.db, p, project)
}

// GroupCheck says whether a write may make or change a group of project,
// which is 0 for a shared group. The write calls it inside its own
// transaction, after reading the group, and reads through tx.
type GroupCheck func(ctx context.Context, tx Querier, project int64) error

// GroupKeeper returns the check of RequireGroupKeeper for p, for the write
// to run in its own transaction. It reads p's account, p's roles and the
// project's admins_manage_groups again through that transaction. The
// database's transactions take the write lock when they begin, so an owner
// who turns admins_manage_groups off, takes p's role away or disables p
// either commits before the write's transaction begins, and the check
// refuses, or waits until the write is done. A decision made before the
// write cannot let it through.
func GroupKeeper(p Person) GroupCheck {
	return func(ctx context.Context, tx Querier, project int64) error {
		now, err := personIn(ctx, tx, p.ID)
		if err != nil {
			return err
		}
		return requireGroupKeeper(ctx, tx, now, project)
	}
}

func requireGroupKeeper(ctx context.Context, q Querier, p Person, project int64) error {
	if project == 0 {
		return RequireOwner(p)
	}
	role, err := roleIn(ctx, q, p, project)
	if err != nil {
		return err
	}
	if role == None {
		return ErrProjectNotFound
	}
	if p.Owner() {
		return nil
	}
	var delegated bool
	if err := q.QueryRowContext(ctx, `SELECT admins_manage_groups FROM projects WHERE id = ?`, project).Scan(&delegated); err != nil {
		return fmt.Errorf("access: read admins_manage_groups of project %d: %w", project, err)
	}
	if !delegated {
		return &ForbiddenError{Needs: NeedsOwner}
	}
	if role < Admin {
		return &ForbiddenError{Needs: Admin.String()}
	}
	return nil
}

// Member is a person with a role in a project, as GET …/access lists them.
type Member struct {
	User Person `json:"user"`
	// Role is the one that counts.
	Role Role `json:"role"`
	// OwnRole is the role given to the person by name, nil for none.
	OwnRole *Role `json:"own_role"`
	// MayRunProtected reports whether this person may run against
	// protected environments in this project.
	MayRunProtected bool `json:"may_run_protected"`
	// Groups are the groups that bring the person in, ordered by id.
	Groups []MemberGroup `json:"groups"`
}

// MemberGroup is a group that brings a person into a project, and the role
// it brings.
type MemberGroup struct {
	ID              int64  `json:"id"`
	Name            string `json:"name"`
	Role            Role   `json:"role"`
	MayRunProtected bool   `json:"may_run_protected"`
}

// groupRows lists (user, group id, group name, role, may_run_protected) for
// every person a group brings into project ?1, ordered by group id.
const groupRows = `
	SELECT m.user_id, g.id, g.name, pg.role, pg.may_run_protected FROM project_groups pg
	JOIN user_groups g ON g.id = pg.group_id
	JOIN user_group_members m ON m.group_id = g.id
	WHERE pg.project_id = ?1 AND ` + GroupCounts + `
	ORDER BY g.id`

type ownGrant struct {
	role            Role
	mayRunProtected bool
}

func evalProtected(p Person, effectiveRole, ownRole Role, ownKnown, ownProtected bool, groups []MemberGroup) bool {
	if p.Disabled || effectiveRole == None {
		return false
	}
	if p.Owner() || effectiveRole == Admin {
		return true
	}
	if ownKnown && ownRole >= effectiveRole && ownProtected {
		return true
	}
	for _, g := range groups {
		if g.Role >= effectiveRole && g.MayRunProtected {
			return true
		}
	}
	return false
}

// MayRunProtected reports whether p may run tasks, custom playbooks, or
// server tests targeting a protected environment in project.
func (s *Service) MayRunProtected(ctx context.Context, p Person, role Role, project int64) (bool, error) {
	return mayRunProtectedIn(ctx, s.db, p, role, project)
}

func mayRunProtectedIn(ctx context.Context, q Querier, p Person, role Role, project int64) (bool, error) {
	if p.Disabled || role == None {
		return false, nil
	}
	if p.Owner() || role == Admin {
		return true, nil
	}
	var (
		ownRoleName  string
		ownRole      Role
		ownKnown     bool
		ownProtected bool
	)
	err := q.QueryRowContext(ctx, `SELECT role, may_run_protected FROM project_members WHERE project_id = ?1 AND user_id = ?2`, project, p.ID).
		Scan(&ownRoleName, &ownProtected)
	switch {
	case err == nil:
		r, ok := ParseRole(ownRoleName)
		if !ok {
			return false, fmt.Errorf("user %d has role %q in project %d, which is not a role", p.ID, ownRoleName, project)
		}
		ownRole, ownKnown = r, true
	case !errors.Is(err, sql.ErrNoRows):
		return false, fmt.Errorf("access: check protected permission for user %d in project %d: %w", p.ID, project, err)
	}
	rows, err := q.QueryContext(ctx, `SELECT pg.role, pg.may_run_protected
		FROM project_groups pg
		JOIN user_group_members m ON m.group_id = pg.group_id
		JOIN user_groups g ON g.id = pg.group_id
		WHERE pg.project_id = ?1 AND m.user_id = ?2 AND `+GroupCounts, project, p.ID)
	if err != nil {
		return false, fmt.Errorf("access: check group protected permission for user %d in project %d: %w", p.ID, project, err)
	}
	defer rows.Close()
	var groups []MemberGroup
	for rows.Next() {
		var (
			name      string
			protected bool
		)
		if err := rows.Scan(&name, &protected); err != nil {
			return false, fmt.Errorf("access: scan group protected permission for user %d in project %d: %w", p.ID, project, err)
		}
		r, ok := ParseRole(name)
		if !ok {
			return false, fmt.Errorf("group for user %d has role %q in project %d, which is not a role", p.ID, name, project)
		}
		groups = append(groups, MemberGroup{Role: r, MayRunProtected: protected})
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("access: read group protected permission for user %d in project %d: %w", p.ID, project, err)
	}
	return evalProtected(p, role, ownRole, ownKnown, ownProtected, groups), nil
}

// Members returns everyone with a role in project, ordered by user id, the
// way Role works each role out: every owner as an admin, and nobody who
// is disabled.
func (s *Service) Members(ctx context.Context, project int64) ([]Member, error) {
	own := map[int64]ownGrant{}
	if err := s.eachRow(ctx, `SELECT user_id, role, may_run_protected FROM project_members WHERE project_id = ?1`, project,
		func(scan func(...any) error) error {
			var (
				user      int64
				name      string
				protected bool
			)
			if err := scan(&user, &name, &protected); err != nil {
				return err
			}
			r, ok := ParseRole(name)
			if !ok {
				return fmt.Errorf("user %d has role %q in project %d, which is not a role", user, name, project)
			}
			own[user] = ownGrant{role: r, mayRunProtected: protected}
			return nil
		}); err != nil {
		return nil, fmt.Errorf("access: roles by name in project %d: %w", project, err)
	}
	groups := map[int64][]MemberGroup{}
	if err := s.eachRow(ctx, groupRows, project, func(scan func(...any) error) error {
		var (
			user int64
			g    MemberGroup
			name string
		)
		if err := scan(&user, &g.ID, &g.Name, &name, &g.MayRunProtected); err != nil {
			return err
		}
		var ok bool
		if g.Role, ok = ParseRole(name); !ok {
			return fmt.Errorf("group %d has role %q in project %d, which is not a role", g.ID, name, project)
		}
		groups[user] = append(groups[user], g)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("access: roles through groups in project %d: %w", project, err)
	}

	out := []Member{}
	err := s.eachRow(ctx, `SELECT `+PersonColumns+` FROM users WHERE disabled_at IS NULL ORDER BY id`, nil,
		func(scan func(...any) error) error {
			p, err := ScanPerson(scanner(scan))
			if err != nil {
				return err
			}
			m := Member{User: p, Groups: groups[p.ID]}
			if m.Groups == nil {
				m.Groups = []MemberGroup{}
			}
			og, hasOwn := own[p.ID]
			if hasOwn {
				r := og.role
				m.OwnRole = &r
				m.Role = r
			}
			for _, g := range m.Groups {
				m.Role = max(m.Role, g.Role)
			}
			if p.Owner() {
				m.Role = Admin
			}
			m.MayRunProtected = evalProtected(p, m.Role, og.role, hasOwn, og.mayRunProtected, m.Groups)
			if m.Role != None {
				out = append(out, m)
			}
			return nil
		})
	if err != nil {
		return nil, fmt.Errorf("access: people in project %d: %w", project, err)
	}
	return out, nil
}

// scanner lets a row's Scan stand where a Scan method is wanted.
type scanner func(...any) error

func (f scanner) Scan(dest ...any) error { return f(dest...) }

// eachRow runs query, with arg as ?1 unless it is nil, and calls f with
// each row's Scan.
func (s *Service) eachRow(ctx context.Context, query string, arg any, f func(scan func(...any) error) error) error {
	var args []any
	if arg != nil {
		args = append(args, arg)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := f(rows.Scan); err != nil {
			return err
		}
	}
	return errors.Join(rows.Err(), rows.Close())
}
