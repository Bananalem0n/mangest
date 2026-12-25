package repos

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// List returns every repository of project, ordered by id.
func (s *Service) List(ctx context.Context, project int64) ([]Repository, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+columns+` FROM repositories WHERE project_id = ? ORDER BY id`,
		project)
	if err != nil {
		return nil, fmt.Errorf("list repositories: %w", err)
	}
	defer rows.Close()
	out := []Repository{}
	for rows.Next() {
		r, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list repositories: %w", err)
	}
	rows.Close()
	for i := range out {
		if err := s.withHostKey(ctx, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Get returns one repository project may use, or ErrNotFound. It is the
// one answer to "which repositories may this project use": for now, its
// own. A repository of another project is not found.
func (s *Service) Get(ctx context.Context, project, id int64) (Repository, error) {
	r, err := scan(s.db.QueryRowContext(ctx, `SELECT `+columns+` FROM repositories WHERE project_id = ? AND id = ?`,
		project, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Repository{}, ErrNotFound
	}
	if err != nil {
		return Repository{}, err
	}
	return r, s.withHostKey(ctx, &r)
}

// byID returns one repository whatever its project, for work the caller
// has already scoped: a sync, scan or export the API reached through Get.
func (s *Service) byID(ctx context.Context, id int64) (Repository, error) {
	r, err := scan(s.db.QueryRowContext(ctx, `SELECT `+columns+` FROM repositories WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Repository{}, ErrNotFound
	}
	if err != nil {
		return Repository{}, err
	}
	return r, s.withHostKey(ctx, &r)
}

const columns = `id, project_id, name, url, branch, commit_hash, synced_at, created_at,
	sync_status, sync_error, sync_detail, sync_failed_at, task_files, auto_tasks, auth_credential_id`

type scanner interface{ Scan(dest ...any) error }

func scan(row scanner) (Repository, error) {
	var (
		r               Repository
		synced, created string
		failedAt        sql.NullString
		authCred        sql.NullInt64
	)
	if err := row.Scan(&r.ID, &r.ProjectID, &r.Name, &r.URL, &r.Branch, &r.Commit, &synced, &created,
		&r.SyncStatus, &r.SyncError, &r.SyncDetail, &failedAt, &r.TaskFiles, &r.AutoTasks, &authCred); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Repository{}, err
		}
		return Repository{}, fmt.Errorf("read repository: %w", err)
	}
	if authCred.Valid {
		v := authCred.Int64
		r.AuthCredentialID = &v
	}
	var err error
	if r.SyncedAt, err = time.Parse(time.RFC3339, synced); err != nil {
		return Repository{}, fmt.Errorf("repository %d: synced_at: %w", r.ID, err)
	}
	if r.CreatedAt, err = time.Parse(time.RFC3339, created); err != nil {
		return Repository{}, fmt.Errorf("repository %d: created_at: %w", r.ID, err)
	}
	if failedAt.Valid {
		t, err := time.Parse(time.RFC3339, failedAt.String)
		if err != nil {
			return Repository{}, fmt.Errorf("repository %d: sync_failed_at: %w", r.ID, err)
		}
		t = t.UTC()
		r.SyncFailedAt = &t
	}
	return r, nil
}
