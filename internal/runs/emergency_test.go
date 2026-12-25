package runs

import (
	"context"
	"errors"
	"testing"
)

// While a project's emergency stop is set, no run of it starts.
func TestEmergencyStopGuard(t *testing.T) {
	ctx := context.Background()
	exec := func(t *testing.T, f fixture, query string, args ...any) {
		t.Helper()
		if _, err := f.db.DB().Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	stop := func(t *testing.T, f fixture, project int64) {
		exec(t, f, `UPDATE projects SET emergency_stop_at='2026-12-19T01:02:03Z', emergency_stop_by=1, emergency_stop_revision=1 WHERE id=?`, project)
	}
	count := func(t *testing.T, f fixture, query string) int {
		t.Helper()
		var n int
		if err := f.db.DB().QueryRow(query).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// What Ansible is given is recorded only past the last guard,
	// so no execution record means no Ansible.
	noAnsible := func(t *testing.T, f fixture) {
		t.Helper()
		if n := count(t, f, `SELECT count(*) FROM run_evidence WHERE execution_json <> ''`); n != 0 {
			t.Fatalf("%d runs reached Ansible", n)
		}
	}
	request := func(t *testing.T, f fixture) Request {
		srv := local(1, "this-mac")
		srv.Environment.ID = 1
		return f.request(t, "playbooks/role.yml", "", srv)
	}

	t.Run("record refuses and records nothing", func(t *testing.T) {
		f := newFixture(t)
		stop(t, f, 1)
		var name string
		if err := f.db.DB().QueryRow(`SELECT display_name FROM users WHERE id=1`).Scan(&name); err != nil {
			t.Fatal(err)
		}
		r, err := f.svc.Start(ctx, request(t, f))
		var se *StoppedError
		if !errors.As(err, &se) || r.ID != 0 {
			t.Fatalf("start while stopped: %d %v", r.ID, err)
		}
		if se.Recorded || se.EngagedAt != "2026-12-19T01:02:03Z" || se.EngagedByName != name {
			t.Fatalf("stopped error: %+v, want engaged by %q", se, name)
		}
		if n := count(t, f, `SELECT COUNT(*) FROM runs`); n != 0 {
			t.Fatalf("%d runs recorded for a refused start", n)
		}
	})

	t.Run("engager gone gives an empty name", func(t *testing.T) {
		f := newFixture(t)
		exec(t, f, `UPDATE projects SET emergency_stop_at='2026-12-19T01:02:03Z' WHERE id=1`)
		_, err := f.svc.Start(ctx, request(t, f))
		var se *StoppedError
		if !errors.As(err, &se) || se.EngagedByName != "" {
			t.Fatalf("stop with no engager: %+v %v", se, err)
		}
	})

	// Both branches of finalDecision: the accountless local caller and a
	// run-as account.
	for _, user := range []int64{0, 42} {
		t.Run("a stop set before the guard cancels the run", func(t *testing.T) {
			f := newFixture(t)
			req := request(t, f)
			if user != 0 {
				exec(t, f, `INSERT INTO users(id,email,display_name,created_at) VALUES(42,'op@example.test','Op','2026-12-18T00:00:00Z');
					INSERT INTO project_members(project_id,user_id,role,added_by,added_at) VALUES(1,42,'operator',1,'2026-12-18T00:00:00Z')`)
				req.StartedByUserID = user
			}
			// Verify runs after the run is recorded and before the last
			// guard: the seam a stop can land in.
			req.Verify = func(string) error { stop(t, f, 1); return nil }
			r, err := f.svc.Start(ctx, req)
			var se *StoppedError
			if !errors.As(err, &se) || !se.Recorded || r.ID == 0 {
				t.Fatalf("user %d: stop at the guard: %d %v", user, r.ID, err)
			}
			if r.Status != StatusCancelled || r.Reason == nil || *r.Reason != ReasonCancelled || r.Message != StoppedAtGuardMessage {
				t.Fatalf("user %d: run ended %s/%v %q", user, r.Status, r.Reason, r.Message)
			}
			noAnsible(t, f)
		})
	}

	// The column made unreadable by renaming it in this test's own
	// database: every start refuses, fail closed.
	t.Run("unreadable stop refuses at record", func(t *testing.T) {
		f := newFixture(t)
		exec(t, f, `ALTER TABLE projects RENAME COLUMN emergency_stop_at TO gone`)
		r, err := f.svc.Start(ctx, request(t, f))
		if err == nil || r.ID != 0 || count(t, f, `SELECT COUNT(*) FROM runs`) != 0 {
			t.Fatalf("start with an unreadable stop: %d %v", r.ID, err)
		}
	})
	t.Run("unreadable stop refuses at the guard", func(t *testing.T) {
		f := newFixture(t)
		req := request(t, f)
		req.Verify = func(string) error {
			exec(t, f, `ALTER TABLE projects RENAME COLUMN emergency_stop_at TO gone`)
			return nil
		}
		r, err := f.svc.Start(ctx, req)
		if err == nil || r.ID == 0 || r.Status == StatusRunning {
			t.Fatalf("guard with an unreadable stop: %d %s %v", r.ID, r.Status, err)
		}
		noAnsible(t, f)
	})
	t.Run("missing project refuses", func(t *testing.T) {
		f := newFixture(t)
		tx, err := f.db.DB().BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		var se *StoppedError
		if err := checkStopped(ctx, tx, 999); err == nil || errors.As(err, &se) {
			t.Fatalf("missing project: %v", err)
		}
	})
	t.Run("another project's stop changes nothing here", func(t *testing.T) {
		f := newFixture(t)
		exec(t, f, `INSERT INTO projects (id, slug, name, created_by, created_at) VALUES (2, 'other', 'Other', 1, '2026-12-19T00:00:00Z')`)
		stop(t, f, 2)
		if run := f.run(t, request(t, f)); run.Status != StatusSucceeded {
			t.Fatalf("run in an unstopped project: %s %q", run.Status, run.Message)
		}
	})
}
