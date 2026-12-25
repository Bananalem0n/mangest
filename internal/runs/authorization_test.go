package runs

import (
	"context"
	"errors"
	"testing"

	"mangest/internal/iam"
)

func TestFinalProtectedGrant(t *testing.T) {
	for _, active := range []bool{false, true} {
		f := newFixture(t)
		db := f.db.DB()
		exec := func(sql string) {
			t.Helper()
			if _, err := db.Exec(sql); err != nil {
				t.Fatal(err)
			}
		}
		exec(`INSERT INTO users(id,email,display_name,created_at) VALUES(42,'op@example.test','Op','2026-12-18T00:00:00Z');
  INSERT INTO project_members(project_id,user_id,role,may_run_protected,added_by,added_at) VALUES(1,42,'operator',1,1,'2026-12-18T00:00:00Z');
  UPDATE environments SET protected=1 WHERE id=1`)
		if active {
			exec(`INSERT INTO iam_execution_policy_history VALUES(1,1,'{"Version":"1","Statement":[{"Effect":"Allow","Principal":["*"],"Action":["runs:Create"],"Resource":["projects/1/custom"]}]}',1,'2026-12-18T00:00:00Z')`)
		}
		srv := local(1, "recorded-1")
		srv.Environment.ID = 1
		srv.Environment.Protected = true
		req := f.request(t, "playbooks/ping.yml", "", srv)
		req.ProjectID = 1
		req.StartedByUserID = 42
		req.ConfirmProtected = true
		req.DryRun = active
		reached := false
		req.Verify = func(string) error {
			reached = true
			exec(`UPDATE project_members SET may_run_protected=0 WHERE user_id=42`)
			return nil
		}
		r, err := f.svc.Start(context.Background(), req)
		if !reached || !errors.Is(err, iam.ErrDenied) || r.ID == 0 {
			t.Errorf("policy=%v: reached=%v, id=%d, err=%v", active, reached, r.ID, err)
		}
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM run_evidence WHERE execution_json <> ''`).Scan(&n); err != nil || n != 0 {
			t.Errorf("execution records=%d, err=%v", n, err)
		}
	}
}
