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
	"strings"
)

// stagingPrefix starts the name of a folder a clone is made in before it
// has an id, and syncPrefix, followed by the id and "-", the name of a
// folder a sync builds the new copy in. deletePrefix, followed by the id,
// names the folder a delete moves the checkout to. None can be mistaken
// for an id.
const (
	stagingPrefix = ".connect-"
	syncPrefix    = ".sync-"
	deletePrefix  = ".delete-"
)

// recover cleans up after a mangest that stopped in the middle of a
// connect, a sync or a delete, before anything reads a record. No connect,
// sync or delete is running while New runs, so every such folder is left
// over. A sync's or a delete's folder is removed only once its checkout
// and record agree; if that fails, the folder, with any old copy in it,
// stays for the next start.
func (s *Service) recover() error {
	entries, err := os.ReadDir(s.reposDir)
	if err != nil {
		return fmt.Errorf("repos: read %s: %w", s.reposDir, err)
	}
	for _, e := range entries {
		work := filepath.Join(s.reposDir, e.Name())
		switch {
		case strings.HasPrefix(e.Name(), stagingPrefix):
		case strings.HasPrefix(e.Name(), syncPrefix):
			idText, _, _ := strings.Cut(strings.TrimPrefix(e.Name(), syncPrefix), "-")
			if id, err := strconv.ParseInt(idText, 10, 64); err == nil && id > 0 {
				if err := s.settleSync(id, work); err != nil {
					return fmt.Errorf("repos: finish the interrupted sync of repository %d: %w", id, err)
				}
			}
		case strings.HasPrefix(e.Name(), deletePrefix):
			if id, err := strconv.ParseInt(strings.TrimPrefix(e.Name(), deletePrefix), 10, 64); err == nil && id > 0 {
				if err := s.settleDelete(id, work); err != nil {
					return fmt.Errorf("repos: finish the interrupted delete of repository %d: %w", id, err)
				}
			}
		default:
			continue
		}
		if err := removeTree(work); err != nil {
			return fmt.Errorf("repos: remove an unfinished connect, sync or delete: %w", err)
		}
	}
	return nil
}

// settleDelete puts the checkout a delete moved to aside back in place if
// the delete never removed the record. A delete that removed it did
// happen, and the copy goes.
func (s *Service) settleDelete(id int64, aside string) error {
	ctx, cancel := context.WithTimeoutCause(context.Background(), s.timeout, errTimedOut)
	defer cancel()
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM repositories WHERE id = ?`, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the record: %w", err)
	}
	checkout := s.CheckoutDir(id)
	if _, err := os.Lstat(checkout); err == nil {
		// Not a state a delete leaves; the checkout in place stays.
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.Rename(aside, checkout)
}

// settleSync makes repos/<id> and its record agree again after a sync of
// it stopped at an unknown step, so the record's commit is the checkout's
// HEAD. work is the sync's folder. A sync that did not save its record did
// not happen, so the old copy goes back; one that did keeps the new copy.
func (s *Service) settleSync(id int64, work string) error {
	old := filepath.Join(work, asideName)
	if info, err := os.Lstat(old); err != nil || !info.IsDir() {
		// It stopped before it moved the checkout, which is as it was.
		return nil
	}
	checkout := s.CheckoutDir(id)
	if _, err := os.Lstat(checkout); errors.Is(err, fs.ErrNotExist) {
		// It stopped between moving the old copy out and the new one in,
		// or while putting the old one back after a failed save. Either
		// way the record names the old copy's commit.
		return os.Rename(old, checkout)
	} else if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeoutCause(context.Background(), s.timeout, errTimedOut)
	defer cancel()
	var recorded string
	err := s.db.QueryRowContext(ctx, `SELECT commit_hash FROM repositories WHERE id = ?`, id).Scan(&recorded)
	if errors.Is(err, sql.ErrNoRows) {
		// No record to agree with.
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the record: %w", err)
	}
	head, headErr := s.head(ctx, checkout)
	if headErr == nil && head == recorded {
		// The record was saved; only the old copy is left to remove.
		return nil
	}
	if oldHead, err := s.head(ctx, old); err == nil && oldHead == recorded {
		// The new copy is in place but its record was never saved.
		if err := os.Rename(checkout, filepath.Join(work, "unsaved")); err != nil {
			return fmt.Errorf("move the unsaved copy out: %w", err)
		}
		if err := os.Rename(old, checkout); err != nil {
			return fmt.Errorf("put the old copy back: %w", err)
		}
		return nil
	}
	if headErr != nil {
		return fmt.Errorf("read the checkout's commit: %w", headErr)
	}
	// Neither copy is on the recorded commit, which no step of a sync
	// leaves. Keep the checkout and make the record say what it holds.
	if _, err := s.db.ExecContext(ctx, `UPDATE repositories SET commit_hash = ? WHERE id = ?`, head, id); err != nil {
		return fmt.Errorf("save the checkout's commit: %w", err)
	}
	return nil
}

// head returns the commit a checkout's HEAD is on.
func (s *Service) head(ctx context.Context, checkout string) (string, error) {
	out, err := runGit(ctx, s.reposDir, checkout, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}
