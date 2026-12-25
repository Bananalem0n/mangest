package tasks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Version is one saved definition, as the list of versions shows it.
type Version struct {
	Version       int    `json:"version"`
	Note          string `json:"note"`
	SourceCommit  string `json:"source_commit"`
	SavedByUserID *int64 `json:"saved_by_user_id"`
	// SavedBy is the person's display name, or "mangest" for a read of a
	// file.
	SavedBy string    `json:"saved_by"`
	SavedAt time.Time `json:"saved_at"`
}

// VersionDetail is a version with its definition and what changed from
// the version before.
type VersionDetail struct {
	Version
	Definition Definition                    `json:"definition"`
	Changes    map[string][2]json.RawMessage `json:"changes"`
}

const versionColumns = `v.version, v.note, v.source_commit, v.saved_by, coalesce(u.display_name, 'mangest'), v.saved_at, v.definition_json`

func scanVersion(row interface{ Scan(...any) error }) (VersionDetail, error) {
	var (
		v       VersionDetail
		by      sql.NullInt64
		at, def string
	)
	if err := row.Scan(&v.Version.Version, &v.Note, &v.SourceCommit, &by, &v.SavedBy, &at, &def); err != nil {
		return VersionDetail{}, err
	}
	if by.Valid {
		v.SavedByUserID = &by.Int64
	}
	var err error
	if v.SavedAt, err = time.Parse(time.RFC3339, at); err != nil {
		return VersionDetail{}, fmt.Errorf("version %d: saved_at: %w", v.Version.Version, err)
	}
	if v.Definition, err = decodeDefinition(def); err != nil {
		return VersionDetail{}, err
	}
	return v, nil
}

func (s *Service) version(ctx context.Context, q querier, task int64, n int) (VersionDetail, error) {
	v, err := scanVersion(q.QueryRowContext(ctx, `SELECT `+versionColumns+` FROM task_versions v
		LEFT JOIN users u ON u.id = v.saved_by WHERE v.task_id = ? AND v.version = ?`, task, n))
	if errors.Is(err, sql.ErrNoRows) {
		return VersionDetail{}, ErrVersionNotFound
	}
	if err != nil {
		return VersionDetail{}, fmt.Errorf("read version %d of task %d: %w", n, task, err)
	}
	return v, nil
}

// Versions lists a task's versions, newest first, without their
// definitions.
func (s *Service) Versions(ctx context.Context, project, id int64) ([]Version, error) {
	if _, err := get(ctx, s.db, project, id); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+versionColumns+` FROM task_versions v
		LEFT JOIN users u ON u.id = v.saved_by WHERE v.task_id = ? ORDER BY v.version DESC`, id)
	if err != nil {
		return nil, fmt.Errorf("list the versions of task %d: %w", id, err)
	}
	defer rows.Close()
	out := []Version{}
	for rows.Next() {
		v, err := scanVersion(rows)
		if err != nil {
			return nil, fmt.Errorf("list the versions of task %d: %w", id, err)
		}
		out = append(out, v.Version)
	}
	return out, rows.Err()
}

// VersionDetail returns version n of a task with its definition and what
// changed from the version before.
func (s *Service) VersionDetail(ctx context.Context, project, id int64, n int) (VersionDetail, error) {
	if _, err := get(ctx, s.db, project, id); err != nil {
		return VersionDetail{}, err
	}
	v, err := s.version(ctx, s.db, id, n)
	if err != nil {
		return VersionDetail{}, err
	}
	v.Changes = map[string][2]json.RawMessage{}
	if n > 1 {
		prev, err := s.version(ctx, s.db, id, n-1)
		if err != nil {
			return VersionDetail{}, err
		}
		if v.Changes, err = changesBetween(prev.Definition, v.Definition); err != nil {
			return VersionDetail{}, err
		}
	}
	return v, nil
}

// CurrentVersion is the task's version now, read without its playbook's
// hosts, so it does not wait for the repository: a run that holds the
// repository calls it.
func (s *Service) CurrentVersion(ctx context.Context, project, id int64) (int, error) {
	t, err := get(ctx, s.db, project, id)
	if err != nil {
		return 0, err
	}
	return t.Version, nil
}
