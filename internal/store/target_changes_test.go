package store

import (
	"context"
	"testing"
)

// docs/api-execution.md, 23: migration 0036 fills
// target_changes from the trail, only with changes that retarget a
// schedule, and gives every request its mark: the last change strictly
// before its decision, or its making. A change in the same second as the
// decision counts as after it, so its changer stays left out.
func TestTargetChangesUpgrade(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := open(ctx, dir, migrationsUpTo(t, 35, nil))
	if err != nil {
		t.Fatal(err)
	}
	const trail = `
UPDATE run_approvals SET decided_at = '2026-12-01T12:00:00Z', decided_by = 1, decider_name = 'admin' WHERE id = 1;
INSERT INTO audit_events (id, at, project_id, actor_user_id, actor_name, action, subject_type, subject_id, subject_name, changes_json) VALUES
	(101, '2026-12-01T10:00:00Z', 1, 2, 'Ana', 'server.updated', 'server', 1, 'prod-1', '{"address":["a","b"]}'),
	(102, '2026-12-01T12:00:00Z', 1, 2, 'Ana', 'server.updated', 'server', 1, 'prod-1', '{"groups":[[],["web"]]}'),
	(103, '2026-12-01T13:00:00Z', 1, NULL, 'mangest', 'server.updated', 'server', 1, 'prod-1', '{"groups":[["web"],[]]}'),
	(104, '2026-12-01T13:00:00Z', 1, 2, 'Ana', 'credential.updated', 'credential', 9, 'token', '{"name":["a","b"]}'),
	(105, '2026-12-01T13:00:00Z', 1, 2, 'Ana', 'credential.updated', 'credential', 9, 'token', '{"rotated":[false,true]}'),
	(106, '2026-12-01T13:00:00Z', 1, 2, 'Ana', 'server.host_key_changed', 'server', 1, 'prod-1', '{}'),
	(107, '2026-12-01T13:00:00Z', 1, 2, 'Ana', 'server.host_key_trusted', 'server', 1, 'prod-1', '{}'),
	(108, '2026-12-01T13:00:00Z', 1, 2, 'Ana', 'inventory_source.updated', 'inventory_source', 4, 'inv.ini', '{"ssh_user":["a","b"]}'),
	(109, '2026-12-01T13:00:00Z', 1, 2, 'Ana', 'environment.updated', 'environment', 2, 'Production', '{}'),
	(110, '2026-12-01T13:00:00Z', NULL, 2, 'Ana', 'server.updated', 'server', 1, 'prod-1', '{}');
`
	if _, err := s.DB().ExecContext(ctx, legacyFixture+trail); err != nil {
		s.Close()
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s, err = Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	db := s.DB()
	if got := ids(t, db, `SELECT audit_event_id FROM target_changes ORDER BY id`); len(got) != 6 ||
		got[0] != 101 || got[1] != 102 || got[2] != 103 || got[3] != 105 || got[4] != 107 || got[5] != 108 {
		t.Errorf("target changes from the trail = %v, want 101 102 103 105 107 108", got)
	}
	var who, via string
	if err := db.QueryRow(`SELECT COALESCE(changed_by, 0) || ' ' || changed_by_name, via FROM target_changes WHERE audit_event_id = 103`).
		Scan(&who, &via); err != nil {
		t.Fatal(err)
	}
	if who != "0 mangest" || via != "mangest" {
		t.Errorf("mangest's own change = %q via %q, want no person", who, via)
	}
	mark := func(id int64) int64 {
		t.Helper()
		var m int64
		if err := db.QueryRow(`SELECT COALESCE((SELECT tc.audit_event_id FROM target_changes tc WHERE tc.id = a.target_change_mark), -1)
			FROM run_approvals a WHERE a.id = ?`, id).Scan(&m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	// Request 1 was approved at 12:00: its mark is the 10:00 change, so the
	// 12:00 one stays in the window. Request 2 was made at 00:00: before
	// any change.
	if got := mark(1); got != 101 {
		t.Errorf("approved request's mark is the change of event %d, want 101", got)
	}
	if got := mark(2); got != -1 {
		t.Errorf("pending request's mark is the change of event %d, want none (0)", got)
	}
	if n := countRows(t, s, `SELECT count(*) FROM run_approvals WHERE target_change_mark IS NULL`); n != 0 {
		t.Errorf("%d requests with no mark after the upgrade", n)
	}
	// A change mangest wrote for nobody may not name a person.
	if _, err := db.Exec(`INSERT INTO target_changes (project_id, at, changed_by, changed_by_name, via, action, subject_type, subject_id)
		VALUES (1, '2026-12-02T00:00:00Z', NULL, 'mangest', 'person', 'server.updated', 'server', 1)`); err == nil {
		t.Errorf("a person's change with no person was accepted")
	}
	if _, err := db.Exec(`INSERT INTO target_changes (project_id, at, changed_by, changed_by_name, via, action, subject_type, subject_id)
		VALUES (1, '2026-12-02T00:00:00Z', 2, 'Ana', 'person', 'task.updated', 'task', 1)`); err == nil {
		t.Errorf("a task change was accepted as a target change")
	}
}
