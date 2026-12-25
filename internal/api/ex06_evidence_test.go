package api

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Run evidence (docs/api-execution.md, section 21): every run records who
// started it, whom it ran as, who asked and who approved, the revision, the
// fallback, the inputs by name and what reached Ansible. GET …/runs/{id}/
// evidence answers it to whoever may see the run. It never holds a secret,
// a digest, a binding key or a path of mangest's data folder.

func (x *approvalAPI) evidence(t *testing.T, runID int64) obj {
	t.Helper()
	return x.want(t, "GET", fmt.Sprintf("/api/projects/1/runs/%d/evidence", runID), "", http.StatusOK)
}

// unguarded takes the fixture's environment out of approval and
// protection, so its runs and schedules are a person's or a schedule's own.
func (x *approvalAPI) unguarded(t *testing.T) {
	t.Helper()
	x.actAs(t, "owner")
	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"require_approval": false}`, http.StatusOK)
	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"protected": false}`, http.StatusOK)
}

// noLeak fails when the evidence holds a secret or anything internal.
func (x *approvalAPI) noLeak(t *testing.T, ev obj, secrets ...string) {
	t.Helper()
	body := jsonText(ev)
	for _, s := range append(secrets, x.data, "binding_key", "digest", "binding_json", ".secrets", "ssh_key_path") {
		if strings.Contains(body, s) {
			t.Errorf("the evidence holds %q: %s", s, body)
		}
	}
	for _, hex := range regexp.MustCompile(`[0-9a-f]{64}`).FindAllString(body, -1) {
		t.Errorf("the evidence holds a 64-character hex string %s", hex)
	}
}

func actorOf(v any) (int64, string) {
	a, _ := v.(obj)
	if a == nil {
		return 0, ""
	}
	name, _ := a["name"].(string)
	return id(a["user_id"]), name
}

func wantLimits(t *testing.T, ev obj) {
	t.Helper()
	l, _ := ev["limits"].(obj)
	if l == nil || l["reproducible"] != "partial" || !strings.Contains(fmt.Sprint(l["isolation"]), "No sandbox") ||
		len(l["not_recorded"].([]any)) == 0 || !strings.Contains(fmt.Sprint(l["reproduction"]), "Not an exact replay") {
		t.Errorf("limits = %v, want partial reproduction, no sandbox claimed and what is not recorded", ev["limits"])
	}
}

// A person's task run and custom run: who, as whom, from mangest's synced
// checkout, the inputs by name and a credential by its value version only.
func TestEvidenceOfAPersonsRuns(t *testing.T) {
	x := newApprovalAPI(t)
	x.unguarded(t)
	cred := x.want(t, "POST", "/api/projects/1/credentials", `{"name": "api-token", "kind": "secret", "value": "s3cret-q7-value"}`, http.StatusCreated)
	task := x.want(t, "POST", "/api/projects/1/tasks", `{"repository_id": 1, "playbook": "playbooks/show-values.yml", "name": "Secret task",
		"fields": [{"variable": "message", "label": "Message", "kind": "text", "required": true},
		{"variable": "api_token", "label": "API token", "kind": "credential", "credential_kind": "secret", "required": true}]}`, http.StatusCreated)
	x.actAs(t, "requester")
	run := x.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/runs", id(task["id"])),
		fmt.Sprintf(`{"values": {"message": "evidence-q1", "api_token": %d}, "server_ids": [%d]}`, id(cred["id"]), x.server), http.StatusAccepted)
	runID := id(run["id"])
	if got := x.waitRun(t, runID); got["status"] != "succeeded" {
		t.Fatalf("run = %v", got)
	}

	x.actAs(t, "viewer")
	ev := x.evidence(t, runID)
	if id(ev["run_id"]) != runID || ev["recorded"] != true || ev["handed_at"] != nil {
		t.Errorf("evidence = %v", ev)
	}
	m := ev["manifest"].(obj)
	trig := m["trigger"].(obj)
	if by, _ := actorOf(trig["by"]); trig["kind"] != "person" || by != x.people["requester"] || trig["schedule"] != nil {
		t.Errorf("trigger = %v, want the requester's own start", trig)
	}
	if as, name := actorOf(m["runs_as"]); as != x.people["requester"] || name != "requester" || m["approval"] != nil {
		t.Errorf("runs_as = %v, approval = %v", m["runs_as"], m["approval"])
	}
	if p, ok := m["policy"].(obj); !ok || p["revision"] != 0.0 || p["active"] != false {
		t.Fatalf("never configured: %v", p)
	}
	rev := m["revision"].(obj)
	tk, _ := rev["task"].(obj)
	if rev["bound"] != false || rev["source"] != "synced_checkout" || rev["commit"] != x.commitOf(t) || rev["revision_role"] != nil ||
		tk == nil || id(tk["id"]) != id(task["id"]) || id(tk["version"]) != 1 {
		t.Errorf("revision = %v", rev)
	}
	values := m["inputs"].(obj)["values"].([]any)
	if len(values) != 2 || values[0].(obj)["name"] != "api_token" || values[1].(obj)["name"] != "message" || values[1].(obj)["credential"] != nil {
		t.Fatalf("values = %v", values)
	}
	c := values[0].(obj)["credential"].(obj)
	if id(c["id"]) != id(cred["id"]) || c["name"] != "api-token" || c["kind"] != "secret" || id(c["value_version"]) != 1 {
		t.Errorf("credential = %v, want named with its value version", c)
	}
	srv := m["servers"].([]any)[0].(obj)
	if id(srv["id"]) != x.server || srv["name"] != "this-machine" || srv["environment"] != "default" || srv["connection"] != "local" ||
		srv["key_file"] != "not set" || srv["from_file"] != nil {
		t.Errorf("server = %v", srv)
	}
	exe, _ := ev["execution"].(obj)
	if exe == nil || exe["versions"].(obj)["ansible_core"] == "" || exe["isolation"].(obj)["sandbox"] != "none" {
		t.Errorf("execution = %v, want what reached Ansible, no sandbox", ev["execution"])
	}
	wantLimits(t, ev)
	x.noLeak(t, ev, "s3cret-q7-value", "evidence-q1")

	// A custom run: no task, the person's own.
	x.actAs(t, "requester")
	custom := x.want(t, "POST", "/api/projects/1/runs", fmt.Sprintf(`{"repository_id": 1, "playbook": "playbooks/show-values.yml",
		"server_ids": [%d], "arguments": {"message": "custom-q2"}}`, x.server), http.StatusAccepted)
	x.waitRun(t, id(custom["id"]))
	ev = x.evidence(t, id(custom["id"]))
	m = ev["manifest"].(obj)
	if m["trigger"].(obj)["kind"] != "person" || m["revision"].(obj)["task"] != nil || m["inputs"].(obj)["values"].([]any)[0].(obj)["name"] != "message" {
		t.Errorf("custom run manifest = %v", m)
	}
	x.noLeak(t, ev, "custom-q2")

	// A run recorded before this version has no evidence, and none is made up.
	if _, err := x.db.DB().Exec(`DELETE FROM run_evidence WHERE run_id = ?`, runID); err != nil {
		t.Fatal(err)
	}
	ev = x.evidence(t, runID)
	if ev["recorded"] != false || ev["manifest"] != nil || ev["execution"] != nil ||
		!strings.Contains(fmt.Sprint(ev["limits"].(obj)["note"]), "before mangest recorded evidence") {
		t.Errorf("legacy evidence = %v", ev)
	}
	x.refused(t, "GET", "/api/projects/1/runs/999/evidence", "", http.StatusNotFound, "run_not_found")
}

// An approved run: the approver started it, it ran as the asker, under the
// approval named with both people, bound to the approved files.
func TestEvidenceOfAnApprovedRun(t *testing.T) {
	x := newApprovalAPI(t)
	commitA := x.commitOf(t)
	appID := x.ask(t, "approve me")
	out := x.approveAs(t, "admin", appID, http.StatusAccepted)
	runID := id(out["run"].(obj)["id"])
	x.waitRun(t, runID)

	x.actAs(t, "viewer")
	ev := x.evidence(t, runID)
	m := ev["manifest"].(obj)
	trig := m["trigger"].(obj)
	if by, _ := actorOf(trig["by"]); trig["kind"] != "approval" || by != x.people["admin"] {
		t.Errorf("trigger = %v, want the approver's approval", trig)
	}
	if as, _ := actorOf(m["runs_as"]); as != x.people["requester"] {
		t.Errorf("runs_as = %v, want the asker", m["runs_as"])
	}
	app, _ := m["approval"].(obj)
	if app == nil {
		t.Fatalf("manifest = %v, want its approval", m)
	}
	asker, _ := actorOf(app["requested_by"])
	approver, _ := actorOf(app["approved_by"])
	if id(app["id"]) != appID || app["kind"] != "run" || app["role"] != "request" || asker != x.people["requester"] ||
		approver != x.people["admin"] || app["approved_at"] == nil || app["independent"] != true || app["fallback"] != nil {
		t.Errorf("approval = %v", app)
	}
	rev := m["revision"].(obj)
	if rev["bound"] != true || rev["source"] != "approved_snapshot" || rev["revision_role"] != "approved" || rev["commit"] != commitA {
		t.Errorf("revision = %v, want bound to the approved snapshot at %s", rev, commitA)
	}
	if ev["handed_at"] == nil || ev["execution"] == nil {
		t.Errorf("evidence = %v, want handed and executed", ev)
	}
	x.noLeak(t, ev, "approve me")
}

// A schedule's starts: mangest started them, as the person the schedule
// runs as, named with the schedule; a bound one also with its approval.
func TestEvidenceOfScheduledStarts(t *testing.T) {
	x := newApprovalAPI(t)
	schID := x.approvedNightly(t)
	x.due(t, schID)
	runID := x.lastRun(t, schID)
	x.waitRun(t, runID)
	x.actAs(t, "viewer")
	ev := x.evidence(t, runID)
	m := ev["manifest"].(obj)
	trig := m["trigger"].(obj)
	sch, _ := trig["schedule"].(obj)
	if trig["kind"] != "schedule" || trig["by"] != nil || sch == nil || id(sch["id"]) != schID || sch["name"] != "Nightly" {
		t.Errorf("trigger = %v, want the schedule, started by mangest", trig)
	}
	if as, _ := actorOf(m["runs_as"]); as != x.people["owner"] {
		t.Errorf("runs_as = %v, want the schedule's maker", m["runs_as"])
	}
	app, _ := m["approval"].(obj)
	if app == nil || app["kind"] != "schedule" {
		t.Fatalf("approval = %v", m["approval"])
	}
	if approver, _ := actorOf(app["approved_by"]); approver != x.people["protected"] || m["revision"].(obj)["bound"] != true {
		t.Errorf("approval = %v, revision = %v", app, m["revision"])
	}
	if n := x.count(t, `SELECT count(*) FROM run_evidence WHERE run_id = ? AND trigger = 'schedule' AND schedule_id = ?`, runID, schID); n != 1 {
		t.Errorf("the evidence row does not name the schedule")
	}

	// Unguarded: no approval, the synced checkout.
	y := newApprovalAPI(t)
	y.unguarded(t)
	yID := id(y.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", y.task),
		fmt.Sprintf(`{"name": "Nightly", "cron_expr": "@daily", "server_ids": [%d], "values": {"message": "night"}}`, y.server), http.StatusCreated)["id"])
	y.due(t, yID)
	yRun := y.lastRun(t, yID)
	y.waitRun(t, yRun)
	m = y.evidence(t, yRun)["manifest"].(obj)
	if m["trigger"].(obj)["kind"] != "schedule" || m["approval"] != nil || m["revision"].(obj)["source"] != "synced_checkout" ||
		m["revision"].(obj)["bound"] != false {
		t.Errorf("unguarded scheduled manifest = %v", m)
	}
}

// A fallback start names the newer approval it stands in for and the failed
// start before it; that failed start shows that nothing reached Ansible.
func TestEvidenceOfAFallbackStart(t *testing.T) {
	x := newApprovalAPI(t)
	schID, commitA := x.verifiedAtA(t)
	inForceA := id(x.schedule(t, schID)["revision"].(obj)["in_force"].(obj)["approval_id"])
	commitB := x.promoted(t, schID, markedPlaybook)
	candB := id(x.schedule(t, schID)["revision"].(obj)["in_force"].(obj)["approval_id"])
	var token string
	if err := x.db.DB().QueryRow(`SELECT token FROM revision_snapshots WHERE commit_hash = ? AND state = 'ready'`, commitB).Scan(&token); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(x.data, "revisions", token, "files", "EXTRA.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	x.due(t, schID)
	x.waitAll(t)
	failed := x.lastRun(t, schID)
	if failed == 0 {
		// A start that failed before Ansible is not the schedule's last
		// run; read it from the runs.
		_ = x.db.DB().QueryRow(`SELECT max(id) FROM runs WHERE commit_hash = ?`, commitB).Scan(&failed)
	}
	x.actAs(t, "viewer")
	ev := x.evidence(t, failed)
	if ev["execution"] != nil || ev["handed_at"] != nil || ev["manifest"].(obj)["revision"].(obj)["revision_role"] != "candidate" {
		t.Errorf("the failed start's evidence = %v, want a candidate that never reached Ansible", ev)
	}

	x.due(t, schID)
	fallbackRun := x.lastRun(t, schID)
	x.waitRun(t, fallbackRun)
	x.actAs(t, "viewer")
	ev = x.evidence(t, fallbackRun)
	m := ev["manifest"].(obj)
	if rev := m["revision"].(obj); rev["revision_role"] != "fallback" || rev["commit"] != commitA {
		t.Errorf("revision = %v, want A as the fallback", rev)
	}
	app := m["approval"].(obj)
	fb, _ := app["fallback"].(obj)
	if id(app["id"]) != inForceA || fb == nil || id(fb["instead_of_approval_id"]) != candB || id(fb["after_run_id"]) != failed ||
		!strings.Contains(fmt.Sprint(fb["note"]), "does not undo") {
		t.Errorf("approval = %v, want A standing in for %d after run %d", app, candB, failed)
	}
}
