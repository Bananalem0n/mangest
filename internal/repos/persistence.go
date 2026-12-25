package repos

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"mangest/internal/audit"
)

// record inserts repo with the event repository.connected and moves its
// clone from staging to repos/<id> in one transaction. On any failure
// neither the record, its event nor repos/<id> is left, and staging, if it
// still exists, is the caller's to remove.
func (s *Service) record(ctx context.Context, repo Repository, staging string) (id int64, err error) {
	s.finalize.Lock()
	defer s.finalize.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("record repository: begin: %w", err)
	}
	moved := ""
	defer func() {
		if err == nil {
			return
		}
		if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) {
			err = errors.Join(err, fmt.Errorf("rollback: %w", rbErr))
		}
		if moved != "" {
			// It is the clone just made, and its id is not recorded, so
			// nothing else uses this folder.
			if rmErr := removeTree(moved); rmErr != nil {
				err = errors.Join(err, fmt.Errorf("remove %s: %w", moved, rmErr))
			}
		}
	}()

	var final string
	for tries := 0; ; tries++ {
		res, err := tx.ExecContext(ctx, `INSERT INTO repositories
			(project_id, name, url, branch, commit_hash, synced_at, created_by, created_at, auto_tasks, auth_credential_id)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			repo.ProjectID, repo.Name, repo.URL, repo.Branch, repo.Commit,
			repo.SyncedAt.Format(time.RFC3339), creatorID(ctx), repo.CreatedAt.Format(time.RFC3339), repo.AutoTasks, nullID(repo.AuthCredentialID))
		if isUniqueViolation(err) {
			return 0, ErrNameTaken
		}
		if err != nil {
			return 0, fmt.Errorf("insert repository: %w", err)
		}
		if id, err = res.LastInsertId(); err != nil {
			return 0, fmt.Errorf("insert repository: %w", err)
		}
		final = s.CheckoutDir(id)
		_, err = os.Lstat(final)
		if errors.Is(err, fs.ErrNotExist) {
			break
		}
		if err != nil {
			return 0, fmt.Errorf("check %s: %w", final, err)
		}
		// Something is already at repos/<id>. It is no record's, but it
		// is not mangest's to remove either: it may be someone's files,
		// or even the repository being connected. Give up the id and take
		// the next; AUTOINCREMENT never gives this one out again.
		if tries == 100 {
			return 0, fmt.Errorf("record repository: %s and the 100 folders after it are in the way", final)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM repositories WHERE id = ?`, id); err != nil {
			return 0, fmt.Errorf("skip id %d: %w", id, err)
		}
	}
	if err := audit.Record(ctx, tx, audit.Event{ProjectID: repo.ProjectID, Action: "repository.connected",
		SubjectType: "repository", SubjectID: id, SubjectName: repo.Name, At: repo.CreatedAt}); err != nil {
		return 0, err
	}
	if err := os.Rename(staging, final); err != nil {
		return 0, fmt.Errorf("move the clone into place: %w", err)
	}
	moved = final
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("record repository: commit: %w", err)
	}
	return id, nil
}

func oneRow(res sql.Result) error {
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("count changed rows: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func nullID(v *int64) any {
	if v == nil || *v == 0 {
		return nil
	}
	return *v
}

func isUniqueViolation(err error) bool {
	var se *sqlite.Error
	return errors.As(err, &se) && se.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE
}
