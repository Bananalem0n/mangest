package access

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// ErrTaskNotFound means the project has no task with the id.
var ErrTaskNotFound = errors.New("access: no such task in the project")

// handedTo is true when the person ?2 is in a group task ?1 was handed to
// and that group still has a role in the task's project. The database
// removes the task's groups with the group's role, and the check is made
// here too, to make sure.
const handedTo = `EXISTS (SELECT 1 FROM task_groups tg
	JOIN user_group_members m ON m.group_id = tg.group_id
	JOIN user_groups g ON g.id = tg.group_id
	JOIN project_groups pg ON pg.project_id = tg.project_id AND pg.group_id = tg.group_id
	WHERE tg.task_id = ?1 AND m.user_id = ?2 AND ` + GroupCounts + `)`

// MayRunTask answers "may this person run this task"
// (docs/api-slice-3.md, "Who may run a task"): yes for a project admin; yes
// for a person in a group the task was handed to; yes for an operator when
// the task's run_access is operators. role is p's role in the task's
// project, from Role or Require. It returns ErrTaskNotFound for a task
// that is not in project.
func (s *Service) MayRunTask(ctx context.Context, p Person, role Role, project, task int64) (bool, error) {
	return mayRunTaskIn(ctx, s.db, p, role, project, task)
}

// MaySeeRunResults answers "may this person see what a run produced"
// (docs/api-workspace.md, "Run results"): its output, its files and their
// names. Yes for an owner and for operator or higher; yes for whoever
// started the run; yes when the run is of a task p may run now, by the
// same rule as MayRunTask. A viewer otherwise sees the run's status only.
// role is p's role in the run's project; startedBy and task are the run's.
func (s *Service) MaySeeRunResults(ctx context.Context, p Person, role Role, project int64, startedBy, task *int64) (bool, error) {
	switch {
	case role == None || p.Disabled:
		return false, nil
	case p.Owner() || role >= Operator:
		return true, nil
	case startedBy != nil && *startedBy == p.ID:
		return true, nil
	case task == nil:
		return false, nil
	}
	ok, err := s.MayRunTask(ctx, p, role, project, *task)
	if errors.Is(err, ErrTaskNotFound) {
		return false, nil // the task is gone, so no one is handed it
	}
	return ok, err
}

// MayRunTaskProtected reports whether p may run task against servers in a
// protected environment of project. At least one grant that authorizes p to
// run task must also carry may_run_protected = true. Owners and project
// admins always may. It returns ErrTaskNotFound for a task not in project.
func (s *Service) MayRunTaskProtected(ctx context.Context, p Person, role Role, project, task int64) (bool, error) {
	return mayRunTaskProtectedIn(ctx, s.db, p, role, project, task)
}

func mayRunTaskProtectedIn(ctx context.Context, q Querier, p Person, role Role, project, task int64) (bool, error) {
	var runAccess string
	err := q.QueryRowContext(ctx, `SELECT run_access FROM tasks WHERE project_id = ? AND id = ?`, project, task).Scan(&runAccess)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrTaskNotFound
	}
	if err != nil {
		return false, fmt.Errorf("access: look up task %d: %w", task, err)
	}
	if role == None || p.Disabled {
		return false, nil
	}
	if p.Owner() || role >= Admin {
		return true, nil
	}
	if runAccess == "operators" {
		var opAllowed bool
		err := q.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM project_members
			WHERE project_id = ?1 AND user_id = ?2 AND role IN ('operator', 'admin') AND may_run_protected = 1
		) OR EXISTS (
			SELECT 1 FROM project_groups pg
			JOIN user_group_members m ON m.group_id = pg.group_id
			JOIN user_groups g ON g.id = pg.group_id
			WHERE pg.project_id = ?1 AND m.user_id = ?2 AND pg.role IN ('operator', 'admin') AND pg.may_run_protected = 1 AND `+GroupCounts+`
		)`, project, p.ID).Scan(&opAllowed)
		if err != nil {
			return false, fmt.Errorf("access: check operator protected permission for task %d: %w", task, err)
		}
		if opAllowed {
			return true, nil
		}
	}
	var handedAllowed bool
	err = q.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM task_groups tg
		JOIN user_group_members m ON m.group_id = tg.group_id
		JOIN user_groups g ON g.id = tg.group_id
		JOIN project_groups pg ON pg.project_id = tg.project_id AND pg.group_id = tg.group_id
		WHERE tg.task_id = ?1 AND m.user_id = ?2 AND pg.may_run_protected = 1 AND `+GroupCounts+`
	)`, task, p.ID).Scan(&handedAllowed)
	if err != nil {
		return false, fmt.Errorf("access: check group protected permission for task %d: %w", task, err)
	}
	return handedAllowed, nil
}

func mayRunTaskIn(ctx context.Context, q Querier, p Person, role Role, project, task int64) (bool, error) {
	var runAccess string
	err := q.QueryRowContext(ctx, `SELECT run_access FROM tasks WHERE project_id = ? AND id = ?`, project, task).Scan(&runAccess)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrTaskNotFound
	}
	if err != nil {
		return false, fmt.Errorf("access: look up task %d: %w", task, err)
	}
	switch {
	case role == None || p.Disabled:
		return false, nil
	case role >= Admin:
		return true, nil
	case runAccess == "operators" && role >= Operator:
		return true, nil
	}
	var handed bool
	if err := q.QueryRowContext(ctx, `SELECT `+handedTo, task, p.ID).Scan(&handed); err != nil {
		return false, fmt.Errorf("access: groups of task %d: %w", task, err)
	}
	return handed, nil
}

// KeptForGroups answers whether the custom run of playbook in repository
// is refused to p (docs/api-slice-3.md, "The custom run"): the playbook has
// at least one task in project that is not archived, every such task is
// kept for groups, and p is in none of their groups. An admin is never
// refused.
func (s *Service) KeptForGroups(ctx context.Context, p Person, role Role, project, repository int64, playbook string) (bool, error) {
	if role >= Admin {
		return false, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, run_access FROM tasks
		WHERE project_id = ? AND repository_id = ? AND playbook = ? AND archived_at IS NULL`, project, repository, playbook)
	if err != nil {
		return false, fmt.Errorf("access: tasks of %s: %w", playbook, err)
	}
	var ids []int64
	open := false
	for rows.Next() {
		var (
			id        int64
			runAccess string
		)
		if err := rows.Scan(&id, &runAccess); err != nil {
			rows.Close()
			return false, fmt.Errorf("access: tasks of %s: %w", playbook, err)
		}
		ids = append(ids, id)
		open = open || runAccess != "groups"
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("access: tasks of %s: %w", playbook, err)
	}
	if open || len(ids) == 0 {
		return false, nil
	}
	for _, id := range ids {
		var handed bool
		if err := s.db.QueryRowContext(ctx, `SELECT `+handedTo, id, p.ID).Scan(&handed); err != nil {
			return false, fmt.Errorf("access: groups of task %d: %w", id, err)
		}
		if handed {
			return false, nil
		}
	}
	return true, nil
}
