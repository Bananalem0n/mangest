package runs

import (
	"context"
	"errors"
	"testing"

	"mangest/internal/access"
	"mangest/internal/iam"
)

func TestExecutionPolicyLiveMembership(t *testing.T) {
	f := newFixture(t)
	db := f.db.DB()
	ctx := context.Background()
	exec := func(query string) {
		t.Helper()
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO user_groups(id,slug,name,created_by,created_at) VALUES(42,'ops','Ops',1,CURRENT_TIMESTAMP)`)
	exec(`INSERT INTO project_groups(project_id,group_id,role,added_by,added_at) VALUES(1,42,'operator',1,CURRENT_TIMESTAMP)`)
	exec(`INSERT INTO user_group_members(group_id,user_id,added_by,added_at) VALUES(42,1,1,CURRENT_TIMESTAMP)`)
	svc := access.New(db, access.Config{})
	update := iam.State{Policy: []byte(`{"Version":"1","Statement":[{"Effect":"Allow","Principal":["group:42"],"Action":["runs:Create"],"Resource":["projects/1/custom"]}]}`)}
	if _, err := svc.SaveExecutionPolicy(ctx, 1, 1, update); err != nil {
		t.Fatal(err)
	}
	server := local(1, "recorded-1")
	server.Environment.ID = 1
	req := f.request(t, "playbooks/ping.yml", "", server)
	req.ProjectID = 1
	req.StartedByUserID = 1
	c := checked{Request: req}
	recheck := func() error {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		_, err = access.FinalExecutionIn(ctx, tx, c.ProjectID, c.StartedByUserID, c.TaskID, policyTargets(c))
		return err
	}
	if err := recheck(); err != nil {
		t.Fatal(err)
	}
	exec(`DELETE FROM user_group_members WHERE group_id=42`)
	if err := recheck(); !errors.Is(err, iam.ErrDenied) {
		t.Fatalf("revoked group: %v", err)
	}
	if r, err := f.svc.Start(ctx, req); !errors.Is(err, iam.ErrDenied) || r.ID != 0 {
		t.Fatalf("direct start after revocation: %d %v", r.ID, err)
	}
	exec(`UPDATE iam_execution_policy_history SET policy='{}' WHERE project_id=1`)
	if err := recheck(); !errors.Is(err, iam.ErrDenied) {
		t.Fatalf("invalid stored policy: %v", err)
	}
}
