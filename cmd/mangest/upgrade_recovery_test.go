package main

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"mangest/internal/store"
)

// recoveryFixture is the smallest database at migration 31 that the upgrade
// changes both ways: a guarded schedule with a pending request (held, its
// request cancelled), a run approved but never started (cancelled), and
// rows the upgrade must leave alone: a schedule on the unguarded default
// environment and a rejected run request. Columns follow legacyFixture in
// internal/store/impact_test.go.
const recoveryFixture = `
INSERT INTO users (id, email, display_name, created_at) VALUES (2, 'ana@example.test', 'Ana', '2026-12-01T00:00:00Z');
INSERT INTO environments (id, project_id, name, protected, require_approval) VALUES (2, 1, 'Production', 1, 1);
INSERT INTO repositories (id, project_id, name, url, branch, commit_hash, synced_at, created_at, created_by)
	VALUES (1, 1, 'pack', '/nowhere/pack', 'main', 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z', 1);
INSERT INTO servers (id, project_id, environment_id, name, connection, created_at, test_json) VALUES (1, 1, 2, 'prod-1', 'local', '2026-12-01T00:00:00Z', '{}');
INSERT INTO servers (id, project_id, environment_id, name, connection, created_at, test_json) VALUES (2, 1, 1, 'lab-1', 'local', '2026-12-01T00:00:00Z', '{}');
INSERT INTO tasks (id, project_id, repository_id, playbook, slug, name, created_at, updated_at)
	VALUES (1, 1, 1, 'playbooks/a.yml', 'a', 'Task A', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z');
INSERT INTO task_schedules (id, project_id, task_id, name, cron_expr, server_ids_json, enabled, next_run_at, created_at, updated_at) VALUES
	(1, 1, 1, 'Guarded', '@daily', '[1]', 1, '2026-12-18T00:00:00Z', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z'),
	(2, 1, 1, 'Lab', '@daily', '[2]', 1, '2026-12-18T00:00:00Z', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z');
INSERT INTO run_approvals (id, project_id, task_id, kind, task_version, schedule_id, server_ids_json, status, requested_by, requester_name, run_id, created_at, expires_at) VALUES
	(1, 1, 1, 'schedule', 1, 1, '[1]', 'pending', 2, 'Ana', NULL, '2026-12-01T00:00:00Z', '2026-12-02T00:00:00Z'),
	(2, 1, 1, 'run', 1, NULL, '[1]', 'approved', 2, 'Ana', NULL, '2026-12-01T00:00:00Z', '2026-12-02T00:00:00Z'),
	(3, 1, 1, 'run', 1, NULL, '[1]', 'rejected', 2, 'Ana', NULL, '2026-12-01T00:00:00Z', '2026-12-02T00:00:00Z');
UPDATE task_schedules SET approval_id = 1 WHERE id = 1;
`

// preBoundDatabase makes dir's database at migration 31 the way store.open
// would, from the shipped migration files: store's migrationsUpTo is
// visible to its own tests only.
func preBoundDatabase(t *testing.T, dir string) {
	t.Helper()
	ctx := context.Background()
	files, err := filepath.Glob(filepath.Join("..", "..", "internal", "store", "migrations", "*.sql"))
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(files) // zero-padded numbers: name order is number order
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	abs, err := filepath.Abs(filepath.Join(dir, store.FileName))
	if err != nil {
		t.Fatal(err)
	}
	q := url.Values{}
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "journal_mode(WAL)")
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: filepath.ToSlash(abs), RawQuery: q.Encode()}).String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	if _, err := db.ExecContext(ctx, `CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	applied := 0
	for _, f := range files {
		name := filepath.Base(f)
		num, _, _ := strings.Cut(name, "_")
		v, err := strconv.Atoi(num)
		if err != nil {
			t.Fatalf("migration %s: %v", name, err)
		}
		if v > 31 {
			continue
		}
		body, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, string(body)); err != nil {
			tx.Rollback()
			t.Fatalf("migration %s: %v", name, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)`,
			v, name, time.Now().UTC().Format(time.RFC3339)); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		applied++
	}
	if applied != 31 {
		t.Fatalf("applied %d migrations, want 1 to 31", applied)
	}
	if _, err := db.ExecContext(ctx, recoveryFixture); err != nil {
		t.Fatal(err)
	}
}

// upgradedRows is what migration 0032 did to the restored database: each
// held schedule and cancelled request with its identity, in the words of
// store.Impact, so the two compare line for line.
func upgradedRows(t *testing.T, db *sql.DB) []string {
	t.Helper()
	var out []string
	add := func(query string, scan func(*sql.Rows) (string, error)) {
		rows, err := db.Query(query)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			s, err := scan(rows)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	// A held schedule's launch is off: no next start, held for review.
	add(`SELECT ts.project_id, ts.id, ts.name, t.name, ts.enabled FROM task_schedules ts
		JOIN tasks t ON t.project_id = ts.project_id AND t.id = ts.task_id
		WHERE ts.legacy_hold = 1 ORDER BY ts.project_id, ts.id`, func(r *sql.Rows) (string, error) {
		var pid, id int64
		var name, task string
		var enabled bool
		err := r.Scan(&pid, &id, &name, &task, &enabled)
		return fmt.Sprintf("project %d hold %d %q %q enabled=%v", pid, id, name, task, enabled), err
	})
	add(`SELECT ra.project_id, ra.id, ra.kind, t.name, COALESCE(ra.schedule_id, 0) FROM run_approvals ra
		JOIN tasks t ON t.project_id = ra.project_id AND t.id = ra.task_id
		WHERE ra.legacy_cancel = 1 ORDER BY ra.project_id, ra.id`, func(r *sql.Rows) (string, error) {
		var pid, id, sched int64
		var kind, task string
		err := r.Scan(&pid, &id, &kind, &task, &sched)
		return fmt.Sprintf("project %d cancel %d %s %q schedule=%d", pid, id, kind, task, sched), err
	})
	return out
}

func predictedRows(im store.Impact) []string {
	var out []string
	for _, p := range im.Projects {
		for _, s := range p.Schedules {
			out = append(out, fmt.Sprintf("project %d hold %d %q %q enabled=%v", p.ID, s.ID, s.Name, s.Task, s.Enabled))
		}
	}
	for _, p := range im.Projects {
		for _, r := range p.Requests {
			out = append(out, fmt.Sprintf("project %d cancel %d %s %q schedule=%d", p.ID, r.ID, r.Kind, r.Task, r.ScheduleID))
		}
	}
	return out
}

// RC-03: the recovery path before the bound-approval upgrade. A pre-0032
// database is backed up, its upgrade previewed without a byte changed, and
// the backup restored into a new folder, where the restore's own open runs
// migration 0032. What the preview predicted is exactly what the restored
// database holds and cancels, foreign keys are whole, a second open
// changes nothing, and the original is still at migration 31.
func TestUpgradeRecoveryRoundTrip(t *testing.T) {
	ctx := context.Background()
	data := filepath.Join(t.TempDir(), "data")
	preBoundDatabase(t, data)

	want := store.Impact{Version: 31, Projects: []store.ProjectImpact{{
		ID: 1, Name: "Default project",
		Schedules: []store.HeldSchedule{{ID: 1, Name: "Guarded", Task: "Task A", Enabled: true, Approval: "pending"}},
		Requests: []store.CancelledRequest{{ID: 1, Kind: "schedule", Task: "Task A", Status: "pending", ScheduleID: 1},
			{ID: 2, Kind: "run", Task: "Task A", Status: "approved"}},
	}}}
	predicted, err := store.UpgradeImpact(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(predicted, want) {
		t.Fatalf("impact = %+v, want %+v", predicted, want)
	}

	var stdout, stderr bytes.Buffer
	backupFile := filepath.Join(t.TempDir(), "b.tar")
	if code := run(ctx, []string{"backup", "--data", data, "--out", backupFile}, &stdout, &stderr, noListen(t)); code != 0 {
		t.Fatalf("backup exit %d: %s", code, stderr.String())
	}

	before, err := os.ReadFile(filepath.Join(data, store.FileName))
	if err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	if code := run(ctx, []string{"upgrade-impact", "--data", data}, &stdout, &stderr, noListen(t)); code != 0 {
		t.Fatalf("upgrade-impact exit %d: %s", code, stderr.String())
	}
	for _, line := range []string{
		`schedule 1 "Guarded" of task "Task A" (on, approval pending)`,
		`request 1 for schedule 1 of task "Task A" (pending)`,
		`request 2 for a run of task "Task A" (approved, never started)`,
	} {
		if !strings.Contains(stdout.String(), line) {
			t.Errorf("upgrade-impact lacks %q:\n%s", line, stdout.String())
		}
	}
	if after, err := os.ReadFile(filepath.Join(data, store.FileName)); err != nil || !bytes.Equal(before, after) {
		t.Errorf("upgrade-impact changed the database (read error %v)", err)
	}

	restored := filepath.Join(t.TempDir(), "restored")
	if code := run(ctx, []string{"restore", backupFile, "--data", restored}, &stdout, &stderr, noListen(t)); code != 0 {
		t.Fatalf("restore exit %d: %s", code, stderr.String())
	}

	st, err := store.Open(ctx, restored)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Applied()) != 0 {
		t.Errorf("first open after restore applied %v, want the restore to have upgraded it", st.Applied())
	}
	db := st.DB()
	got := upgradedRows(t, db)
	if wantRows := predictedRows(predicted); !slices.Equal(got, wantRows) {
		t.Errorf("restored database:\n%s\nthe preview predicted:\n%s", strings.Join(got, "\n"), strings.Join(wantRows, "\n"))
	}
	var held, cancelled, untouched int
	if err := db.QueryRow(`SELECT count(*) FROM task_schedules WHERE legacy_hold = 1 AND (hold_reason <> 'legacy_approval' OR next_run_at IS NOT NULL)`).Scan(&held); err != nil || held != 0 {
		t.Errorf("held schedules that can still launch: %d, %v", held, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM run_approvals WHERE legacy_cancel = 1 AND status <> 'cancelled'`).Scan(&cancelled); err != nil || cancelled != 0 {
		t.Errorf("legacy-cancelled requests not cancelled: %d, %v", cancelled, err)
	}
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM task_schedules WHERE id = 2 AND hold_reason = '' AND next_run_at IS NOT NULL)
		+ (SELECT count(*) FROM run_approvals WHERE id = 3 AND status = 'rejected' AND legacy_cancel = 0)
		+ (SELECT count(*) FROM task_schedules WHERE id = 1 AND approval_id = 1)`).Scan(&untouched); err != nil || untouched != 3 {
		t.Errorf("unguarded schedule, rejected request and schedule link kept: %d of 3, %v", untouched, err)
	}
	rows, err := db.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	if rows.Next() {
		t.Errorf("foreign_key_check reports a broken reference in the restored database")
	}
	rows.Close()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st2, err := store.Open(ctx, restored)
	if err != nil {
		t.Fatal(err)
	}
	if len(st2.Applied()) != 0 {
		t.Errorf("second open applied %v, want nothing", st2.Applied())
	}
	if again := upgradedRows(t, st2.DB()); !slices.Equal(again, got) {
		t.Errorf("second open changed the rows:\n%s\nwas:\n%s", strings.Join(again, "\n"), strings.Join(got, "\n"))
	}
	if err := st2.Close(); err != nil {
		t.Fatal(err)
	}

	// The original folder was only read: it is still at migration 31 and
	// the preview still reads the same.
	if still, err := store.UpgradeImpact(ctx, data); err != nil || !reflect.DeepEqual(still, predicted) {
		t.Errorf("original after backup and restore: %+v, %v, want still %+v", still, err, predicted)
	}
}
