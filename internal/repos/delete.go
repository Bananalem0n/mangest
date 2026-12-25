package repos

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"

	"mangest/internal/audit"
)

// Delete removes a repository's record of project, with the event
// repository.deleted, and its checkout, or returns ErrNotFound, or a
// *BusyError while a run of it is running. It waits for a sync of the same
// repository to finish. A delete that fails changes nothing. Once the
// record is removed the repository is deleted: if its old checkout cannot
// be removed then, Delete returns a *LeftoverError and the next start
// removes the copy.
func (s *Service) Delete(ctx context.Context, project, id int64) error {
	unlock, err := s.locks.lock(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	lost, err := s.deleteRecord(ctx, project, id)
	if err != nil {
		return err
	}
	if lost != nil {
		if err := s.dropGitLine(context.WithoutCancel(ctx), project, *lost); err != nil {
			return fmt.Errorf("repository %d was deleted, but the line of its git host was not removed from the git host key file: %w", id, err)
		}
	}
	// Also removes a copy an earlier delete of this id could not put back.
	aside := s.deleteAside(id)
	if err := removeTree(aside); err != nil {
		return &LeftoverError{ID: id, Path: aside, Err: err}
	}
	return nil
}

// deleteAside is the folder a delete moves repository id's checkout to
// before it removes the record. Ids are never given out again, so the
// name is the delete's alone.
func (s *Service) deleteAside(id int64) string {
	return filepath.Join(s.reposDir, deletePrefix+strconv.FormatInt(id, 10))
}

// deleteRecord deletes the record unless a run of it is running, after it
// moves the checkout aside, and puts the checkout back if the record
// stays. The checkout is only moved inside the repos folder, which needs
// no write permission on the checkout itself, and a move either happens
// or not, so the checkout is never half removed while its record exists.
// The store begins every transaction with the write lock, so no run can
// start between the check and the delete; a run's start checks that the
// repository is still recorded in its own transaction.
func (s *Service) deleteRecord(ctx context.Context, project, id int64) (lost *gitHostPort, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("delete repository: %w", err)
	}
	moved := false
	defer func() {
		if err == nil {
			return
		}
		// Back before the rollback lets a run start on the record. If
		// this fails too, the next start puts the checkout back.
		if moved {
			if rerr := os.Rename(s.deleteAside(id), s.CheckoutDir(id)); rerr != nil {
				err = errors.Join(err, fmt.Errorf("delete repository: put the checkout back: %w", rerr))
			}
		}
		if rerr := tx.Rollback(); rerr != nil && !errors.Is(rerr, sql.ErrTxDone) {
			err = errors.Join(err, fmt.Errorf("roll back: %w", rerr))
		}
	}()
	var name, url string
	err = tx.QueryRowContext(ctx, `SELECT name, url FROM repositories WHERE project_id = ? AND id = ?`, project, id).Scan(&name, &url)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("delete repository: %w", err)
	}
	var runID int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM runs WHERE repository_id = ? AND status = 'running'
		ORDER BY id LIMIT 1`, id).Scan(&runID)
	switch {
	case err == nil:
		// A run is only recorded for a repository that exists.
		return nil, &BusyError{ID: id, RunID: runID}
	case !errors.Is(err, sql.ErrNoRows):
		return nil, fmt.Errorf("delete repository: %w", err)
	}
	var followed bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM inventory_sources WHERE repository_id = ?)`,
		id).Scan(&followed); err != nil {
		return nil, fmt.Errorf("delete repository: %w", err)
	}
	if followed {
		return nil, ErrInUse
	}
	if moved, err = s.moveAside(id); err != nil {
		return nil, err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM repositories WHERE id = ?`, id)
	if err != nil {
		return nil, fmt.Errorf("delete repository: %w", err)
	}
	if err = oneRow(res); err != nil {
		return nil, err
	}
	if err = audit.Record(ctx, tx, audit.Event{ProjectID: project, Action: "repository.deleted",
		SubjectType: "repository", SubjectID: id, SubjectName: name, At: s.now()}); err != nil {
		return nil, err
	}
	if lost, err = s.loseGitHostKey(ctx, tx, project, url); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, fmt.Errorf("delete repository: %w", err)
	}
	return lost, nil
}

// moveAside moves repository id's checkout to deleteAside, and reports
// whether there was a checkout to move. A record whose checkout is missing
// can still be deleted.
func (s *Service) moveAside(id int64) (bool, error) {
	checkout := s.CheckoutDir(id)
	if _, err := os.Lstat(checkout); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("delete repository: %w", err)
	}
	if err := os.Rename(checkout, s.deleteAside(id)); err != nil {
		return false, fmt.Errorf("delete repository: move the checkout aside: %w", err)
	}
	return true, nil
}

// LeftoverError means a repository was deleted, but the copy of its old
// checkout at Path could not be removed. The next start removes it.
type LeftoverError struct {
	ID   int64
	Path string
	Err  error
}

func (e *LeftoverError) Error() string {
	return fmt.Sprintf("repository %d was deleted, but its old checkout at %s was not removed: %v", e.ID, e.Path, e.Err)
}

func (e *LeftoverError) Unwrap() error { return e.Err }

// BusyError means a repository has a running run.
type BusyError struct {
	ID    int64
	RunID int64
}

func (e *BusyError) Error() string {
	return fmt.Sprintf("repository %d has running run %d", e.ID, e.RunID)
}
