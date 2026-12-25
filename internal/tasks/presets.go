package tasks

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// MaxPresets is how many presets a person keeps per task.
const MaxPresets = 20

// Errors of the preset calls (docs/api-workspace.md, "Run presets").
var (
	ErrPresetNotFound  = errors.New("tasks: no such preset of the person and task")
	ErrPresetNameTaken = errors.New("tasks: the person has a preset of the task by that name")
	ErrPresetLimit     = errors.New("tasks: the person keeps the most presets the task allows")
)

// PresetServer is a server as a preset saved it: its name is kept, since a
// server can be deleted outright.
type PresetServer struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// Preset is a person's own named filling of one task's run form, as stored.
// Values holds strings, json.Numbers, bools and nils.
type Preset struct {
	ID        int64
	Name      string
	Servers   []PresetServer
	Values    map[string]any
	DryRun    bool
	ShowDiff  bool
	UpdatedAt time.Time
}

// PresetInput is what a create or replace saves. Values is a JSON object,
// already checked by the caller.
type PresetInput struct {
	Name     string
	Servers  []PresetServer
	Values   json.RawMessage
	DryRun   bool
	ShowDiff bool
}

// Presets returns person's presets of task, by name without regard to
// case, then id.
func (s *Service) Presets(ctx context.Context, project, task, person int64) ([]Preset, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, servers, run_values, dry_run, show_diff, updated_at
		FROM task_presets WHERE person_id = ? AND project_id = ? AND task_id = ?
		ORDER BY name COLLATE NOCASE, id`, person, project, task)
	if err != nil {
		return nil, fmt.Errorf("list presets: %w", err)
	}
	defer rows.Close()
	list := []Preset{}
	for rows.Next() {
		p, err := scanPreset(rows)
		if err != nil {
			return nil, fmt.Errorf("list presets: %w", err)
		}
		list = append(list, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list presets: %w", err)
	}
	return list, nil
}

// CreatePreset saves a new preset of person for task, or returns
// ErrPresetNameTaken or ErrPresetLimit.
func (s *Service) CreatePreset(ctx context.Context, project, task, person int64, in PresetInput) (Preset, error) {
	return s.savePreset(ctx, project, task, person, 0, in)
}

// ReplacePreset replaces person's preset id of task, or returns
// ErrPresetNotFound or ErrPresetNameTaken.
func (s *Service) ReplacePreset(ctx context.Context, project, task, person, id int64, in PresetInput) (Preset, error) {
	return s.savePreset(ctx, project, task, person, id, in)
}

// savePreset creates (id 0) or replaces a preset. The store begins every
// transaction with the write lock, so the name and limit checks hold until
// the write.
func (s *Service) savePreset(ctx context.Context, project, task, person, id int64, in PresetInput) (Preset, error) {
	srv, err := json.Marshal(in.Servers)
	if err != nil {
		return Preset{}, fmt.Errorf("save preset: %w", err)
	}
	if in.Servers == nil {
		srv = []byte("[]")
	}
	var out Preset
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		if id != 0 {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM task_presets WHERE id = ? AND person_id = ? AND project_id = ? AND task_id = ?`,
				id, person, project, task).Scan(&n); err != nil {
				return fmt.Errorf("save preset: %w", err)
			}
			if n == 0 {
				return ErrPresetNotFound
			}
		}
		var clash, count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE name = ? COLLATE NOCASE AND id != ?), count(*)
			FROM task_presets WHERE person_id = ? AND task_id = ?`, in.Name, id, person, task).Scan(&clash, &count); err != nil {
			return fmt.Errorf("save preset: %w", err)
		}
		if clash > 0 {
			return ErrPresetNameTaken
		}
		now := s.nowText()
		if id == 0 {
			if count >= MaxPresets {
				return ErrPresetLimit
			}
			res, err := tx.ExecContext(ctx, `INSERT INTO task_presets
				(person_id, project_id, task_id, name, servers, run_values, dry_run, show_diff, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, person, project, task, in.Name, string(srv), string(in.Values), in.DryRun, in.ShowDiff, now, now)
			if err != nil {
				return fmt.Errorf("save preset: %w", err)
			}
			if id, err = res.LastInsertId(); err != nil {
				return fmt.Errorf("save preset: %w", err)
			}
		} else if _, err := tx.ExecContext(ctx, `UPDATE task_presets SET name = ?, servers = ?, run_values = ?, dry_run = ?, show_diff = ?, updated_at = ?
			WHERE id = ?`, in.Name, string(srv), string(in.Values), in.DryRun, in.ShowDiff, now, id); err != nil {
			return fmt.Errorf("save preset: %w", err)
		}
		p, err := scanPreset(tx.QueryRowContext(ctx, `SELECT id, name, servers, run_values, dry_run, show_diff, updated_at
			FROM task_presets WHERE id = ?`, id))
		if err != nil {
			return fmt.Errorf("save preset: %w", err)
		}
		out = p
		return nil
	})
	return out, err
}

// DeletePreset deletes person's preset id of task, or returns
// ErrPresetNotFound.
func (s *Service) DeletePreset(ctx context.Context, project, task, person, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM task_presets WHERE id = ? AND person_id = ? AND project_id = ? AND task_id = ?`,
		id, person, project, task)
	if err != nil {
		return fmt.Errorf("delete preset: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete preset: %w", err)
	}
	if n == 0 {
		return ErrPresetNotFound
	}
	return nil
}

func scanPreset(row interface{ Scan(...any) error }) (Preset, error) {
	var (
		p             Preset
		srv, vals, at string
	)
	if err := row.Scan(&p.ID, &p.Name, &srv, &vals, &p.DryRun, &p.ShowDiff, &at); err != nil {
		return Preset{}, err
	}
	if err := json.Unmarshal([]byte(srv), &p.Servers); err != nil {
		return Preset{}, fmt.Errorf("preset %d: servers: %w", p.ID, err)
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(vals)))
	dec.UseNumber()
	if err := dec.Decode(&p.Values); err != nil {
		return Preset{}, fmt.Errorf("preset %d: values: %w", p.ID, err)
	}
	var err error
	if p.UpdatedAt, err = time.Parse(time.RFC3339, at); err != nil {
		return Preset{}, fmt.Errorf("preset %d: updated_at: %w", p.ID, err)
	}
	return p, nil
}
