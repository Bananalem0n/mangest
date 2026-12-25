package tasks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const taskColumns = `id, project_id, repository_id, playbook, slug, name, summary, guidance, changes_servers,
	timeout_seconds, origin, source_path, source_error, version, playbook_status, run_access,
	created_by, created_at, updated_by, updated_at, archived_at,
	EXISTS (SELECT 1 FROM task_standards ts WHERE ts.task_id = tasks.id)`

type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func scanTask(row interface{ Scan(...any) error }) (Task, error) {
	var (
		t                Task
		createdBy, updBy sql.NullInt64
		created, updated string
		archived         sql.NullString
	)
	if err := row.Scan(&t.ID, &t.ProjectID, &t.RepositoryID, &t.Playbook, &t.Slug, &t.Name, &t.Summary, &t.Guidance,
		&t.ChangesServers, &t.TimeoutSeconds, &t.Origin, &t.SourcePath, &t.SourceError, &t.Version,
		&t.PlaybookStatus, &t.RunAccess, &createdBy, &created, &updBy, &updated, &archived, &t.Standard); err != nil {
		return Task{}, err
	}
	if createdBy.Valid {
		t.CreatedByUserID = &createdBy.Int64
	}
	if updBy.Valid {
		t.UpdatedByUserID = &updBy.Int64
	}
	var err error
	if t.CreatedAt, err = time.Parse(time.RFC3339, created); err != nil {
		return Task{}, fmt.Errorf("task %d: created_at: %w", t.ID, err)
	}
	if t.UpdatedAt, err = time.Parse(time.RFC3339, updated); err != nil {
		return Task{}, fmt.Errorf("task %d: updated_at: %w", t.ID, err)
	}
	if archived.Valid {
		at, err := time.Parse(time.RFC3339, archived.String)
		if err != nil {
			return Task{}, fmt.Errorf("task %d: archived_at: %w", t.ID, err)
		}
		t.ArchivedAt = &at
	}
	t.Fields, t.Groups, t.PlaybookHosts = []Field{}, []GroupRef{}, []string{}
	return t, nil
}

// fill reads each task's fields and groups.
func fill(ctx context.Context, q querier, list []Task) error {
	for i := range list {
		t := &list[i]
		rows, err := q.QueryContext(ctx, `SELECT variable, label, kind, default_json, choices_json, help, required, credential_kind, credential_id
			FROM task_fields WHERE task_id = ? ORDER BY position`, t.ID)
		if err != nil {
			return fmt.Errorf("read the fields of task %d: %w", t.ID, err)
		}
		for rows.Next() {
			var (
				f            Field
				def, choices string
				credID       sql.NullInt64
			)
			if err := rows.Scan(&f.Variable, &f.Label, &f.Kind, &def, &choices, &f.Help, &f.Required, &f.CredentialKind, &credID); err != nil {
				rows.Close()
				return fmt.Errorf("read the fields of task %d: %w", t.ID, err)
			}
			if credID.Valid {
				v := credID.Int64
				f.CredentialID = &v
			}
			if err := decodeJSON(def, &f.Default); err != nil {
				rows.Close()
				return fmt.Errorf("task %d field %s default: %w", t.ID, f.Variable, err)
			}
			if err := decodeJSON(choices, &f.Choices); err != nil {
				rows.Close()
				return fmt.Errorf("task %d field %s choices: %w", t.ID, f.Variable, err)
			}
			if f.Choices == nil {
				f.Choices = []any{}
			}
			t.Fields = append(t.Fields, f)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read the fields of task %d: %w", t.ID, err)
		}
		grows, err := q.QueryContext(ctx, `SELECT g.id, g.name FROM task_groups tg JOIN user_groups g ON g.id = tg.group_id
			WHERE tg.task_id = ? ORDER BY g.id`, t.ID)
		if err != nil {
			return fmt.Errorf("read the groups of task %d: %w", t.ID, err)
		}
		for grows.Next() {
			var g GroupRef
			if err := grows.Scan(&g.ID, &g.Name); err != nil {
				grows.Close()
				return fmt.Errorf("read the groups of task %d: %w", t.ID, err)
			}
			t.Groups = append(t.Groups, g)
		}
		grows.Close()
		if err := grows.Err(); err != nil {
			return fmt.Errorf("read the groups of task %d: %w", t.ID, err)
		}
		t.Pins = []Pin{}
		prows, err := q.QueryContext(ctx, `SELECT tp.environment_id, e.name, tp.group_name
			FROM task_pins tp JOIN environments e ON e.id = tp.environment_id
			WHERE tp.task_id = ? ORDER BY tp.position`, t.ID)
		if err != nil {
			return fmt.Errorf("read the pins of task %d: %w", t.ID, err)
		}
		for prows.Next() {
			var p Pin
			if err := prows.Scan(&p.EnvironmentID, &p.EnvironmentName, &p.GroupName); err != nil {
				prows.Close()
				return fmt.Errorf("read the pins of task %d: %w", t.ID, err)
			}
			t.Pins = append(t.Pins, p)
		}
		prows.Close()
		if err := prows.Err(); err != nil {
			return fmt.Errorf("read the pins of task %d: %w", t.ID, err)
		}
		t.PinnedServerIDs = []int64{}
		srows, err := q.QueryContext(ctx, `SELECT DISTINCT s.id
			FROM servers s
			JOIN server_groups sg ON sg.server_id = s.id
			JOIN task_pins tp ON tp.environment_id = s.environment_id AND tp.group_name = sg.name
			WHERE tp.task_id = ? AND s.project_id = ? AND s.in_inventory = 1
			ORDER BY s.id`, t.ID, t.ProjectID)
		if err != nil {
			return fmt.Errorf("resolve pinned servers of task %d: %w", t.ID, err)
		}
		for srows.Next() {
			var sid int64
			if err := srows.Scan(&sid); err != nil {
				srows.Close()
				return fmt.Errorf("resolve pinned servers of task %d: %w", t.ID, err)
			}
			t.PinnedServerIDs = append(t.PinnedServerIDs, sid)
		}
		srows.Close()
		if err := srows.Err(); err != nil {
			return fmt.Errorf("resolve pinned servers of task %d: %w", t.ID, err)
		}
		var defJSON string
		err = q.QueryRowContext(ctx, `SELECT definition_json FROM task_versions WHERE task_id = ? AND version = ?`, t.ID, t.Version).Scan(&defJSON)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read version %d of task %d: %w", t.Version, t.ID, err)
		}
		if err == nil && strings.Contains(defJSON, `"evidence"`) {
			d, derr := decodeDefinition(defJSON)
			if derr != nil {
				return fmt.Errorf("decode version %d of task %d: %w", t.Version, t.ID, derr)
			}
			t.Evidence = d.Evidence
		}
	}
	return nil
}

func decodeJSON(text string, into any) error {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	return dec.Decode(into)
}

func encodeJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		// Values come from a checked definition: strings, numbers, bools.
		panic(fmt.Sprintf("tasks: encode %v: %v", v, err))
	}
	return string(b)
}

// get reads one task of project.
func get(ctx context.Context, q querier, project, id int64) (Task, error) {
	t, err := scanTask(q.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM tasks WHERE project_id = ? AND id = ?`, project, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, ErrNotFound
	}
	if err != nil {
		return Task{}, fmt.Errorf("read task %d: %w", id, err)
	}
	list := []Task{t}
	if err := fill(ctx, q, list); err != nil {
		return Task{}, err
	}
	return list[0], nil
}

// Get returns a task of project, archived or not, with its playbook's
// hosts when its playbook is present.
func (s *Service) Get(ctx context.Context, project, id int64) (Task, error) {
	t, err := get(ctx, s.db, project, id)
	if err != nil {
		return Task{}, err
	}
	list := []Task{t}
	s.addHosts(ctx, list)
	return list[0], nil
}

// Filter picks the tasks List returns.
type Filter struct {
	Archived     bool
	RepositoryID int64
}

func fillLastRuns(ctx context.Context, q querier, project int64, list []Task) error {
	if len(list) == 0 {
		return nil
	}
	rows, err := q.QueryContext(ctx, `SELECT task_id, status, started_at FROM runs
		WHERE id IN (
			SELECT max(id) FROM runs WHERE project_id = ? AND task_id IS NOT NULL GROUP BY task_id
		)`, project)
	if err != nil {
		return fmt.Errorf("read task last runs: %w", err)
	}
	defer rows.Close()
	byID := make(map[int64]*Task, len(list))
	for i := range list {
		byID[list[i].ID] = &list[i]
	}
	for rows.Next() {
		var id int64
		var last TaskLastRun
		if err := rows.Scan(&id, &last.Status, &last.StartedAt); err != nil {
			return fmt.Errorf("read task last runs: %w", err)
		}
		if t := byID[id]; t != nil {
			t.LastRun = &last
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read task last runs: %w", err)
	}
	return nil
}

// List returns the tasks of project, ordered by id.
func (s *Service) List(ctx context.Context, project int64, f Filter) ([]Task, error) {
	query := `SELECT ` + taskColumns + ` FROM tasks WHERE project_id = ?`
	args := []any{project}
	if !f.Archived {
		query += ` AND archived_at IS NULL`
	}
	if f.RepositoryID != 0 {
		query += ` AND repository_id = ?`
		args = append(args, f.RepositoryID)
	}
	rows, err := s.db.QueryContext(ctx, query+` ORDER BY id`, args...)
	if err != nil {
		return nil, fmt.Errorf("list tasks: %w", err)
	}
	list := []Task{}
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			rows.Close()
			return nil, fmt.Errorf("list tasks: %w", err)
		}
		list = append(list, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list tasks: %w", err)
	}
	if err := fill(ctx, s.db, list); err != nil {
		return nil, err
	}
	s.addHosts(ctx, list)
	if err := fillLastRuns(ctx, s.db, project, list); err != nil {
		return nil, err
	}
	return list, nil
}
