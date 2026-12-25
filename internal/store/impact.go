package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
)

// Upgrade impact (docs/api-execution.md, 8.8; owner ruling 1A, "tell
// people beforehand"): what migration 0032 will change in a database, read
// before the upgrade without changing a byte of it.

// boundExecutionVersion is migration 0032_bound_execution, the upgrade
// whose impact is reported, and lastBeforeBound the migration a database
// must be at for the report to be exact.
const (
	boundExecutionVersion = 32
	lastBeforeBound       = 31
	approvalsVersion      = 22
)

// ErrRunning: the database has a write-ahead log with content, so mangest
// is running, or stopped without closing it; a read-only look would miss
// what the log holds.
var ErrRunning = errors.New("store: the database's write-ahead log is not empty")

// ErrNoDatabase: the data folder holds no mangest database.
var ErrNoDatabase = errors.New("store: no database in the data folder")

// TooOldError: the database is between migrations 22 and 31, so the
// migrations before 0032 would run first and the report could not be exact.
type TooOldError struct{ Version int }

func (e *TooOldError) Error() string {
	return fmt.Sprintf("store: the database is at migration %d; the upgrade report needs migration %d", e.Version, lastBeforeBound)
}

// Impact is what migration 0032 will change. Upgraded is true when it is
// already applied: nothing more changes.
type Impact struct {
	Version  int
	Upgraded bool
	Projects []ProjectImpact
}

// ProjectImpact is the part of an Impact in one project.
type ProjectImpact struct {
	ID        int64
	Name      string
	Schedules []HeldSchedule
	Requests  []CancelledRequest
}

// HeldSchedule is a schedule the upgrade holds for a fresh review.
// Approval is the status of its latest request before the upgrade, or ""
// when it was never asked.
type HeldSchedule struct {
	ID       int64
	Name     string
	Task     string
	Enabled  bool
	Approval string
}

// CancelledRequest is a request the upgrade cancels: one still pending, or
// a run approved but never started.
type CancelledRequest struct {
	ID         int64
	Kind       string
	Task       string
	Status     string
	ScheduleID int64
}

// The predicates of migration 0032's two UPDATEs, word for word.
// TestUpgradeImpactMatchesTheMigration proves they pick the same rows.
const (
	impactRequestWhere  = `ra.status = 'pending' OR (ra.kind = 'run' AND ra.status = 'approved' AND ra.run_id IS NULL)`
	impactScheduleWhere = `EXISTS (
		SELECT 1 FROM json_each(ts.server_ids_json) j
		JOIN servers s ON s.project_id = ts.project_id AND s.id = j.value
		JOIN environments e ON e.project_id = s.project_id AND e.id = s.environment_id
		WHERE e.protected = 1 AND e.require_approval = 1
	)`
)

// UpgradeImpact reads the database in dataDir truly read-only
// (mode=ro&immutable=1: no lock, no -wal or -shm file made) and reports
// what migration 0032 will change. It never migrates and writes nothing.
// It refuses with ErrRunning while the write-ahead log has content.
func UpgradeImpact(ctx context.Context, dataDir string) (Impact, error) {
	abs, err := filepath.Abs(filepath.Join(dataDir, FileName))
	if err != nil {
		return Impact{}, fmt.Errorf("database path: %w", err)
	}
	if info, err := os.Stat(abs); err != nil || info.IsDir() {
		return Impact{}, ErrNoDatabase
	}
	if info, err := os.Stat(abs + "-wal"); err == nil && info.Size() > 0 {
		return Impact{}, ErrRunning
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Impact{}, fmt.Errorf("look for the write-ahead log: %w", err)
	}
	q := url.Values{}
	q.Set("mode", "ro")
	q.Set("immutable", "1")
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(abs), RawQuery: q.Encode()}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return Impact{}, fmt.Errorf("open database: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	return readImpact(ctx, db)
}

func readImpact(ctx context.Context, db *sql.DB) (Impact, error) {
	var out Impact
	var version sql.NullInt64
	if err := db.QueryRowContext(ctx, `SELECT max(version) FROM schema_migrations`).Scan(&version); err != nil {
		return Impact{}, fmt.Errorf("read the database's migrations: %w", err)
	}
	out.Version = int(version.Int64)
	var has32 int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM schema_migrations WHERE version = ?`, boundExecutionVersion).Scan(&has32); err != nil {
		return Impact{}, fmt.Errorf("read the database's migrations: %w", err)
	}
	if has32 > 0 {
		out.Upgraded = true
		return out, nil
	}
	if out.Version < approvalsVersion {
		// No approval and no require_approval yet: 0022 adds the switch off.
		return out, nil
	}
	var applied int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM schema_migrations WHERE version <= ?`, lastBeforeBound).Scan(&applied); err != nil {
		return Impact{}, fmt.Errorf("read the database's migrations: %w", err)
	}
	if applied != lastBeforeBound || out.Version != lastBeforeBound {
		return Impact{}, &TooOldError{Version: out.Version}
	}

	// Projects in id order; within one, schedules and requests by id. Every
	// changed row is listed, even one whose project or task row is gone.
	at := map[int64]int{}
	project := func(id int64) *ProjectImpact {
		i, ok := at[id]
		if !ok {
			i = len(out.Projects)
			out.Projects = append(out.Projects, ProjectImpact{ID: id})
			at[id] = i
		}
		return &out.Projects[i]
	}
	rows, err := db.QueryContext(ctx, `SELECT ids.project_id, COALESCE(p.name, '') FROM (
		SELECT ts.project_id FROM task_schedules ts WHERE `+impactScheduleWhere+`
		UNION SELECT ra.project_id FROM run_approvals ra WHERE `+impactRequestWhere+`) ids
		LEFT JOIN projects p ON p.id = ids.project_id ORDER BY ids.project_id`)
	if err != nil {
		return Impact{}, fmt.Errorf("list the projects the upgrade changes: %w", err)
	}
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			rows.Close()
			return Impact{}, err
		}
		project(id).Name = name
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Impact{}, err
	}

	rows, err = db.QueryContext(ctx, `SELECT ts.project_id, ts.id, ts.name, COALESCE(t.name, ''), ts.enabled, COALESCE(ra.status, '')
		FROM task_schedules ts LEFT JOIN tasks t ON t.project_id = ts.project_id AND t.id = ts.task_id
		LEFT JOIN run_approvals ra ON ra.id = ts.approval_id
		WHERE `+impactScheduleWhere+` ORDER BY ts.project_id, ts.id`)
	if err != nil {
		return Impact{}, fmt.Errorf("list the schedules the upgrade holds: %w", err)
	}
	for rows.Next() {
		var pid int64
		var h HeldSchedule
		if err := rows.Scan(&pid, &h.ID, &h.Name, &h.Task, &h.Enabled, &h.Approval); err != nil {
			rows.Close()
			return Impact{}, err
		}
		p := project(pid)
		p.Schedules = append(p.Schedules, h)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Impact{}, err
	}

	rows, err = db.QueryContext(ctx, `SELECT ra.project_id, ra.id, ra.kind, COALESCE(t.name, ''), ra.status, COALESCE(ra.schedule_id, 0)
		FROM run_approvals ra LEFT JOIN tasks t ON t.project_id = ra.project_id AND t.id = ra.task_id
		WHERE `+impactRequestWhere+` ORDER BY ra.project_id, ra.id`)
	if err != nil {
		return Impact{}, fmt.Errorf("list the requests the upgrade cancels: %w", err)
	}
	for rows.Next() {
		var pid int64
		var c CancelledRequest
		if err := rows.Scan(&pid, &c.ID, &c.Kind, &c.Task, &c.Status, &c.ScheduleID); err != nil {
			rows.Close()
			return Impact{}, err
		}
		p := project(pid)
		p.Requests = append(p.Requests, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Impact{}, err
	}
	return out, nil
}
