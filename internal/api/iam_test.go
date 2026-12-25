package api

import (
	"fmt"
	"strings"
	"testing"
)

func TestManagedExecutionPolicy(t *testing.T) {
	a := newTaskAPI(t, nil)
	const endpoint = "/api/projects/1/iam/execution-policy"
	tid := id(a.want(t, "POST", "/api/projects/1/tasks", showValuesTask, 201)["id"])
	path := fmt.Sprintf("/api/projects/1/tasks/%d/runs", tid)
	const body = `{"values":{"message":"x"},"server_ids":[1]}`
	initial := a.want(t, "GET", endpoint, "", 200)
	if initial["policy"] != nil || initial["revision"] != 0.0 {
		t.Fatalf("unexpected initial state %v", initial)
	}
	for _, bad := range []string{`{"revision":0}`, `{"policy":null}`, `{"revision":0,"policy":{},"policy":null}`, `{"revision":0,"policy":{"Version":"1","Statement":null}}`, `{"revision":0,"policy":{"Version":"1","Statement":[{"Effect":"Allow","Principal":["*"],"Action":["tasks:Execute"],"Resource":["projects/1/tasks/9999"]}]}}`} {
		a.refused(t, "PUT", endpoint, bad, 422, "validation_error")
	}
	a.refused(t, "PUT", endpoint, `{"revision":0,"policy_json":"null"}`, 422, "validation_error")
	const block = `{"revision":0,"policy_json":"{\"Version\":\"1\",\"Statement\":[]}"}`
	a.want(t, "PUT", endpoint, block, 200)
	if got := a.want(t, "GET", endpoint, "", 200); got["revision"] != 1.0 || got["policy"] == nil {
		t.Fatal(got)
	}
	a.refused(t, "PUT", endpoint, block, 409, "policy_conflict")
	a.refused(t, "POST", path, body, 403, "policy_denied")
	allow := fmt.Sprintf(`{"revision":1,"policy":{"Version":"1","Statement":[{"Effect":"Allow","Principal":["*"],"Action":["tasks:Execute"],"Resource":["projects/1/tasks/%d"],"Condition":{"Target":[1],"Environment":[1]}}]}}`, tid)
	a.want(t, "PUT", endpoint, allow, 200)
	a.refused(t, "POST", "/api/projects/1/runs", `{"repository_id":1,"playbook":"playbooks/show-values.yml","server_ids":[1],"dry_run":true}`, 403, "policy_denied")
	started := a.want(t, "POST", path, body, 202)
	if result := a.waitRun(t, id(started["id"])); result["status"] != "succeeded" {
		t.Fatal(result["status"])
	}
	a.want(t, "PUT", endpoint, `{"revision":2,"policy":null}`, 200)
	checkDecision := func(run obj, revision float64, active bool) {
		t.Helper()
		ev := a.want(t, "GET", fmt.Sprintf("/api/projects/1/runs/%d/evidence", id(run["id"])), "", 200)
		p, ok := ev["manifest"].(obj)["policy"].(obj)
		if !ok || p["revision"] != revision || p["active"] != active {
			t.Fatalf("decision %v", p)
		}
	}
	checkDecision(started, 2, true)
	disabled := a.want(t, "POST", path, body, 202)
	a.waitRun(t, id(disabled["id"]))
	checkDecision(disabled, 3, false)
	if got := a.want(t, "GET", endpoint, "", 200); got["revision"] != 3.0 || got["policy"] != nil {
		t.Fatal(got)
	}
}
func TestManagedExecutionPolicySchedule(t *testing.T) {
	x := newApprovalAPI(t)
	x.actAs(t, "admin")
	sid := x.dryRunSchedule(t, "Policy test")
	x.actAs(t, "owner")
	x.want(t, "PUT", "/api/projects/1/iam/execution-policy", `{"revision":0,"policy":{"Version":"1","Statement":[]}}`, 200)
	x.due(t, sid)
	reason, _ := x.schedule(t, sid)["paused_reason"].(string)
	if !strings.Contains(reason, "policy") || x.count(t, `SELECT count(*) FROM runs`) != 0 {
		t.Fatalf("expected policy pause before start, got %q", reason)
	}
}
func TestManagedExecutionPolicyAtHandoff(t *testing.T) {
	x := newApprovalAPI(t)
	x.actAs(t, "admin")
	sid := x.dryRunSchedule(t, "Revocation")
	sch := x.schedule(t, sid)
	x.approveAs(t, "protected", id(sch["approval"].(obj)["approval_id"]), 200)
	x.srv.beforeHandoff = func() {
		x.srv.beforeHandoff = nil
		_, err := x.db.DB().Exec(`INSERT INTO iam_execution_policy_history(project_id,revision,policy,actor,created_at) VALUES(1,1,'{"Version":"1","Statement":[]}',1,CURRENT_TIMESTAMP)`)
		if err != nil {
			t.Error(err)
		}
	}
	x.due(t, sid)
	x.waitAll(t)
	if x.count(t, `SELECT count(*) FROM runs WHERE handed_at IS NOT NULL`) != 0 || x.count(t, `SELECT count(*) FROM runs WHERE status='cancelled'`) != 1 {
		t.Fatal("policy revocation did not stop handoff")
	}
}
