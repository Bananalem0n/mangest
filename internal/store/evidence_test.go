package store

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestControlEvidenceMigrationMatchesSchema(t *testing.T) {
	schema, err := os.ReadFile(filepath.Join("..", "..", "docs", "data-model", "data-model.sql"))
	if err != nil {
		t.Fatal(err)
	}
	sections := map[string]string{}
	starts := regexp.MustCompile(`(?m)^-{70,}\n-- (\d{4}) `).FindAllStringSubmatchIndex(string(schema), -1)
	for i, m := range starts {
		end := len(schema)
		if i+1 < len(starts) {
			end = starts[i+1][0]
		}
		sections[string(schema[m[2]:m[3]])] = strings.TrimRight(string(schema[m[0]:end]), "\n") + "\n"
	}
	name := embeddedName(t, 42)
	body, err := os.ReadFile(filepath.Join("migrations", name))
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != sections["0042"] {
		t.Errorf("%s differs from section 0042 of docs/data-model/data-model.sql", name)
	}
}

func TestControlEvidenceMigrationFreshAndFrom0041(t *testing.T) {
	ctx := context.Background()

	fresh, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("fresh Open: %v", err)
	}
	if got := queryRows(t, fresh.DB(), `PRAGMA foreign_key_check`); len(got) != 0 {
		t.Errorf("fresh foreign_key_check: %v", got)
	}
	fresh.Close()

	dir := t.TempDir()
	at41, err := open(ctx, dir, migrationsUpTo(t, 41, nil))
	if err != nil {
		t.Fatalf("open up to 0041: %v", err)
	}
	mustExec(t, at41.DB(), `INSERT INTO servers (id, project_id, environment_id, name, connection, test_json, created_at)
		VALUES (1, 1, 1, 'web-1', 'local', '{}', ?)`, sampleTime)
	at41.Close()

	s, err := Open(ctx, dir)
	if err != nil {
		t.Fatalf("upgrade from 0041: %v", err)
	}
	defer s.Close()
	if got := s.Applied(); len(got) != 1 || got[0] != 42 {
		t.Fatalf("applied %v, want [42]", got)
	}
	db := s.DB()
	if got := queryRows(t, db, `PRAGMA foreign_key_check`); len(got) != 0 {
		t.Fatalf("after 0042 foreign_key_check: %v", got)
	}

	// Seed project 1 and project 2 tasks, servers and a finished run.
	mustExec(t, db, `INSERT INTO repositories (id, project_id, name, url, branch, commit_hash, synced_at, created_by, created_at)
		VALUES (1, 1, 'ops', '/tmp/ops', 'main', 'abc', ?, 1, ?)`, sampleTime, sampleTime)
	mustExec(t, db, `INSERT INTO tasks (id, project_id, repository_id, playbook, slug, name, created_by, created_at, updated_by, updated_at)
		VALUES (10, 1, 1, 'playbooks/check.yml', 'check-ssh', 'Check SSH', 1, ?, 1, ?)`, sampleTime, sampleTime)
	mustExec(t, db, `INSERT INTO projects (id, slug, name, created_by, created_at) VALUES (2, 'other', 'Other', 1, ?)`, sampleTime)
	mustExec(t, db, `INSERT INTO environments (id, project_id, name, protected) VALUES (20, 2, 'prod', 0)`)
	mustExec(t, db, `INSERT INTO servers (id, project_id, environment_id, name, connection, test_json, created_at)
		VALUES (2, 2, 20, 'other-1', 'local', '{}', ?)`, sampleTime)
	mustExec(t, db, `INSERT INTO repositories (id, project_id, name, url, branch, commit_hash, synced_at, created_by, created_at)
		VALUES (2, 2, 'other-ops', '/tmp/other', 'main', 'def', ?, 1, ?)`, sampleTime, sampleTime)
	mustExec(t, db, `INSERT INTO tasks (id, project_id, repository_id, playbook, slug, name, created_by, created_at, updated_by, updated_at)
		VALUES (20, 2, 2, 'playbooks/check.yml', 'other-check', 'Other check', 1, ?, 1, ?)`, sampleTime, sampleTime)
	mustExec(t, db, `INSERT INTO runs (id, project_id, repository_id, task_id, task_version, playbook, arguments_json, dry_run,
		tags_json, skip_tags_json, timeout_seconds, status, reason, message, notes_json, commit_hash,
		used_last_commit, ansible_version, started_by, started_at, finished_at)
		VALUES (100, 1, 1, 10, 1, 'playbooks/check.yml', '{}', 0, '[]', '[]', 600, 'succeeded', NULL, 'ok', '[]',
		'abc', 0, '2.21', 'admin', ?, ?)`, sampleTime, sampleTime)

	const insertReport = `INSERT INTO evidence_reports (project_id, run_id, task_id, task_version, commit_hash, server_id,
		server_name, dry_run, observed_at, status, reason, size_bytes) VALUES (?, 100, ?, 1, 'abc', ?, 'web-1', 0, ?, ?, ?, ?)`

	reportCases := []struct {
		name string
		args []any
		want string
	}{
		{"task of another project", []any{1, 20, 1, sampleTime, "accepted", "", 128}, "FOREIGN KEY constraint failed"},
		{"status outside list", []any{1, 10, 1, sampleTime, "passed", "", 128}, "CHECK constraint failed"},
		{"reason outside list", []any{1, 10, 1, sampleTime, "rejected", "unknown_reason", 128}, "CHECK constraint failed"},
		{"rejected without reason", []any{1, 10, 1, sampleTime, "rejected", "", 128}, "CHECK constraint failed"},
		{"accepted with reason", []any{1, 10, 1, sampleTime, "accepted", "too_large", 128}, "CHECK constraint failed"},
		{"missing with reason", []any{1, 10, 1, sampleTime, "missing", "not_a_file", 0}, "CHECK constraint failed"},
		{"size_bytes 8388609 refused", []any{1, 10, 1, sampleTime, "accepted", "", 8388609}, "CHECK constraint failed"},
		{"size_bytes 8388608 allowed", []any{1, 10, 1, sampleTime, "accepted", "", 8388608}, "allowed"},
	}
	for _, tc := range reportCases {
		if got := refusal(t, db, insertReport, tc.args...); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}

	var reportID int64
	if err := db.QueryRow(`SELECT id FROM evidence_reports WHERE run_id = 100`).Scan(&reportID); err != nil {
		t.Fatalf("query inserted report: %v", err)
	}
	if got := refusal(t, db, insertReport, 1, 10, 1, sampleTime, "accepted", "", 128); got != "UNIQUE constraint failed" {
		t.Errorf("duplicate (run_id, server_id) report: got %q, want UNIQUE constraint failed", got)
	}

	const insertObs = `INSERT INTO control_observations (report_id, control_id, outcome, observed, expected) VALUES (?, 'ssh-root', ?, 'no', 'no')`
	if got := refusal(t, db, insertObs, reportID, "compliant"); got != "CHECK constraint failed" {
		t.Errorf("outcome outside list: got %q, want CHECK constraint failed", got)
	}
	if got := refusal(t, db, insertObs, reportID, "met"); got != "allowed" {
		t.Errorf("valid observation: got %q, want allowed", got)
	}

	const insertExc = `INSERT INTO control_exceptions (project_id, task_id, control_id, server_id, reason, owner_user_id,
		expires_at, created_by, created_at) VALUES (?, ?, 'ssh-root', ?, 'needed temporarily', 1, '2026-12-31T00:00:00Z', 1, ?)`
	if got := refusal(t, db, insertExc, 1, 10, 2, sampleTime); got != "FOREIGN KEY constraint failed" {
		t.Errorf("cross-project server exception: got %q, want FOREIGN KEY constraint failed", got)
	}
	if got := refusal(t, db, insertExc, 1, 20, 1, sampleTime); got != "FOREIGN KEY constraint failed" {
		t.Errorf("cross-project task exception: got %q, want FOREIGN KEY constraint failed", got)
	}
	if got := refusal(t, db, insertExc, 1, 10, 1, sampleTime); got != "allowed" {
		t.Errorf("real server exception: got %q, want allowed", got)
	}
	if got := refusal(t, db, insertExc, 1, 10, 1, sampleTime); got != "UNIQUE constraint failed" {
		t.Errorf("second unrevoked exception: got %q, want UNIQUE constraint failed", got)
	}
	mustExec(t, db, `UPDATE control_exceptions SET revoked_by = 1, revoked_at = '2026-12-08T00:00:00Z' WHERE task_id = 10 AND control_id = 'ssh-root' AND server_id = 1`)
	if got := refusal(t, db, insertExc, 1, 10, 1, sampleTime); got != "allowed" {
		t.Errorf("replacement after revoke: got %q, want allowed", got)
	}

	const insertRef = `INSERT INTO control_references (project_id, task_id, control_id, source, edition, profile, reference,
		status, review_note, reviewed_by, reviewed_at) VALUES (?, ?, 'ssh-root', 'CIS Debian 12', 'v1.1.0', 'Level 1 - Server', '5.1.20', ?, ?, ?, ?)`
	refCases := []struct {
		name string
		args []any
		want string
	}{
		{"cross-project task reference", []any{1, 20, "unverified", "", nil, nil}, "FOREIGN KEY constraint failed"},
		{"reviewed without reviewer", []any{1, 10, "reviewed", "checked", nil, sampleTime}, "CHECK constraint failed"},
		{"reviewed without time", []any{1, 10, "reviewed", "checked", 1, nil}, "CHECK constraint failed"},
		{"reviewed without note", []any{1, 10, "reviewed", "", 1, sampleTime}, "CHECK constraint failed"},
		{"unverified with review fields", []any{1, 10, "unverified", "checked", 1, sampleTime}, "CHECK constraint failed"},
		{"reviewed with reviewer, time and note", []any{1, 10, "reviewed", "checked benchmark section 5.1.20", 1, sampleTime}, "allowed"},
	}
	for _, tc := range refCases {
		if got := refusal(t, db, insertRef, tc.args...); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}

	// Deleting the run cascades to its reports and their observations.
	mustExec(t, db, `DELETE FROM runs WHERE id = 100`)
	if rows := queryRows(t, db, `SELECT id FROM evidence_reports WHERE run_id = 100`); len(rows) != 0 {
		t.Errorf("reports left after run deletion: %v", rows)
	}
	if rows := queryRows(t, db, `SELECT control_id FROM control_observations WHERE report_id = ?`, reportID); len(rows) != 0 {
		t.Errorf("observations left after run deletion: %v", rows)
	}

	// Deleting the server cascades to its exceptions; tasks are archived rather
	// than deleted, so deleting a task with references is refused by its FK.
	mustExec(t, db, `DELETE FROM servers WHERE id = 1`)
	if rows := queryRows(t, db, `SELECT id FROM control_exceptions WHERE server_id = 1`); len(rows) != 0 {
		t.Errorf("exceptions left after server deletion: %v", rows)
	}
	if got := refusal(t, db, `DELETE FROM tasks WHERE id = 10`); got != "FOREIGN KEY constraint failed" {
		t.Errorf("deleting task with references: got %q, want FOREIGN KEY constraint failed", got)
	}
}
