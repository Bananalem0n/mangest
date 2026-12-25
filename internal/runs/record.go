package runs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"mangest/internal/store"
)

// record writes the run, running, and its chosen servers, once claimable
// agrees in the same transaction. The store begins every transaction with
// the write lock, so no other run can claim a server between the check and
// the insert. It puts a in active before the run is committed.
func (s *Service) record(ctx context.Context, c checked, version string, notes []string, a *active) (id int64, err error) {
	tags, _ := json.Marshal(c.Tags)
	skipTags, _ := json.Marshal(c.SkipTags)
	notesJSON, _ := json.Marshal(notes)
	now := s.now().UTC().Truncate(time.Second)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("record run: %w", err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, rollback(tx))
		}
	}()
	if err = checkStopped(ctx, tx, c.ProjectID); err != nil {
		return 0, err
	}
	if err = checkExecutionPolicy(ctx, tx, c); err != nil {
		return 0, err
	}
	if err = claimable(ctx, tx, c); err != nil {
		return 0, err
	}
	inventoryPath, invRepo, invCommit := "", int64(0), ""
	if c.File != nil {
		inventoryPath, invRepo, invCommit = c.File.Path, c.RepositoryID, c.Commit
		if c.File.RepositoryID != 0 {
			invRepo, invCommit = c.File.RepositoryID, c.File.Commit
		}
	}
	starter := starterID(c.StartedBy)
	if c.StartedByUserID > 0 {
		starter = c.StartedByUserID
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO runs (project_id, repository_id, playbook, arguments_json, dry_run, show_diff,
		tags_json, skip_tags_json, timeout_seconds, status, reason, message, notes_json, commit_hash,
		used_last_commit, ansible_version, started_by, started_by_user_id, inventory_path, confirmed_protected,
		started_at, finished_at, exit_code, task_id, task_name, task_version, inventory_repository_id, inventory_commit,
		approval_id, revision_role)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, '', ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, NULL, ?, ?, ?, ?, ?, ?, ?)`,
		c.ProjectID, c.RepositoryID, c.Playbook, c.argumentsJSON, c.DryRun, c.ShowDiff, string(tags), string(skipTags),
		c.TimeoutSeconds, StatusRunning, string(notesJSON), c.Commit, c.UsedLastCommit, version,
		c.StartedBy, starter, inventoryPath, c.ConfirmProtected, now.Format(time.RFC3339),
		nullID(c.TaskID), c.TaskName, nullID(int64(c.TaskVersion)), nullID(invRepo), invCommit,
		nullID(c.ApprovalID), nullRole(c.RevisionRole))
	if err != nil {
		return 0, fmt.Errorf("record run: %w", err)
	}
	if id, err = res.LastInsertId(); err != nil {
		return 0, fmt.Errorf("record run: %w", err)
	}
	// Where each server was when the run started, so the history still
	// says it after the server changes.
	for i, srv := range c.Servers {
		if _, err = tx.ExecContext(ctx, `INSERT INTO run_servers (run_id, position, server_id, server_name, environment, address)
			VALUES (?, ?, ?, ?, ?, ?)`, id, i, srv.ID, srv.Name, srv.Environment.Name, srv.Address); err != nil {
			return 0, fmt.Errorf("record run servers: %w", err)
		}
	}
	// Who started the run, from what and with what, in the same
	// transaction: no run is recorded without its evidence.
	if err = s.recordEvidence(ctx, tx, id, c, now); err != nil {
		return 0, err
	}
	s.mu.Lock()
	if s.stopping {
		s.mu.Unlock()
		return 0, ErrStopping
	}
	s.active[id] = a
	s.mu.Unlock()
	if err = tx.Commit(); err != nil {
		s.mu.Lock()
		delete(s.active, id)
		s.mu.Unlock()
		return 0, fmt.Errorf("record run: %w", err)
	}
	return id, nil
}

// nullID is id, or NULL for 0.
func nullID(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

// nullRole is a bound run's revision_role, or NULL for any other run.
func nullRole(role string) any {
	if role == "" {
		return nil
	}
	return role
}

// starterID is the account recorded beside a run's starter when the
// request names none. "admin" is the account migration 0006 made for slice
// 1's starter, and the one it gave the runs recorded before; any other name
// has no account.
func starterID(startedBy string) any {
	if startedBy == DefaultStartedBy {
		return int64(store.AdminUserID)
	}
	return nil
}

func rollback(tx *sql.Tx) error {
	if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
		return fmt.Errorf("roll back: %w", err)
	}
	return nil
}
