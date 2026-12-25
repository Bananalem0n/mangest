package access

import (
	"context"
	"testing"

	"mangest/internal/store"
)

func TestMayRunTaskProtectedScoping(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	db := st.DB()
	svc := New(db, Config{})

	const ts = "2026-12-10T00:00:00Z"
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	// Create repository 1 and two tasks:
	// - task 10: run_access = 'groups' (handed only to group 2 'junior-ops' with may_run_protected = 0)
	// - task 11: run_access = 'groups' (handed to group 3 'prod-diag' with may_run_protected = 1)
	// - task 12: run_access = 'operators'
	exec(`INSERT INTO repositories (id, project_id, name, url, branch, commit_hash, synced_at, created_by, created_at)
		VALUES (1, 1, 'ops', '/tmp/ops', 'main', 'abc', ?, 1, ?)`, ts, ts)
	exec(`INSERT INTO tasks (id, project_id, repository_id, playbook, slug, name, run_access, created_by, created_at, updated_by, updated_at)
		VALUES
		(10, 1, 1, 'playbooks/restart.yml', 'restart', 'Restart', 'groups', 1, ?, 1, ?),
		(11, 1, 1, 'playbooks/diag.yml', 'diag', 'Diagnostics', 'groups', 1, ?, 1, ?),
		(12, 1, 1, 'playbooks/deploy.yml', 'deploy', 'Deploy', 'operators', 1, ?, 1, ?)`,
		ts, ts, ts, ts, ts, ts)

	// Users:
	// - user 2 (Sari): viewer in group 1 (general-viewers, may_run_protected=1) AND group 2 (junior-ops, may_run_protected=0)
	// - user 3 (Tono): direct operator with may_run_protected=0, ALSO member of viewer group 3 (prod-diag, may_run_protected=1)
	exec(`INSERT INTO users (id, email, display_name, created_at) VALUES
		(2, 'sari@example.test', 'Sari', ?),
		(3, 'tono@example.test', 'Tono', ?)`, ts, ts)
	exec(`INSERT INTO user_groups (id, slug, name, created_by, created_at) VALUES
		(1, 'general-viewers', 'General viewers', 1, ?),
		(2, 'junior-ops', 'Junior ops', 1, ?),
		(3, 'prod-diag', 'Prod diagnostics', 1, ?)`, ts, ts, ts)
	exec(`INSERT INTO user_group_members (group_id, user_id, added_by, added_at) VALUES
		(1, 2, 1, ?),
		(2, 2, 1, ?),
		(3, 3, 1, ?)`, ts, ts, ts)
	exec(`INSERT INTO project_groups (project_id, group_id, role, may_run_protected, added_by, added_at) VALUES
		(1, 1, 'viewer', 1, 1, ?),
		(1, 2, 'viewer', 0, 1, ?),
		(1, 3, 'viewer', 1, 1, ?)`, ts, ts, ts)
	exec(`INSERT INTO project_members (project_id, user_id, role, may_run_protected, added_by, added_at) VALUES
		(1, 3, 'operator', 0, 1, ?)`, ts)
	exec(`INSERT INTO task_groups (project_id, task_id, group_id, added_by, added_at) VALUES
		(1, 10, 2, 1, ?),
		(1, 11, 3, 1, ?)`, ts, ts)

	sari, err := svc.Person(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	sariRole, err := svc.Role(ctx, sari, 1)
	if err != nil || sariRole != Viewer {
		t.Fatalf("Sari role = %v, %v; want Viewer", sariRole, err)
	}

	// Sari may run task 10 (via group 2), MUST NOT run task 10 on protected envs
	// even though group 1 (which does NOT grant task 10) has may_run_protected = 1.
	if may, err := svc.MayRunTask(ctx, sari, sariRole, 1, 10); err != nil || !may {
		t.Fatalf("Sari MayRunTask(10) = %v, %v; want true", may, err)
	}
	if mayProt, err := svc.MayRunTaskProtected(ctx, sari, sariRole, 1, 10); err != nil || mayProt {
		t.Fatalf("Sari MayRunTaskProtected(10) = %v, %v; want false (group 2 has may_run_protected=0)", mayProt, err)
	}

	tono, err := svc.Person(ctx, 3)
	if err != nil {
		t.Fatal(err)
	}
	tonoRole, err := svc.Role(ctx, tono, 1)
	if err != nil || tonoRole != Operator {
		t.Fatalf("Tono role = %v, %v; want Operator", tonoRole, err)
	}

	// Tono is an operator with may_run_protected=0, so operator task 12 is blocked on protected envs.
	if mayProt, err := svc.MayRunTaskProtected(ctx, tono, tonoRole, 1, 12); err != nil || mayProt {
		t.Fatalf("Tono MayRunTaskProtected(12) = %v, %v; want false", mayProt, err)
	}
	// Task 11 was specifically handed to group 3 (may_run_protected=1), so Tono MAY run task 11 on protected envs!
	if may, err := svc.MayRunTask(ctx, tono, tonoRole, 1, 11); err != nil || !may {
		t.Fatalf("Tono MayRunTask(11) = %v, %v; want true", may, err)
	}
	if mayProt, err := svc.MayRunTaskProtected(ctx, tono, tonoRole, 1, 11); err != nil || !mayProt {
		t.Fatalf("Tono MayRunTaskProtected(11) = %v, %v; want true", mayProt, err)
	}

	// Owner always passes.
	owner, err := svc.Person(ctx, store.AdminUserID)
	if err != nil {
		t.Fatal(err)
	}
	if mayProt, err := svc.MayRunTaskProtected(ctx, owner, Admin, 1, 10); err != nil || !mayProt {
		t.Fatalf("Owner MayRunTaskProtected(10) = %v, %v; want true", mayProt, err)
	}
}
