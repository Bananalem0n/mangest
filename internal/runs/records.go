package runs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Limits of List, from docs/api.md, section Calls.
const (
	DefaultListLimit = 50
	MaxListLimit     = 500
)

// Statuses lists every run status.
var Statuses = []string{StatusRunning, StatusSucceeded, StatusFailed, StatusCancelled, StatusTimedOut}

// Filter picks the runs List returns. Zero values do not filter.
type Filter struct {
	// ProjectID picks the runs of one project.
	ProjectID    int64
	RepositoryID int64
	ServerID     int64
	Status       string
	// StartedByUserID picks the runs one account started.
	StartedByUserID int64
	// TaskID picks the runs of one task.
	TaskID int64
	// Since picks the runs that started at or after it, when not zero.
	Since time.Time
	// Limit is 0 for DefaultListLimit.
	Limit int
}

const runColumns = `id, project_id, repository_id, playbook, arguments_json, dry_run, show_diff, tags_json, skip_tags_json,
	timeout_seconds, status, reason, message, notes_json, commit_hash, used_last_commit,
	ansible_version, started_by, started_by_user_id, inventory_path, confirmed_protected,
	started_at, finished_at, exit_code, ran_for_real_json, task_id, task_name, task_version,
	inventory_repository_id, inventory_commit`

type scanner interface{ Scan(dest ...any) error }

// olderDryRunNote stands in a dry run's notes, when it is read, for the
// note an older mangest stored on every dry run (docs/api.md, "notes").
// That note claimed more than a dry run can show, and that version ran
// Ansible without the markers that tell which tasks ran for real, so what
// the run did is not known. The stored notes are left as they are.
const olderDryRunNote = "mangest cannot tell whether this dry run changed anything: an older version of mangest ran it and did not record which tasks ran for real. Run it again as a dry run to find out."

// replaceOlderDryRunNote puts olderDryRunNote in place of the note an
// older mangest stored on a dry run, and keeps the other notes. This
// version writes no note that starts "Dry run:" other than AllDryNote, so
// any other is that one.
func replaceOlderDryRunNote(notes []string) []string {
	out := make([]string, 0, len(notes))
	for _, n := range notes {
		if strings.HasPrefix(n, "Dry run:") && n != AllDryNote {
			n = olderDryRunNote
		}
		if n != olderDryRunNote || !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// scanRun reads the runColumns of one row, without the run's servers.
func scanRun(row scanner) (Run, error) {
	var (
		r                                       Run
		args, tags, skipTags, notes, ranForReal string
		reason, finishedAt                      sql.NullString
		exitCode, starterID, taskID, taskVer    sql.NullInt64
		invRepo                                 sql.NullInt64
		startedAt                               string
	)
	if err := row.Scan(&r.ID, &r.ProjectID, &r.RepositoryID, &r.Playbook, &args, &r.DryRun, &r.ShowDiff, &tags, &skipTags,
		&r.TimeoutSeconds, &r.Status, &reason, &r.Message, &notes, &r.Commit, &r.UsedLastCommit,
		&r.AnsibleVersion, &r.StartedBy, &starterID, &r.InventoryPath, &r.ConfirmedProtected,
		&startedAt, &finishedAt, &exitCode, &ranForReal, &taskID, &r.TaskName, &taskVer,
		&invRepo, &r.InventoryCommit); err != nil {
		return Run{}, err
	}
	if taskID.Valid {
		r.TaskID = &taskID.Int64
	}
	if invRepo.Valid {
		r.InventoryRepositoryID = &invRepo.Int64
	}
	if taskVer.Valid {
		v := int(taskVer.Int64)
		r.TaskVersion = &v
	}
	if starterID.Valid {
		r.StartedByUserID = &starterID.Int64
	}
	r.Arguments = json.RawMessage(args)
	for _, f := range []struct {
		text string
		into *[]string
	}{{tags, &r.Tags}, {skipTags, &r.SkipTags}, {notes, &r.Notes}, {ranForReal, &r.RanForReal}} {
		if err := json.Unmarshal([]byte(f.text), f.into); err != nil {
			return Run{}, fmt.Errorf("run %d: %w", r.ID, err)
		}
	}
	if r.DryRun {
		r.Notes = replaceOlderDryRunNote(r.Notes)
	}
	var err error
	if r.StartedAt, err = time.Parse(time.RFC3339, startedAt); err != nil {
		return Run{}, fmt.Errorf("run %d: %w", r.ID, err)
	}
	if reason.Valid {
		r.Reason = &reason.String
	}
	if finishedAt.Valid {
		t, err := time.Parse(time.RFC3339, finishedAt.String)
		if err != nil {
			return Run{}, fmt.Errorf("run %d: %w", r.ID, err)
		}
		r.FinishedAt = &t
	}
	if exitCode.Valid {
		code := int(exitCode.Int64)
		r.ExitCode = &code
	}
	r.ServerIDs, r.Results = []int64{}, []Result{}
	return r, nil
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// addServers fills in the chosen servers and, for runs that ended, their
// results. Every run in list must have been read by scanRun.
func addServers(ctx context.Context, q querier, list []Run) error {
	if len(list) == 0 {
		return nil
	}
	at := make(map[int64]int, len(list))
	ids := make([]any, len(list))
	for i, r := range list {
		at[r.ID] = i
		ids[i] = r.ID
	}
	rows, err := q.QueryContext(ctx, `SELECT run_id, server_id, server_name, environment, address, status, ok, changed,
		unreachable, failed, skipped, rescued, ignored FROM run_servers
		WHERE run_id IN (?`+strings.Repeat(", ?", len(ids)-1)+`) ORDER BY run_id, position`, ids...)
	if err != nil {
		return fmt.Errorf("read runs' servers: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			runID  int64
			res    Result
			status sql.NullString
		)
		c := &res.Counts
		if err := rows.Scan(&runID, &res.ServerID, &res.ServerName, &res.Environment, &res.Address, &status,
			&c.OK, &c.Changed, &c.Unreachable, &c.Failed, &c.Skipped, &c.Rescued, &c.Ignored); err != nil {
			return fmt.Errorf("read runs' servers: %w", err)
		}
		r := &list[at[runID]]
		r.ServerIDs = append(r.ServerIDs, res.ServerID)
		if r.Status != StatusRunning && status.Valid {
			res.Status = status.String
			r.Results = append(r.Results, res)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read runs' servers: %w", err)
	}
	return nil
}

// Get returns one run with its results, or ErrNotFound.
func (s *Service) Get(ctx context.Context, id int64) (Run, error) {
	// No transaction: the store begins each with the write lock. A run
	// that ends between the two reads still reads whole, because its
	// results are only shown once its status has ended, and end writes
	// both in one transaction.
	r, err := scanRun(s.db.QueryRowContext(ctx, `SELECT `+runColumns+` FROM runs WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Run{}, ErrNotFound
	}
	if err != nil {
		return Run{}, fmt.Errorf("get run %d: %w", id, err)
	}
	list := []Run{r}
	if err := addServers(ctx, s.db, list); err != nil {
		return Run{}, fmt.Errorf("get run %d: %w", id, err)
	}
	return list[0], nil
}

// List returns the runs f picks, newest first.
func (s *Service) List(ctx context.Context, f Filter) ([]Run, error) {
	limit := f.Limit
	if limit == 0 {
		limit = DefaultListLimit
	}
	if limit < 1 || limit > MaxListLimit {
		return nil, fmt.Errorf("list runs: limit %d is outside 1 to %d", limit, MaxListLimit)
	}
	var (
		where []string
		args  []any
	)
	if f.ProjectID != 0 {
		where, args = append(where, "project_id = ?"), append(args, f.ProjectID)
	}
	if f.RepositoryID != 0 {
		where, args = append(where, "repository_id = ?"), append(args, f.RepositoryID)
	}
	if f.ServerID != 0 {
		where = append(where, "id IN (SELECT run_id FROM run_servers WHERE server_id = ?)")
		args = append(args, f.ServerID)
	}
	if f.Status != "" {
		where, args = append(where, "status = ?"), append(args, f.Status)
	}
	if f.StartedByUserID != 0 {
		where, args = append(where, "started_by_user_id = ?"), append(args, f.StartedByUserID)
	}
	if f.TaskID != 0 {
		where, args = append(where, "task_id = ?"), append(args, f.TaskID)
	}
	if !f.Since.IsZero() {
		where = append(where, "started_at >= ?")
		args = append(args, f.Since.UTC().Truncate(time.Second).Format(time.RFC3339))
	}
	query := `SELECT ` + runColumns + ` FROM runs`
	if len(where) > 0 {
		query += ` WHERE ` + strings.Join(where, " AND ")
	}
	// Ids only grow, so the newest run has the highest id, even when two
	// started in the same second.
	query += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list runs: %w", err)
	}
	list := []Run{}
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			rows.Close()
			return nil, fmt.Errorf("list runs: %w", err)
		}
		list = append(list, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list runs: %w", err)
	}
	if err := addServers(ctx, s.db, list); err != nil {
		return nil, fmt.Errorf("list runs: %w", err)
	}
	return list, nil
}
