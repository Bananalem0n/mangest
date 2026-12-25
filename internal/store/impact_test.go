package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// legacyFixture is a database at migration 31 (the last before bound
// execution) with, in two projects: a guarded and an unguarded
// environment; schedules that are approved, pending, rejected, never asked
// (all guarded) and one unguarded; and requests that are pending, approved
// and never started, approved and started, and rejected.
const legacyFixture = `
INSERT INTO users (id, email, display_name, created_at) VALUES (2, 'ana@example.test', 'Ana', '2026-12-01T00:00:00Z');
INSERT INTO projects (id, slug, name, created_by, created_at) VALUES (2, 'second', 'Second project', 1, '2026-12-01T00:00:00Z');
INSERT INTO environments (id, project_id, name, protected, require_approval) VALUES (2, 1, 'Production', 1, 1);
INSERT INTO environments (id, project_id, name, protected, require_approval) VALUES (3, 2, 'Live', 1, 1);
INSERT INTO environments (id, project_id, name, protected, require_approval) VALUES (4, 1, 'Protected only', 1, 0);
INSERT INTO repositories (id, project_id, name, url, branch, commit_hash, synced_at, created_at, created_by)
	VALUES (1, 1, 'pack', '/nowhere/pack', 'main', 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z', 1);
INSERT INTO repositories (id, project_id, name, url, branch, commit_hash, synced_at, created_at, created_by)
	VALUES (2, 2, 'pack2', '/nowhere/pack2', 'main', 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z', 1);
INSERT INTO servers (id, project_id, environment_id, name, connection, created_at, test_json) VALUES (1, 1, 2, 'prod-1', 'local', '2026-12-01T00:00:00Z', '{}');
INSERT INTO servers (id, project_id, environment_id, name, connection, created_at, test_json) VALUES (2, 1, 1, 'lab-1', 'local', '2026-12-01T00:00:00Z', '{}');
INSERT INTO servers (id, project_id, environment_id, name, connection, created_at, test_json) VALUES (3, 2, 3, 'live-1', 'local', '2026-12-01T00:00:00Z', '{}');
INSERT INTO servers (id, project_id, environment_id, name, connection, created_at, test_json) VALUES (4, 1, 4, 'guarded-off', 'local', '2026-12-01T00:00:00Z', '{}');
INSERT INTO tasks (id, project_id, repository_id, playbook, slug, name, created_at, updated_at)
	VALUES (1, 1, 1, 'playbooks/a.yml', 'a', 'Task A', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z');
INSERT INTO tasks (id, project_id, repository_id, playbook, slug, name, created_at, updated_at)
	VALUES (2, 2, 2, 'playbooks/b.yml', 'b', 'Task B', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z');

-- Schedules: 1 approved, 2 pending, 3 rejected, 4 never asked, all on prod-1;
-- 5 on lab-1 only (untouched); 6 paused, guarded, in project 2; 7 on a
-- protected environment without require_approval (untouched); 8 mixes lab-1
-- and prod-1 (held).
INSERT INTO task_schedules (id, project_id, task_id, name, cron_expr, server_ids_json, enabled, next_run_at, created_at, updated_at) VALUES
	(1, 1, 1, 'Approved', '@daily', '[1]', 1, '2026-12-18T00:00:00Z', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z'),
	(2, 1, 1, 'Pending', '@daily', '[1]', 1, NULL, '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z'),
	(3, 1, 1, 'Rejected', '@daily', '[1]', 1, NULL, '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z'),
	(4, 1, 1, 'Never asked', '@daily', '[1]', 1, '2026-12-18T00:00:00Z', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z'),
	(5, 1, 1, 'Lab', '@daily', '[2]', 1, '2026-12-18T00:00:00Z', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z'),
	(6, 2, 2, 'Live paused', '@daily', '[3]', 0, NULL, '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z'),
	(7, 1, 1, 'Protected only', '@daily', '[4]', 1, '2026-12-18T00:00:00Z', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z'),
	(8, 1, 1, 'Mixed', '@daily', '[2, 1]', 1, '2026-12-18T00:00:00Z', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z');

-- Requests: 1 schedule approved, 2 schedule pending, 3 schedule rejected;
-- 4 run pending; 5 run approved, never started; 6 run approved and
-- started (untouched); 7 run rejected (untouched); 8 run pending in
-- project 2.
INSERT INTO runs (id, project_id, repository_id, playbook, arguments_json, dry_run, tags_json, skip_tags_json, timeout_seconds, status,
	message, notes_json, commit_hash, used_last_commit, ansible_version, started_by, started_at)
	VALUES (1, 1, 1, 'playbooks/a.yml', '{}', 0, '[]', '[]', 60, 'succeeded', '', '[]', 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 0, '', 'Ana', '2026-12-02T00:00:00Z');
INSERT INTO run_approvals (id, project_id, task_id, kind, task_version, schedule_id, server_ids_json, status, requested_by, requester_name, run_id, created_at, expires_at) VALUES
	(1, 1, 1, 'schedule', 1, 1, '[1]', 'approved', 2, 'Ana', NULL, '2026-12-01T00:00:00Z', '2026-12-02T00:00:00Z'),
	(2, 1, 1, 'schedule', 1, 2, '[1]', 'pending', 2, 'Ana', NULL, '2026-12-01T00:00:00Z', '2026-12-02T00:00:00Z'),
	(3, 1, 1, 'schedule', 1, 3, '[1]', 'rejected', 2, 'Ana', NULL, '2026-12-01T00:00:00Z', '2026-12-02T00:00:00Z'),
	(4, 1, 1, 'run', 1, NULL, '[1]', 'pending', 2, 'Ana', NULL, '2026-12-01T00:00:00Z', '2026-12-02T00:00:00Z'),
	(5, 1, 1, 'run', 1, NULL, '[1]', 'approved', 2, 'Ana', NULL, '2026-12-01T00:00:00Z', '2026-12-02T00:00:00Z'),
	(6, 1, 1, 'run', 1, NULL, '[1]', 'approved', 2, 'Ana', 1, '2026-12-01T00:00:00Z', '2026-12-02T00:00:00Z'),
	(7, 1, 1, 'run', 1, NULL, '[1]', 'rejected', 2, 'Ana', NULL, '2026-12-01T00:00:00Z', '2026-12-02T00:00:00Z'),
	(8, 2, 2, 'run', 1, NULL, '[3]', 'pending', 2, 'Ana', NULL, '2026-12-01T00:00:00Z', '2026-12-02T00:00:00Z');
UPDATE task_schedules SET approval_id = id WHERE id IN (1, 2, 3);
`

// legacyDatabase makes dir's database at migration 31 with legacyFixture,
// closed, so its write-ahead log is folded in.
func legacyDatabase(t *testing.T, dir string) {
	t.Helper()
	ctx := context.Background()
	s, err := open(ctx, dir, migrationsUpTo(t, lastBeforeBound, nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().ExecContext(ctx, legacyFixture); err != nil {
		s.Close()
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

// folderState is the bytes of the database and of its -wal and -shm files,
// nil for a file that does not exist.
func folderState(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	for _, name := range []string{FileName, FileName + "-wal", FileName + "-shm"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if errors.Is(err, os.ErrNotExist) {
			out[name] = nil
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		out[name] = b
	}
	return out
}

func ids(t *testing.T, db *sql.DB, query string) []int64 {
	t.Helper()
	rows, err := db.Query(query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// Upgrade impact (docs/api-execution.md, 8.8): upgrade
// impact lists exactly the rows migration 0032 changes, by project, and
// leaves the database's bytes, -wal and -shm as they were. The migration
// itself, run afterwards on the same 0031 database, keeps every request and
// every schedule's link to its request.
func TestUpgradeImpactMatchesTheMigration(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	legacyDatabase(t, dir)
	before := folderState(t, dir)
	if before[FileName+"-wal"] != nil && len(before[FileName+"-wal"]) > 0 {
		t.Fatalf("the fixture left a write-ahead log with content")
	}

	got, err := UpgradeImpact(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	after := folderState(t, dir)
	for name, b := range before {
		if !bytes.Equal(b, after[name]) || (b == nil) != (after[name] == nil) {
			t.Errorf("%s changed: %d bytes before, %d after (nil before: %v, nil after: %v)", name, len(b), len(after[name]), b == nil, after[name] == nil)
		}
	}
	if got.Upgraded || got.Version != lastBeforeBound {
		t.Fatalf("impact = %+v, want a report for a database at migration %d", got, lastBeforeBound)
	}
	var heldByImpact, cancelledByImpact []int64
	var projects []int64
	for _, p := range got.Projects {
		projects = append(projects, p.ID)
		for _, s := range p.Schedules {
			heldByImpact = append(heldByImpact, s.ID)
		}
		for _, r := range p.Requests {
			cancelledByImpact = append(cancelledByImpact, r.ID)
		}
	}
	if !slices.Equal(projects, []int64{1, 2}) || got.Projects[0].Name != "Default project" || got.Projects[1].Name != "Second project" {
		t.Errorf("projects = %+v, want 1 Default project and 2 Second project", got.Projects)
	}
	slices.Sort(heldByImpact)
	slices.Sort(cancelledByImpact)
	if want := []int64{1, 2, 3, 4, 6, 8}; !slices.Equal(heldByImpact, want) {
		t.Errorf("schedules to hold = %v, want %v", heldByImpact, want)
	}
	if want := []int64{2, 4, 5, 8}; !slices.Equal(cancelledByImpact, want) {
		t.Errorf("requests to cancel = %v, want %v", cancelledByImpact, want)
	}
	for _, s := range got.Projects[0].Schedules {
		if s.ID == 1 && (s.Approval != "approved" || !s.Enabled || s.Task != "Task A") {
			t.Errorf("schedule 1 = %+v, want enabled, approved, of Task A", s)
		}
		if s.ID == 4 && s.Approval != "" {
			t.Errorf("schedule 4 = %+v, want never asked", s)
		}
	}

	// The migration itself, on the same database.
	st, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	db := st.DB()
	if held := ids(t, db, `SELECT id FROM task_schedules WHERE legacy_hold = 1 AND hold_reason = 'legacy_approval' AND next_run_at IS NULL ORDER BY id`); !slices.Equal(held, heldByImpact) {
		t.Errorf("the migration held schedules %v, the report said %v", held, heldByImpact)
	}
	if cancelled := ids(t, db, `SELECT id FROM run_approvals WHERE legacy_cancel = 1 AND status = 'cancelled' ORDER BY id`); !slices.Equal(cancelled, cancelledByImpact) {
		t.Errorf("the migration cancelled requests %v, the report said %v", cancelled, cancelledByImpact)
	}
	if n := ids(t, db, `SELECT id FROM run_approvals ORDER BY id`); !slices.Equal(n, []int64{1, 2, 3, 4, 5, 6, 7, 8}) {
		t.Errorf("requests after the migration = %v, want all 8 kept", n)
	}
	if links := ids(t, db, `SELECT approval_id FROM task_schedules WHERE approval_id IS NOT NULL ORDER BY id`); !slices.Equal(links, []int64{1, 2, 3}) {
		t.Errorf("schedule links after the migration = %v, want 1, 2, 3 kept", links)
	}
	if enabled := ids(t, db, `SELECT id FROM task_schedules WHERE enabled = 1 ORDER BY id`); !slices.Equal(enabled, []int64{1, 2, 3, 4, 5, 7, 8}) {
		t.Errorf("enabled schedules after the migration = %v, want enabled untouched", enabled)
	}
	if untouched := ids(t, db, `SELECT id FROM task_schedules WHERE hold_reason = '' AND next_run_at IS NOT NULL ORDER BY id`); !slices.Equal(untouched, []int64{5, 7}) {
		t.Errorf("untouched schedules = %v, want 5 and 7", untouched)
	}
	if status := ids(t, db, `SELECT id FROM run_approvals WHERE status = 'approved' ORDER BY id`); !slices.Equal(status, []int64{1, 6}) {
		t.Errorf("approved requests after the migration = %v, want 1 and 6 (status kept; the schedule holds)", status)
	}
	st.Close()

	// After the upgrade the report says so, and still writes nothing.
	before = folderState(t, dir)
	got, err = UpgradeImpact(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Upgraded || len(got.Projects) != 0 {
		t.Errorf("impact after the upgrade = %+v, want upgraded and nothing listed", got)
	}
	after = folderState(t, dir)
	for name, b := range before {
		if !bytes.Equal(b, after[name]) || (b == nil) != (after[name] == nil) {
			t.Errorf("%s changed by the second report", name)
		}
	}
}

// 8.8: a write-ahead log with content means mangest may be running; the
// report refuses rather than miss what the log holds. No database, and a
// database between migrations 22 and 31, are refused too.
func TestUpgradeImpactRefuses(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	legacyDatabase(t, dir)
	wal := filepath.Join(dir, FileName+"-wal")
	if err := os.WriteFile(wal, []byte("not empty"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := UpgradeImpact(ctx, dir); !errors.Is(err, ErrRunning) {
		t.Errorf("with a write-ahead log: %v, want ErrRunning", err)
	}
	if b, _ := os.ReadFile(wal); string(b) != "not empty" {
		t.Errorf("the write-ahead log was changed")
	}
	if _, err := UpgradeImpact(ctx, t.TempDir()); !errors.Is(err, ErrNoDatabase) {
		t.Errorf("with no database: %v, want ErrNoDatabase", err)
	}
	older := t.TempDir()
	s, err := open(ctx, older, migrationsUpTo(t, 25, nil))
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	var too *TooOldError
	if _, err := UpgradeImpact(ctx, older); !errors.As(err, &too) || too.Version != 25 {
		t.Errorf("at migration 25: %v, want TooOldError", err)
	}
	oldest := t.TempDir()
	s, err = open(ctx, oldest, migrationsUpTo(t, 21, nil))
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if got, err := UpgradeImpact(ctx, oldest); err != nil || got.Upgraded || len(got.Projects) != 0 {
		t.Errorf("before approvals existed: %+v, %v, want nothing to change", got, err)
	}
}
