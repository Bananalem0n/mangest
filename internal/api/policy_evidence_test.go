package api

import "testing"

func TestPolicyAtBoundDecision(t *testing.T) {
	x := newApprovalAPI(t)
	x.actAs(t, "admin")
	sid := x.dryRunSchedule(t, "Decision")
	sch := x.schedule(t, sid)
	x.approveAs(t, "protected", id(sch["approval"].(obj)["approval_id"]), 200)
	x.srv.beforeHandoff = func() {
		x.srv.beforeHandoff = nil
		if _, err := x.db.DB().Exec(`INSERT INTO iam_execution_policy_history VALUES(1,1,'{"Version":"1","Statement":[{"Effect":"Allow","Principal":["*"],"Action":["tasks:Execute"],"Resource":["projects/1/tasks/*"]}]}',1,CURRENT_TIMESTAMP)`); err != nil {
			t.Fatal(err)
		}
	}
	x.due(t, sid)
	x.waitAll(t)
	if _, err := x.db.DB().Exec(`INSERT INTO iam_execution_policy_history VALUES(1,2,NULL,1,CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	var rid int64
	if err := x.db.DB().QueryRow(`SELECT id FROM runs WHERE handed_at IS NOT NULL`).Scan(&rid); err != nil {
		t.Fatal(err)
	}
	p, ok := x.evidence(t, rid)["manifest"].(obj)["policy"].(obj)
	if !ok || p["revision"] != 1.0 || p["active"] != true {
		t.Fatalf("historical decision: %v", p)
	}
}
