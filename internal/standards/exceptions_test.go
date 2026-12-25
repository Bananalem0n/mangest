package standards

import (
	"context"
	"errors"
	"testing"
	"time"

	"mangest/internal/audit"
	"mangest/internal/tasks"
)

type fakeMembers struct {
	byProject map[int64][]Member
}

func (m fakeMembers) Members(_ context.Context, project int64) ([]Member, error) {
	return m.byProject[project], nil
}

func TestCreateExceptionOrderAndEdges(t *testing.T) {
	f := newFixture(t)
	f.svc = New(f.db, Config{
		Now:     func() time.Time { return now },
		Members: fakeMembers{byProject: map[int64][]Member{1: {{ID: 1, Name: "Admin"}}}},
	})
	ctx := audit.WithActor(context.Background(), audit.Actor{UserID: 1, Name: "Admin"})

	srvWeb := f.server("web-1", 1, "web")
	srvDB := f.server("db-1", 1, "db")
	noCatTask := f.standard("No catalog", 1, 1, "web")
	std := f.standard("Sign-in", 1, 1, "web")
	f.setCatalog(std, 1, "cis-sign-in", 1, []tasks.CatalogControl{{ID: "c1", Title: "C1"}})

	// 1. task_has_no_catalog beats everything else (even bad control, unselected server, bad reason, non-member, bad expiry).
	_, err := f.svc.CreateException(ctx, 1, noCatTask, NewException{
		ControlID: "missing", ServerID: srvDB, Reason: "", OwnerUserID: 999, ExpiresAt: "bad",
	})
	if !errors.Is(err, ErrTaskHasNoCatalog) {
		t.Fatalf("want ErrTaskHasNoCatalog, got %v", err)
	}

	// 2. control_not_in_catalog beats unselected server, bad reason, non-member, bad expiry.
	_, err = f.svc.CreateException(ctx, 1, std, NewException{
		ControlID: "missing", ServerID: srvDB, Reason: "", OwnerUserID: 999, ExpiresAt: "bad",
	})
	if !errors.Is(err, ErrControlNotInCatalog) {
		t.Fatalf("want ErrControlNotInCatalog, got %v", err)
	}

	// 3. server_not_selected beats bad reason, non-member, bad expiry.
	_, err = f.svc.CreateException(ctx, 1, std, NewException{
		ControlID: "c1", ServerID: srvDB, Reason: "", OwnerUserID: 999, ExpiresAt: "bad",
	})
	if !errors.Is(err, ErrServerNotSelected) {
		t.Fatalf("want ErrServerNotSelected, got %v", err)
	}

	// 4. reason validation beats non-member, bad expiry.
	_, err = f.svc.CreateException(ctx, 1, std, NewException{
		ControlID: "c1", ServerID: srvWeb, Reason: "   ", OwnerUserID: 999, ExpiresAt: "bad",
	})
	var fe *FieldError
	if !errors.As(err, &fe) || fe.Field != "reason" {
		t.Fatalf("want FieldError on reason, got %v", err)
	}

	// 5. exception_owner_not_member beats bad expiry.
	_, err = f.svc.CreateException(ctx, 1, std, NewException{
		ControlID: "c1", ServerID: srvWeb, Reason: "valid reason", OwnerUserID: 999, ExpiresAt: "bad",
	})
	if !errors.Is(err, ErrExceptionOwnerNotMember) {
		t.Fatalf("want ErrExceptionOwnerNotMember, got %v", err)
	}

	// 6. exception_expiry_invalid: past, now, and 365 days + 1 second.
	for _, badExp := range []time.Time{
		now.Add(-time.Second),
		now,
		now.Add(365*24*time.Hour + time.Second),
	} {
		_, err = f.svc.CreateException(ctx, 1, std, NewException{
			ControlID: "c1", ServerID: srvWeb, Reason: "valid reason", OwnerUserID: 1,
			ExpiresAt: badExp.Format(time.RFC3339),
		})
		if !errors.Is(err, ErrExceptionExpiryInvalid) {
			t.Fatalf("expiry %v: want ErrExceptionExpiryInvalid, got %v", badExp, err)
		}
	}

	// Exactly 365 days is accepted.
	exact365 := now.Add(365 * 24 * time.Hour)
	created, err := f.svc.CreateException(ctx, 1, std, NewException{
		ControlID: "c1", ServerID: srvWeb, Reason: "  valid\nreason  ", OwnerUserID: 1,
		ExpiresAt: exact365.Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("exact 365 days failed: %v", err)
	}
	if created.State != ExceptionStateActive || created.Reason != "valid\nreason" {
		t.Errorf("created = %+v", created)
	}

	// Second active exception is 409 exception_already_active.
	_, err = f.svc.CreateException(ctx, 1, std, NewException{
		ControlID: "c1", ServerID: srvWeb, Reason: "another", OwnerUserID: 1,
		ExpiresAt: now.Add(24 * time.Hour).Format(time.RFC3339),
	})
	if !errors.Is(err, ErrExceptionAlreadyActive) {
		t.Fatalf("want ErrExceptionAlreadyActive, got %v", err)
	}

	// Revoke twice writes only one trail event.
	rev1, err := f.svc.RevokeException(ctx, 1, std, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rev1.State != ExceptionStateRevoked || rev1.RevokedAt == nil || rev1.RevokedBy == nil {
		t.Fatalf("revoked = %+v", rev1)
	}
	rev2, err := f.svc.RevokeException(ctx, 1, std, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rev2.State != ExceptionStateRevoked {
		t.Fatalf("second revoke = %+v", rev2)
	}
	var revokeEvents int
	if err := f.db.QueryRow(`SELECT COUNT(*) FROM audit_events WHERE action = 'control_exception.revoked'`).Scan(&revokeEvents); err != nil || revokeEvents != 1 {
		t.Errorf("revoke audit events = %d (err=%v), want 1", revokeEvents, err)
	}

	// Expired open exception is revoked and replaced in one transaction.
	f.exec(`INSERT INTO control_exceptions (project_id, task_id, control_id, server_id, reason, owner_user_id, expires_at, created_by, created_at)
		VALUES (1, ?, 'c1', ?, 'old expired', 1, ?, 1, ?)`,
		std, srvWeb, now.Add(-time.Minute).Format(time.RFC3339), now.Add(-2*time.Hour).Format(time.RFC3339))

	replaced, err := f.svc.CreateException(ctx, 1, std, NewException{
		ControlID: "c1", ServerID: srvWeb, Reason: "replacement", OwnerUserID: 1,
		ExpiresAt: now.Add(24 * time.Hour).Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("replace expired exception failed: %v", err)
	}
	if replaced.State != ExceptionStateActive || replaced.Reason != "replacement" {
		t.Errorf("replaced = %+v", replaced)
	}
	list, err := f.svc.ListExceptions(ctx, 1, std)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 {
		t.Errorf("list length = %d, want 3", len(list))
	}
}

func TestCreateExceptionConcurrentActiveConflict(t *testing.T) {
	for iteration := 0; iteration < 20; iteration++ {
		f := newFixture(t)
		srv := f.server("web-1", 1, "web")
		std := f.standard("Sign-in", 1, 1, "web")
		f.setCatalog(std, 1, "cis-sign-in", 1, []tasks.CatalogControl{{ID: "c1", Title: "C1"}})
		f.svc = New(f.db, Config{Now: func() time.Time { return now }, Members: fakeMembers{byProject: map[int64][]Member{1: {{ID: 1, Name: "Admin"}}}}})
		ctx := audit.WithActor(context.Background(), audit.Actor{UserID: 1, Name: "Admin"})
		start := make(chan struct{})
		results := make(chan error, 2)
		for i := 0; i < 2; i++ {
			go func() {
				<-start
				_, err := f.svc.CreateException(ctx, 1, std, NewException{ControlID: "c1", ServerID: srv, Reason: "same", OwnerUserID: 1, ExpiresAt: now.Add(24 * time.Hour).Format(time.RFC3339)})
				results <- err
			}()
		}
		close(start)
		var nils, conflicts int
		for i := 0; i < 2; i++ {
			err := <-results
			if err == nil {
				nils++
			} else if errors.Is(err, ErrExceptionAlreadyActive) {
				conflicts++
			} else {
				t.Fatalf("iteration %d: unexpected error: %v", iteration, err)
			}
		}
		if nils != 1 || conflicts != 1 {
			t.Fatalf("iteration %d: nils=%d conflicts=%d", iteration, nils, conflicts)
		}
		var open int
		if err := f.db.QueryRow(`SELECT COUNT(*) FROM control_exceptions WHERE revoked_at IS NULL`).Scan(&open); err != nil || open != 1 {
			t.Fatalf("iteration %d: open=%d err=%v", iteration, open, err)
		}
		f.db.Close()
	}
}

func TestProjectIsolation(t *testing.T) {
	f := newFixture(t)
	ctx := audit.WithActor(context.Background(), audit.Actor{UserID: 1, Name: "Admin"})

	// Project 1 setup.
	srvA := f.server("shared-name", 1, "web")
	stdA := f.standard("Sign-in", 1, 1, "web")
	f.setCatalog(stdA, 1, "cis-sign-in", 1, []tasks.CatalogControl{{ID: "c1", Title: "C1"}})
	f.svc = New(f.db, Config{
		Now:     func() time.Time { return now },
		Members: fakeMembers{byProject: map[int64][]Member{1: {{ID: 1, Name: "Admin"}}, 2: {{ID: 1, Name: "Admin"}}}},
	})
	excA, err := f.svc.CreateException(ctx, 1, stdA, NewException{
		ControlID: "c1", ServerID: srvA, Reason: "project A", OwnerUserID: 1,
		ExpiresAt: now.Add(24 * time.Hour).Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Project 2 setup with same server name and same task slug.
	projB := f.exec(`INSERT INTO projects (name, slug, created_by, created_at) VALUES ('B', 'b', 1, '2026-12-07T00:00:00Z')`)
	repoB := f.exec(`INSERT INTO repositories (project_id, name, url, branch, commit_hash, synced_at, created_by, created_at)
		VALUES (?, 'pack', '/tmp/pack2', 'main', 'abc', '2026-12-07T00:00:00Z', 1, '2026-12-07T00:00:00Z')`, projB)
	envB := f.exec(`INSERT INTO environments (project_id, name, protected, position) VALUES (?, 'prod', 0, 1)`, projB)
	srvB := f.exec(`INSERT INTO servers (project_id, environment_id, name, connection, test_json, created_at)
		VALUES (?, ?, 'shared-name', 'local', '{}', '2026-12-07T00:00:00Z')`, projB, envB)
	f.exec(`INSERT INTO server_groups (server_id, name) VALUES (?, 'web')`, srvB)
	stdB := f.exec(`INSERT INTO tasks (project_id, repository_id, playbook, slug, name, version, created_by, created_at, updated_by, updated_at)
		VALUES (?, ?, 'playbooks/a.yml', 'sign-in', 'Sign-in', 1, 1, '2026-12-07T00:00:00Z', 1, '2026-12-07T00:00:00Z')`, projB, repoB)
	f.exec(`INSERT INTO task_pins (task_id, position, environment_id, group_name) VALUES (?, 0, ?, 'web')`, stdB, envB)
	f.setCatalog(stdB, 1, "cis-sign-in", 1, []tasks.CatalogControl{{ID: "c1", Title: "C1"}})

	// From project B, nothing of A can be read, listed, created or revoked.
	if _, err := f.svc.Controls(ctx, projB, stdA, srvA); !errors.Is(err, ErrTaskNotFound) {
		t.Errorf("Controls cross-project task: got %v, want ErrTaskNotFound", err)
	}
	if _, err := f.svc.Controls(ctx, projB, stdB, srvA); !errors.Is(err, ErrServerNotFound) {
		t.Errorf("Controls cross-project server: got %v, want ErrServerNotFound", err)
	}
	if _, err := f.svc.ListExceptions(ctx, projB, stdA); !errors.Is(err, ErrTaskNotFound) {
		t.Errorf("ListExceptions cross-project: got %v, want ErrTaskNotFound", err)
	}
	if _, err := f.svc.CreateException(ctx, projB, stdB, NewException{
		ControlID: "c1", ServerID: srvA, Reason: "x", OwnerUserID: 1, ExpiresAt: now.Add(24 * time.Hour).Format(time.RFC3339),
	}); !errors.Is(err, ErrServerNotFound) {
		t.Errorf("CreateException cross-project server: got %v, want ErrServerNotFound", err)
	}
	if _, err := f.svc.RevokeException(ctx, projB, stdB, excA.ID); !errors.Is(err, ErrExceptionNotFound) {
		t.Errorf("RevokeException cross-project: got %v, want ErrExceptionNotFound", err)
	}
}
