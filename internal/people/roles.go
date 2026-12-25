package people

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"mangest/internal/access"
	"mangest/internal/audit"
)

// SetPersonRole gives a person a role in project by name, or changes the
// one they have, and records member.added or member.changed. Giving the
// role they have changes nothing and records nothing. Errors:
// ErrUserNotFound.
func (s *Service) SetPersonRole(ctx context.Context, project, user int64, role access.Role) error {
	return s.SetPersonAccess(ctx, project, user, role, nil)
}

func (s *Service) SetPersonAccess(ctx context.Context, project, user int64, role access.Role, mayRunProtected *bool) error {
	if role == access.None {
		return errors.New("people: a role by name must be viewer, operator or admin")
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		p, err := getUser(ctx, tx, user)
		if err != nil {
			return err
		}
		beforeRole, beforeProt, err := ownAccess(ctx, tx, project, user)
		if err != nil {
			return err
		}
		nextProt := true
		if beforeRole != access.None {
			nextProt = beforeProt
		}
		if mayRunProtected != nil {
			nextProt = *mayRunProtected
		}
		if beforeRole == role && (beforeRole == access.None || beforeProt == nextProt) {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO project_members (project_id, user_id, role, may_run_protected, added_by, added_at)
			VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT (project_id, user_id) DO UPDATE SET role = excluded.role, may_run_protected = excluded.may_run_protected`,
			project, user, role.String(), nextProt, actorID(ctx), s.stamp().Format(time.RFC3339)); err != nil {
			return fmt.Errorf("give user %d a role in project %d: %w", user, project, err)
		}
		action := "member.changed"
		changes := audit.Changes{}
		if beforeRole == access.None {
			action = "member.added"
			changes["role"] = [2]any{nil, role.String()}
			if !nextProt {
				changes["may_run_protected"] = [2]any{nil, nextProt}
			}
		} else {
			changes.Note("role", beforeRole.String(), role.String())
			changes.Note("may_run_protected", beforeProt, nextProt)
		}
		return audit.Record(ctx, tx, audit.Event{ProjectID: project, Action: action, SubjectType: "member",
			SubjectID: user, SubjectName: p.DisplayName, Changes: changes, At: s.now()})
	})
}

// RemovePersonRole takes away a person's role by name in project and
// records member.removed. A person with no role by name is no error, and
// records nothing; roles through groups stay. Errors: ErrUserNotFound.
func (s *Service) RemovePersonRole(ctx context.Context, project, user int64) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		p, err := getUser(ctx, tx, user)
		if err != nil {
			return err
		}
		before, err := ownRole(ctx, tx, project, user)
		if err != nil || before == access.None {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM project_members WHERE project_id = ? AND user_id = ?`, project, user); err != nil {
			return fmt.Errorf("take user %d's role in project %d: %w", user, project, err)
		}
		return audit.Record(ctx, tx, audit.Event{ProjectID: project, Action: "member.removed", SubjectType: "member",
			SubjectID: user, SubjectName: p.DisplayName, Changes: audit.Changes{"role": {before.String(), nil}}, At: s.now()})
	})
}

func ownAccess(ctx context.Context, q querier, project, user int64) (access.Role, bool, error) {
	var (
		name      string
		protected bool
	)
	err := q.QueryRowContext(ctx, `SELECT role, may_run_protected FROM project_members WHERE project_id = ? AND user_id = ?`, project, user).Scan(&name, &protected)
	if errors.Is(err, sql.ErrNoRows) {
		return access.None, false, nil
	}
	if err != nil {
		return access.None, false, fmt.Errorf("read user %d's role in project %d: %w", user, project, err)
	}
	r, err := parseRole(name)
	return r, protected, err
}

func ownRole(ctx context.Context, q querier, project, user int64) (access.Role, error) {
	r, _, err := ownAccess(ctx, q, project, user)
	return r, err
}

// usableGroup returns a group project may give a role: a shared group or
// the project's own. Another project's own group is ErrGroupNotFound, for
// an owner too, so an own group never reaches a project its admins cannot
// see.
func usableGroup(ctx context.Context, q querier, project, group int64) (Group, error) {
	g, err := getGroup(ctx, q, group)
	if err != nil {
		return Group{}, err
	}
	if p := g.Project(); p != 0 && p != project {
		return Group{}, ErrGroupNotFound
	}
	return g, nil
}

func groupAccess(ctx context.Context, q querier, project, group int64) (access.Role, bool, error) {
	var (
		name      string
		protected bool
	)
	err := q.QueryRowContext(ctx, `SELECT role, may_run_protected FROM project_groups WHERE project_id = ? AND group_id = ?`, project, group).Scan(&name, &protected)
	if errors.Is(err, sql.ErrNoRows) {
		return access.None, false, nil
	}
	if err != nil {
		return access.None, false, fmt.Errorf("read group %d's role in project %d: %w", group, project, err)
	}
	r, err := parseRole(name)
	return r, protected, err
}

func groupRole(ctx context.Context, q querier, project, group int64) (access.Role, error) {
	r, _, err := groupAccess(ctx, q, project, group)
	return r, err
}

// SetGroupRole gives a group a role in project, or changes the one it has,
// and records group.added or group.changed. Giving the role it has changes
// nothing and records nothing. Errors: ErrGroupNotFound, also for another
// project's own group.
func (s *Service) SetGroupRole(ctx context.Context, project, group int64, role access.Role) error {
	return s.SetGroupAccess(ctx, project, group, role, nil)
}

func (s *Service) SetGroupAccess(ctx context.Context, project, group int64, role access.Role, mayRunProtected *bool) error {
	if role == access.None {
		return errors.New("people: a group's role must be viewer, operator or admin")
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		g, err := usableGroup(ctx, tx, project, group)
		if err != nil {
			return err
		}
		beforeRole, beforeProt, err := groupAccess(ctx, tx, project, group)
		if err != nil {
			return err
		}
		nextProt := true
		if beforeRole != access.None {
			nextProt = beforeProt
		}
		if mayRunProtected != nil {
			nextProt = *mayRunProtected
		}
		if beforeRole == role && (beforeRole == access.None || beforeProt == nextProt) {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO project_groups (project_id, group_id, role, may_run_protected, added_by, added_at)
			VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT (project_id, group_id) DO UPDATE SET role = excluded.role, may_run_protected = excluded.may_run_protected`,
			project, group, role.String(), nextProt, actorID(ctx), s.stamp().Format(time.RFC3339)); err != nil {
			return fmt.Errorf("give group %d a role in project %d: %w", group, project, err)
		}
		action := "group.changed"
		changes := audit.Changes{}
		if beforeRole == access.None {
			action = "group.added"
			changes["role"] = [2]any{nil, role.String()}
			if !nextProt {
				changes["may_run_protected"] = [2]any{nil, nextProt}
			}
		} else {
			changes.Note("role", beforeRole.String(), role.String())
			changes.Note("may_run_protected", beforeProt, nextProt)
		}
		return audit.Record(ctx, tx, audit.Event{ProjectID: project, Action: action, SubjectType: "group",
			SubjectID: group, SubjectName: g.Name, Changes: changes, At: s.now()})
	})
}

// RemoveGroupRole takes a group out of project and records group.removed.
// A group that was not in the project is no error, and records nothing.
// Errors: ErrGroupNotFound, also for another project's own group.
func (s *Service) RemoveGroupRole(ctx context.Context, project, group int64) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		g, err := usableGroup(ctx, tx, project, group)
		if err != nil {
			return err
		}
		before, err := groupRole(ctx, tx, project, group)
		if err != nil || before == access.None {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM project_groups WHERE project_id = ? AND group_id = ?`, project, group); err != nil {
			return fmt.Errorf("take group %d out of project %d: %w", group, project, err)
		}
		return audit.Record(ctx, tx, audit.Event{ProjectID: project, Action: "group.removed", SubjectType: "group",
			SubjectID: group, SubjectName: g.Name, Changes: audit.Changes{"role": {before.String(), nil}}, At: s.now()})
	})
}

// ProjectGroups returns the groups with a role in project, ordered by id.
func (s *Service) ProjectGroups(ctx context.Context, project int64) ([]ProjectGroup, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT g.id, g.project_id, g.slug, g.name, g.description,
		(SELECT COUNT(*) FROM user_group_members m WHERE m.group_id = g.id), pg.role, pg.may_run_protected
		FROM project_groups pg JOIN user_groups g ON g.id = pg.group_id
		WHERE pg.project_id = ? AND `+access.GroupCounts+` ORDER BY g.id`, project)
	if err != nil {
		return nil, fmt.Errorf("list the groups of project %d: %w", project, err)
	}
	defer rows.Close()
	out := []ProjectGroup{}
	for rows.Next() {
		var (
			g     ProjectGroup
			owner sql.NullInt64
			role  string
		)
		if err := rows.Scan(&g.ID, &owner, &g.Slug, &g.Name, &g.Description, &g.MemberCount, &role, &g.MayRunProtected); err != nil {
			return nil, fmt.Errorf("list the groups of project %d: %w", project, err)
		}
		if owner.Valid {
			g.ProjectID = &owner.Int64
		}
		if g.Role, err = parseRole(role); err != nil {
			return nil, fmt.Errorf("group %d in project %d: %w", g.ID, project, err)
		}
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the groups of project %d: %w", project, err)
	}
	return out, nil
}
