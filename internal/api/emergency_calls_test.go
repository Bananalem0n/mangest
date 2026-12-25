package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// The emergency stop (docs/api-emergency-stop.md): engage and release, the project
// field, the trail and the three early checks.

func (x *approvalAPI) engage(t *testing.T, who, body string) obj {
	t.Helper()
	x.actAs(t, who)
	return x.want(t, "POST", "/api/projects/1/emergency-stop", body, http.StatusOK)
}

func (x *approvalAPI) project1(t *testing.T) obj {
	t.Helper()
	return x.want(t, "GET", "/api/projects/1", "", http.StatusOK)
}

// stopEvents is project's emergency stop events, oldest first.
func (x *approvalAPI) stopEvents(t *testing.T, project int) []obj {
	t.Helper()
	var out []obj
	list := x.want(t, "GET", fmt.Sprintf("/api/projects/%d/events?limit=500", project), "", http.StatusOK)["events"].([]any)
	for i := len(list) - 1; i >= 0; i-- {
		e := list[i].(obj)
		if strings.HasPrefix(fmt.Sprint(e["action"]), "project.emergency_stop_") {
			out = append(out, e)
		}
	}
	return out
}

func TestEmergencyStopEngage(t *testing.T) {
	x := newApprovalAPI(t)
	x.actAs(t, "owner")
	x.want(t, "POST", "/api/projects", `{"name": "Two"}`, http.StatusCreated)

	// A viewer, and a viewer handed a task, may not engage.
	handed := addUser(t, x.db.DB(), "handed")
	x.people["handed"] = handed
	group := addGroup(t, x.db.DB(), "support", 1, "viewer", handed)
	x.want(t, "PUT", fmt.Sprintf("/api/projects/1/tasks/%d/access", x.task), fmt.Sprintf(`{"run_access": "groups", "group_ids": [%d]}`, group), http.StatusOK)
	for _, who := range []string{"viewer", "handed"} {
		x.actAs(t, who)
		if who == "handed" {
			if task := x.want(t, "GET", fmt.Sprintf("/api/projects/1/tasks/%d", x.task), "", http.StatusOK); task["may_run"] != true {
				t.Fatalf("the handed viewer may not run the task: %v", task["may_run"])
			}
		}
		e := x.refused(t, "POST", "/api/projects/1/emergency-stop", `{"reason": "x"}`, http.StatusForbidden, "forbidden")
		if d, _ := e["details"].(obj); d == nil || d["needs"] != "operator" {
			t.Errorf("%s: details %v, want needs operator", who, e["details"])
		}
	}
	if n := x.count(t, `SELECT count(*) FROM projects WHERE emergency_stop_at IS NOT NULL OR emergency_stop_revision <> 0`); n != 0 {
		t.Fatalf("a refused engage set the stop")
	}

	// The reason's rule, and unknown fields.
	x.actAs(t, "operator")
	for _, body := range []string{
		fmt.Sprintf(`{"reason": %q}`, strings.Repeat("é", 501)),
		`{"reason": "tab\there"}`,
		`{"reason": 5}`,
	} {
		if d := x.refused(t, "POST", "/api/projects/1/emergency-stop", body, http.StatusUnprocessableEntity, "validation_error")["details"].(obj); d["field"] != "reason" {
			t.Errorf("%s: details %v, want field reason", body, d)
		}
	}
	if d := x.refused(t, "POST", "/api/projects/1/emergency-stop", `{"why": "x"}`, http.StatusUnprocessableEntity, "validation_error")["details"].(obj); d["field"] != "why" {
		t.Errorf("unknown field: details %v", d)
	}

	// The operator engages.
	out := x.engage(t, "operator", `{"reason": "  disk full\non web-1  "}`)
	stop, _ := out["emergency_stop"].(obj)
	if stop == nil || stop["engaged_by_name"] != "operator" || id(stop["engaged_by"]) != x.people["operator"] ||
		stop["reason"] != "disk full\non web-1" || id(stop["revision"]) != 1 || stop["engaged_at"] == nil {
		t.Fatalf("engage = %v", out)
	}
	if jsonText(out["runs_asked_to_stop"]) != "[]" {
		t.Errorf("runs_asked_to_stop = %v, want []", out["runs_asked_to_stop"])
	}
	p := x.project1(t)
	if jsonText(p["emergency_stop"]) != jsonText(stop) || id(p["emergency_stop_revision"]) != 1 {
		t.Errorf("project = %v, want the stop", p)
	}

	// Again, as an admin: one stop, the first engager kept, revision 2.
	again := x.engage(t, "admin", `{"reason": "second"}`)["emergency_stop"].(obj)
	if again["engaged_by_name"] != "operator" || again["engaged_at"] != stop["engaged_at"] || again["reason"] != stop["reason"] || id(again["revision"]) != 2 {
		t.Errorf("engage again = %v, want the first stop at revision 2", again)
	}
	events := x.stopEvents(t, 1)
	if len(events) != 2 || events[0]["actor"] != "operator" || events[1]["actor"] != "admin" ||
		jsonText(events[0]["changes"]) != `{"reason":[null,"disk full\non web-1"],"revision":[0,1]}` ||
		jsonText(events[1]["changes"]) != `{"reason":[null,"second"],"revision":[1,2]}` {
		t.Errorf("events = %v, want two engaged events", events)
	}

	// Project 2 is untouched.
	x.actAs(t, "owner")
	two := x.want(t, "GET", "/api/projects/2", "", http.StatusOK)
	if v, ok := two["emergency_stop"]; !ok || v != nil || id(two["emergency_stop_revision"]) != 0 {
		t.Errorf("project 2 = %v, want emergency_stop null at revision 0", two)
	}
	for _, p := range x.want(t, "GET", "/api/projects", "", http.StatusOK)["projects"].([]any) {
		if p := p.(obj); id(p["id"]) == 1 && p["emergency_stop"] == nil || id(p["id"]) == 2 && p["emergency_stop"] != nil {
			t.Errorf("project list: %v", p)
		}
	}
	if n := len(x.stopEvents(t, 2)); n != 0 {
		t.Errorf("project 2 has %d stop events", n)
	}
}

func TestEmergencyStopRelease(t *testing.T) {
	x := newApprovalAPI(t)
	const path = "/api/projects/1/emergency-stop/release"
	x.engage(t, "operator", `{}`)

	x.actAs(t, "operator")
	if d := x.refused(t, "POST", path, `{"reason": "ok", "revision": 1}`, http.StatusForbidden, "forbidden")["details"].(obj); d["needs"] != "admin" {
		t.Errorf("operator release: details %v, want needs admin", d)
	}
	x.actAs(t, "admin")
	for body, field := range map[string]string{
		`{"revision": 1}`:                         "reason",
		`{"reason": "   ", "revision": 1}`:        "reason",
		`{"reason": "ok"}`:                        "revision",
		`{"reason": "ok", "revision": "1"}`:       "revision",
		`{"reason": "ok", "revision": 1.5}`:       "revision",
		`{"reason": "ok", "revision": 1, "x": 1}`: "x",
	} {
		if d := x.refused(t, "POST", path, body, http.StatusUnprocessableEntity, "validation_error")["details"].(obj); d["field"] != field {
			t.Errorf("%s: details %v, want field %s", body, d, field)
		}
	}

	// A stale revision: someone engaged again after it was read.
	read := id(x.project1(t)["emergency_stop_revision"])
	x.engage(t, "operator", `{"reason": "again"}`)
	x.actAs(t, "admin")
	x.refused(t, "POST", path, fmt.Sprintf(`{"reason": "safe", "revision": %d}`, read), http.StatusConflict, "stop_changed")
	if p := x.project1(t); p["emergency_stop"] == nil || id(p["emergency_stop_revision"]) != 2 {
		t.Fatalf("after stop_changed: %v, want the stop still on at revision 2", p)
	}

	out := x.want(t, "POST", path, `{"reason": "disk cleaned", "revision": 2}`, http.StatusOK)
	if v, ok := out["emergency_stop"]; !ok || v != nil || len(out) != 1 {
		t.Errorf("release = %v, want {emergency_stop: null}", out)
	}
	if p := x.project1(t); p["emergency_stop"] != nil || id(p["emergency_stop_revision"]) != 3 {
		t.Errorf("project after release = %v, want null at revision 3", p)
	}
	if n := x.count(t, `SELECT count(*) FROM projects WHERE id = 1 AND emergency_stop_at IS NULL AND emergency_stop_by IS NULL AND emergency_stop_reason = ''`); n != 1 {
		t.Errorf("release left the stop's columns set")
	}
	x.refused(t, "POST", path, `{"reason": "again", "revision": 3}`, http.StatusConflict, "project_not_stopped")

	events := x.stopEvents(t, 1)
	if len(events) != 3 || events[2]["action"] != "project.emergency_stop_released" || events[2]["actor"] != "admin" ||
		jsonText(events[2]["changes"]) != `{"reason":[null,"disk cleaned"],"revision":[2,3]}` {
		t.Errorf("events = %v, want the release last", events)
	}

	// A run starts again.
	x.actAs(t, "owner")
	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"protected": false, "require_approval": false}`, http.StatusOK)
	run := x.want(t, "POST", "/api/projects/1/runs", fmt.Sprintf(`{"repository_id": 1, "playbook": "playbooks/show-values.yml", "server_ids": [%d], "arguments": {"message": "x"}}`, x.server), http.StatusAccepted)
	x.waitRun(t, id(run["id"]))
}

// The person who engaged may release alone.
func TestEmergencyStopEngagerReleasesAlone(t *testing.T) {
	x := newApprovalAPI(t)
	x.engage(t, "admin", `{"reason": "mine"}`)
	x.want(t, "POST", "/api/projects/1/emergency-stop/release", `{"reason": "fixed it", "revision": 1}`, http.StatusOK)
	if x.project1(t)["emergency_stop"] != nil {
		t.Error("the stop is still on")
	}
}

// The three early checks answer before any side effect: no sync, no
// approval claim (the review token stays good), no schedule hold.
func TestEmergencyStopEarlyChecks(t *testing.T) {
	x := newApprovalAPI(t)
	schID := x.approvedNightly(t)
	appID := x.ask(t, "after the stop")
	x.actAs(t, "admin")
	approveBody := x.reviewedBody(t, appID)
	// The schedule's row no longer says what was approved: a start would
	// hold it and ask for a fresh review.
	if _, err := x.db.DB().Exec(`UPDATE task_schedules SET values_json = '{"message":"changed"}' WHERE id = ?`, schID); err != nil {
		t.Fatal(err)
	}
	requests := x.count(t, `SELECT count(*) FROM run_approvals`)
	x.engage(t, "operator", `{"reason": "stop"}`)

	x.due(t, schID)
	if s := x.schedule(t, schID); s["last_skip_reason"] != "This start was skipped because the project's emergency stop was on." {
		t.Errorf("schedule skip = %v", s["last_skip_reason"])
	}
	if n := x.count(t, `SELECT count(*) FROM task_schedules WHERE id = ? AND hold_reason = ''`, schID); n != 1 {
		t.Error("a stopped start held the schedule")
	}
	if n := x.count(t, `SELECT count(*) FROM run_approvals`); n != requests {
		t.Errorf("%d requests after a stopped start, want %d", n, requests)
	}

	x.actAs(t, "admin")
	e := x.refused(t, "POST", x.approvePath(appID), approveBody, http.StatusConflict, "project_stopped")
	if d, _ := e["details"].(obj); e["message"] != stoppedMessage || d == nil || d["engaged_by_name"] != "operator" {
		t.Errorf("approve while stopped = %v", e)
	}
	if a := x.approval(t, appID); a["status"] != "pending" || a["decided_by"] != nil {
		t.Errorf("approval = %v, want pending, undecided", a)
	}

	// Released: the same approve, with the same review, starts the run.
	x.actAs(t, "admin")
	x.want(t, "POST", "/api/projects/1/emergency-stop/release", `{"reason": "safe", "revision": 1}`, http.StatusOK)
	out := x.want(t, "POST", x.approvePath(appID), approveBody, http.StatusAccepted)
	x.waitRun(t, id(out["run"].(obj)["id"]))

	// A custom run, on servers that need no approval, makes no sync.
	x.actAs(t, "owner")
	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"protected": false, "require_approval": false}`, http.StatusOK)
	x.engage(t, "operator", `{}`)
	runs := x.count(t, `SELECT count(*) FROM runs`)
	synced := 0
	x.srv.afterSync = func() { synced++ }
	defer func() { x.srv.afterSync = nil }()
	x.actAs(t, "owner")
	x.refused(t, "POST", "/api/projects/1/runs", fmt.Sprintf(`{"repository_id": 1, "playbook": "playbooks/show-values.yml", "server_ids": [%d], "arguments": {"message": "x"}}`, x.server),
		http.StatusConflict, "project_stopped")
	if synced != 0 {
		t.Errorf("a stopped start synced the repository %d times", synced)
	}
	if n := x.count(t, `SELECT count(*) FROM runs`); n != runs {
		t.Errorf("%d runs after a stopped start, want %d", n, runs)
	}
}
