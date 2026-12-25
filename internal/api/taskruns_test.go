package api

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// waitPlaybook runs until the file the release value names exists.
var waitPlaybook = map[string]string{"playbooks/wait.yml": `- name: Wait for the test
  hosts: all
  gather_facts: false
  tasks:
    - name: Wait for the release file
      ansible.builtin.wait_for:
        path: "{{ release }}"
        timeout: 120
`}

func (a *taskAPI) artifact(t *testing.T, run int64, name string) string {
	t.Helper()
	r := call(t, a.ts, "GET", fmt.Sprintf("/api/projects/1/runs/%d/artifacts/%s", run, name), "")
	if r.status != http.StatusOK {
		t.Fatalf("artifact %s of run %d: %d %s", name, run, r.status, r.body)
	}
	return string(r.body)
}

// Acceptance: a task run with values runs the playbook, and the run
// records the task, its version, the arguments with defaults filled in and
// the task's time limit. GET …/runs?task_id= filters.
func TestTaskRunRecordsTheTask(t *testing.T) {
	a := newTaskAPI(t, nil)
	task := a.want(t, "POST", "/api/projects/1/tasks", showValuesTask, http.StatusCreated)
	tid := id(task["id"])
	a.want(t, "PATCH", fmt.Sprintf("/api/projects/1/tasks/%d", tid), `{"base_version": 1, "summary": "v2"}`, http.StatusOK)
	run := a.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/runs", tid), `{"values": {"message": "hello"}, "server_ids": [1]}`, http.StatusAccepted)
	rid := id(run["id"])
	run = a.waitRun(t, rid)
	if run["status"] != "succeeded" || id(run["task_id"]) != tid || run["task_name"] != "Show values" || run["task_version"] != 2.0 ||
		run["timeout_seconds"] != 600.0 || run["playbook"] != "playbooks/show-values.yml" {
		t.Errorf("run %v", run)
	}
	if got := jsonText(run["arguments"]); got != `{"level":"info","lines":500,"message":"hello"}` {
		t.Errorf("arguments %s", got)
	}
	if got := a.artifact(t, rid, "this-machine.txt"); got != "hello|500|info\n" {
		t.Errorf("the playbook got %q", got)
	}
	a.want(t, "POST", "/api/projects/1/runs", `{"repository_id": 1, "playbook": "playbooks/show-values.yml", "server_ids": [1]}`, http.StatusAccepted)
	a.waitAll(t)
	list := a.want(t, "GET", fmt.Sprintf("/api/projects/1/runs?task_id=%d", tid), "", http.StatusOK)["runs"].([]any)
	if len(list) != 1 || id(list[0].(obj)["id"]) != rid {
		t.Errorf("runs of the task: %v", list)
	}
	all := a.want(t, "GET", "/api/projects/1/runs", "", http.StatusOK)["runs"].([]any)
	if custom := all[0].(obj); custom["task_id"] != nil || custom["task_name"] != "" || custom["task_version"] != nil {
		t.Errorf("a playbook's run names a task: %v", custom)
	}
}

// Acceptance: values that do not fit the form are each a
// validation_error on values.<variable>, and fields a task run does not
// take are refused.
func TestTaskRunValues(t *testing.T) {
	a := newTaskAPI(t, nil)
	tid := id(a.want(t, "POST", "/api/projects/1/tasks", showValuesTask, http.StatusCreated)["id"])
	path := fmt.Sprintf("/api/projects/1/tasks/%d/runs", tid)
	for _, c := range []struct{ body, field string }{
		{`{"values": {"message": "x", "other": 1}, "server_ids": [1]}`, "values.other"},
		{`{"values": {"message": "x", "lines": "many"}, "server_ids": [1]}`, "values.lines"},
		{`{"values": {"message": "x", "level": "loud"}, "server_ids": [1]}`, "values.level"},
		{`{"values": {}, "server_ids": [1]}`, "values.message"},
		{`{"values": {"message": ""}, "server_ids": [1]}`, "values.message"},
		{`{"values": [1], "server_ids": [1]}`, "values"},
		{`{"values": {"message": "x"}, "server_ids": []}`, "server_ids"},
		{`{"values": {"message": "x"}, "server_ids": [1], "playbook": "playbooks/ping.yml"}`, "playbook"},
		{`{"values": {"message": "x"}, "server_ids": [1], "timeout_seconds": 5}`, "timeout_seconds"},
	} {
		e := a.refused(t, "POST", path, c.body, http.StatusUnprocessableEntity, "validation_error")
		if e["details"].(obj)["field"] != c.field {
			t.Errorf("%s: %v, want field %s", c.body, e, c.field)
		}
	}
	if n := len(a.want(t, "GET", "/api/projects/1/runs", "", http.StatusOK)["runs"].([]any)); n != 0 {
		t.Errorf("refused runs left %d runs", n)
	}
}

// Acceptance: a task that does not change servers runs on a protected
// environment without confirm_protected; one that does needs it.
func TestTaskRunProtected(t *testing.T) {
	a := newTaskAPI(t, nil)
	tid := id(a.want(t, "POST", "/api/projects/1/tasks", showValuesTask, http.StatusCreated)["id"])
	a.want(t, "PATCH", "/api/projects/1/environments/1", `{"protected": true}`, http.StatusOK)
	path := fmt.Sprintf("/api/projects/1/tasks/%d/runs", tid)
	run := a.want(t, "POST", path, `{"values": {"message": "x"}, "server_ids": [1]}`, http.StatusAccepted)
	a.waitRun(t, id(run["id"]))
	a.want(t, "PATCH", fmt.Sprintf("/api/projects/1/tasks/%d", tid), `{"base_version": 1, "changes_servers": true}`, http.StatusOK)
	a.refused(t, "POST", path, `{"values": {"message": "x"}, "server_ids": [1]}`, http.StatusUnprocessableEntity, "confirmation_needed")
	run = a.want(t, "POST", path, `{"values": {"message": "x"}, "server_ids": [1], "confirm_protected": true}`, http.StatusAccepted)
	if run = a.waitRun(t, id(run["id"])); run["confirmed_protected"] != true {
		t.Errorf("run %v", run)
	}
}

// Acceptance: an archived task is task_archived and a task whose
// playbook is missing is task_playbook_missing.
func TestTaskRunRefusals(t *testing.T) {
	a := newTaskAPI(t, nil)
	tid := id(a.want(t, "POST", "/api/projects/1/tasks", showValuesTask, http.StatusCreated)["id"])
	path := fmt.Sprintf("/api/projects/1/tasks/%d", tid)
	body := `{"values": {"message": "x"}, "server_ids": [1]}`
	a.want(t, "POST", path+"/archive", "", http.StatusOK)
	a.refused(t, "POST", path+"/runs", body, http.StatusConflict, "task_archived")
	a.want(t, "POST", path+"/unarchive", "", http.StatusOK)
	commitTo(t, a.pack, nil, "playbooks/show-values.yml")
	a.want(t, "POST", "/api/projects/1/repositories/1/sync", "", http.StatusOK)
	e := a.refused(t, "POST", path+"/runs", body, http.StatusConflict, "task_playbook_missing")
	if e["details"].(obj)["playbook_status"] != "missing" {
		t.Errorf("refusal %v", e)
	}
	a.refused(t, "POST", "/api/projects/1/tasks/999/runs", body, http.StatusNotFound, "task_not_found")
}

// handTo hands a task to a new shared group with a role in project 1 and
// the given members, through the database, and returns the group.
func (a *taskAPI) handTo(t *testing.T, task int64, role string, members ...int64) int64 {
	t.Helper()
	g := addGroup(t, a.db.DB(), fmt.Sprintf("group-%d-%d", task, time.Now().UnixNano()), 1, role, members...)
	if _, err := a.db.DB().Exec(`INSERT INTO task_groups (project_id, task_id, group_id, added_by, added_at)
		VALUES (1, ?, ?, 1, '2026-12-07T00:00:00Z')`, task, g); err != nil {
		t.Fatal(err)
	}
	return g
}

// Acceptance: a viewer may not run a task kept for operators, may run
// one handed to their group, may cancel their own run, and gets forbidden
// on another person's.
func TestCancelOwnRun(t *testing.T) {
	a := newTaskAPI(t, waitPlaybook)
	release := filepath.Join(t.TempDir(), "release")
	t.Cleanup(func() { os.WriteFile(release, nil, 0o644) })
	tid := id(a.want(t, "POST", "/api/projects/1/tasks", `{"repository_id": 1, "playbook": "playbooks/wait.yml", "name": "Wait",
		"changes_servers": false, "fields": [{"variable": "release", "label": "Release", "kind": "text", "required": true}]}`, http.StatusCreated)["id"])
	db := a.db.DB()
	viewer, other := addUser(t, db, "viewer"), addUser(t, db, "other")
	giveRole(t, db, 1, viewer, "viewer")
	giveRole(t, db, 1, other, "viewer")
	body := fmt.Sprintf(`{"values": {"release": %q}, "server_ids": [1]}`, release)
	path := fmt.Sprintf("/api/projects/1/tasks/%d", tid)

	a.as.id.Store(viewer)
	if got := a.want(t, "GET", path, "", http.StatusOK); got["may_run"] != false {
		t.Errorf("may_run for a viewer: %v", got["may_run"])
	}
	a.refused(t, "POST", path+"/runs", body, http.StatusForbidden, "task_forbidden")
	a.handTo(t, tid, "viewer", viewer)
	if got := a.want(t, "GET", path, "", http.StatusOK); got["may_run"] != true {
		t.Errorf("may_run once handed: %v", got["may_run"])
	}
	rid := id(a.want(t, "POST", path+"/runs", body, http.StatusAccepted)["id"])

	a.as.id.Store(other)
	e := a.refused(t, "POST", fmt.Sprintf("/api/projects/1/runs/%d/cancel", rid), "", http.StatusForbidden, "forbidden")
	if e["details"].(obj)["needs"] != "operator" {
		t.Errorf("refusal %v", e)
	}
	a.as.id.Store(viewer)
	a.want(t, "POST", fmt.Sprintf("/api/projects/1/runs/%d/cancel", rid), "", http.StatusAccepted)
	if run := a.waitRun(t, rid); run["status"] != "cancelled" {
		t.Errorf("run %v", run)
	}
}

// Acceptance: recent-runs lists only the person's own runs of the
// task from the last 7 days, newest first, with a server that left the
// project and a value whose field is gone set apart.
func TestRecentRuns(t *testing.T) {
	a := newTaskAPI(t, nil)
	db := a.db.DB()
	tid := id(a.want(t, "POST", "/api/projects/1/tasks", showValuesTask, http.StatusCreated)["id"])
	path := fmt.Sprintf("/api/projects/1/tasks/%d", tid)
	second := id(a.want(t, "POST", "/api/projects/1/servers", `{"name": "second", "connection": "local"}`, http.StatusCreated)["id"])
	start := func(body string) int64 {
		t.Helper()
		rid := id(a.want(t, "POST", path+"/runs", body, http.StatusAccepted)["id"])
		a.waitRun(t, rid)
		return rid
	}
	old := start(`{"values": {"message": "old"}, "server_ids": [1]}`)
	if _, err := db.Exec(`UPDATE runs SET started_at = ? WHERE id = ?`,
		time.Now().Add(-8*24*time.Hour).UTC().Format(time.RFC3339), old); err != nil {
		t.Fatal(err)
	}
	first := start(`{"values": {"message": "first", "level": "debug"}, "server_ids": [1, 2]}`)
	latest := start(`{"values": {"message": "latest"}, "server_ids": [1], "dry_run": true}`)
	someone := addUser(t, db, "someone")
	giveRole(t, db, 1, someone, "operator")
	a.as.id.Store(someone)
	start(`{"values": {"message": "theirs"}, "server_ids": [1]}`)
	a.as.id.Store(1)

	a.want(t, "DELETE", fmt.Sprintf("/api/projects/1/servers/%d", second), "", http.StatusNoContent)
	a.want(t, "PATCH", path, `{"base_version": 1, "fields": [{"variable": "message", "label": "Message", "kind": "text", "required": true},
		{"variable": "lines", "label": "Lines", "kind": "number", "default": 500}]}`, http.StatusOK)

	list := a.want(t, "GET", path+"/recent-runs", "", http.StatusOK)["runs"].([]any)
	if len(list) != 2 {
		t.Fatalf("recent runs %v, want the two of the last 7 days", list)
	}
	l, f := list[0].(obj), list[1].(obj)
	if id(l["run_id"]) != latest || l["dry_run"] != true || jsonText(l["values"]) != `{"lines":500,"message":"latest"}` ||
		jsonText(l["dropped_values"]) != `["level"]` || jsonText(l["server_ids"]) != "[1]" {
		t.Errorf("latest %v", l)
	}
	if id(f["run_id"]) != first || jsonText(f["server_ids"]) != "[1]" ||
		jsonText(f["dropped_servers"]) != fmt.Sprintf(`[{"id":%d,"name":"second"}]`, second) {
		t.Errorf("first %v", f)
	}
}

// Acceptance: the custom run of a playbook whose only task is kept for
// groups is kept_for_groups for an operator in none of them, allowed for
// one in the group, and allowed for an admin.
func TestCustomRunGuard(t *testing.T) {
	a := newTaskAPI(t, nil)
	db := a.db.DB()
	tid := id(a.want(t, "POST", "/api/projects/1/tasks", showValuesTask, http.StatusCreated)["id"])
	operator, member := addUser(t, db, "operator"), addUser(t, db, "member")
	giveRole(t, db, 1, operator, "operator")
	giveRole(t, db, 1, member, "operator")
	body := `{"repository_id": 1, "playbook": "playbooks/show-values.yml", "server_ids": [1]}`
	a.as.id.Store(operator)
	a.waitRun(t, id(a.want(t, "POST", "/api/projects/1/runs", body, http.StatusAccepted)["id"]))

	a.handTo(t, tid, "viewer", member)
	if _, err := db.Exec(`UPDATE tasks SET run_access = 'groups' WHERE id = ?`, tid); err != nil {
		t.Fatal(err)
	}
	a.refused(t, "POST", "/api/projects/1/runs", body, http.StatusForbidden, "kept_for_groups")
	a.as.id.Store(member)
	a.waitRun(t, id(a.want(t, "POST", "/api/projects/1/runs", body, http.StatusAccepted)["id"]))
	a.as.id.Store(1)
	a.waitRun(t, id(a.want(t, "POST", "/api/projects/1/runs", body, http.StatusAccepted)["id"]))
	a.as.id.Store(operator)
	a.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/archive", tid), "", http.StatusForbidden)
	a.as.id.Store(1)
	a.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/archive", tid), "", http.StatusOK)
	a.as.id.Store(operator)
	a.waitRun(t, id(a.want(t, "POST", "/api/projects/1/runs", body, http.StatusAccepted)["id"]))
}
