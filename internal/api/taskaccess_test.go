package api

import (
	"fmt"
	"net/http"
	"testing"
)

// Acceptance: a task kept for a group may be run by a viewer in the
// group, not by an operator outside it, and by an admin. A group with no
// role in the project, and another project's own group, are
// group_not_in_project. Taking the group out of the project takes the task
// from it. The change is recorded and makes no version.
func TestTaskAccessByGroup(t *testing.T) {
	a := newTaskAPI(t, nil)
	db := a.db.DB()
	tid := id(a.want(t, "POST", "/api/projects/1/tasks", showValuesTask, http.StatusCreated)["id"])
	path := fmt.Sprintf("/api/projects/1/tasks/%d", tid)
	viewer, operator, admin := addUser(t, db, "viewer"), addUser(t, db, "operator"), addUser(t, db, "admin2")
	giveRole(t, db, 1, operator, "operator")
	giveRole(t, db, 1, admin, "admin")
	group := addGroup(t, db, "support", 1, "viewer", viewer)
	outside := insertGroup(t, db, "outside", 0)
	a.want(t, "POST", "/api/projects", `{"name": "Two"}`, http.StatusCreated)
	foreign := insertGroup(t, db, "foreign-own", 2)
	if _, err := db.Exec(`INSERT INTO project_groups (project_id, group_id, role, added_by, added_at)
		VALUES (2, ?, 'viewer', 1, '2026-12-07T00:00:00Z')`, foreign); err != nil {
		t.Fatal(err)
	}

	for _, g := range []int64{outside, foreign} {
		e := a.refused(t, "PUT", path+"/access", fmt.Sprintf(`{"run_access": "groups", "group_ids": [%d]}`, g),
			http.StatusUnprocessableEntity, "group_not_in_project")
		if jsonText(e["details"].(obj)["group_ids"]) != fmt.Sprintf("[%d]", g) {
			t.Errorf("refusal %v", e)
		}
	}
	a.refused(t, "PUT", path+"/access", `{"run_access": "everyone", "group_ids": []}`, http.StatusUnprocessableEntity, "validation_error")
	a.refused(t, "PUT", path+"/access", `{"run_access": "groups"}`, http.StatusUnprocessableEntity, "validation_error")
	got := a.want(t, "PUT", path+"/access", fmt.Sprintf(`{"run_access": "groups", "group_ids": [%d]}`, group), http.StatusOK)
	if got["run_access"] != "groups" || jsonText(got["groups"]) != fmt.Sprintf(`[{"id":%d,"name":"support"}]`, group) || got["version"] != 1.0 {
		t.Errorf("task %v", got)
	}
	if n := len(a.want(t, "GET", path+"/versions", "", http.StatusOK)["versions"].([]any)); n != 1 {
		t.Errorf("handing the task over made a version: %d versions", n)
	}
	var changes string
	if err := db.QueryRow(`SELECT changes_json FROM audit_events WHERE action = 'task.access_changed'`).Scan(&changes); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf(`{"groups":[[],[%d]],"run_access":["operators","groups"]}`, group); changes != want {
		t.Errorf("event changes %s, want %s", changes, want)
	}

	body := `{"values": {"message": "x"}, "server_ids": [1]}`
	a.as.id.Store(viewer)
	if got := a.want(t, "GET", path, "", http.StatusOK); got["may_run"] != true {
		t.Errorf("may_run for the group's viewer: %v", got["may_run"])
	}
	a.waitRun(t, id(a.want(t, "POST", path+"/runs", body, http.StatusAccepted)["id"]))
	a.as.id.Store(operator)
	if got := a.want(t, "GET", path, "", http.StatusOK); got["may_run"] != false {
		t.Errorf("may_run for an operator outside the group: %v", got["may_run"])
	}
	a.refused(t, "POST", path+"/runs", body, http.StatusForbidden, "task_forbidden")
	a.as.id.Store(admin)
	a.waitRun(t, id(a.want(t, "POST", path+"/runs", body, http.StatusAccepted)["id"]))

	// The group leaves the project: the viewer loses the project and the
	// task with it, and the task is handed to no one.
	a.as.id.Store(1)
	a.want(t, "DELETE", fmt.Sprintf("/api/projects/1/groups/%d", group), "", http.StatusNoContent)
	if got := a.want(t, "GET", path, "", http.StatusOK); jsonText(got["groups"]) != "[]" {
		t.Errorf("groups after the group left: %v", got["groups"])
	}
	giveRole(t, db, 1, viewer, "viewer")
	a.as.id.Store(viewer)
	a.refused(t, "POST", path+"/runs", body, http.StatusForbidden, "task_forbidden")
}

// Acceptance: may_run in the task object gives the same answer as the
// run's own check, for every role and both kinds of run_access.
func TestMayRunMatchesTheRunCheck(t *testing.T) {
	a := newTaskAPI(t, nil)
	db := a.db.DB()
	tid := id(a.want(t, "POST", "/api/projects/1/tasks", showValuesTask, http.StatusCreated)["id"])
	path := fmt.Sprintf("/api/projects/1/tasks/%d", tid)
	people := map[string]int64{"owner": 1}
	for _, role := range []string{"viewer", "operator", "admin"} {
		people[role] = addUser(t, db, role)
		giveRole(t, db, 1, people[role], role)
	}
	people["viewer in group"] = addUser(t, db, "grouped")
	group := addGroup(t, db, "grouped", 1, "viewer", people["viewer in group"])
	body := `{"values": {"message": "x"}, "server_ids": [1]}`
	for _, access := range []string{"operators", "groups"} {
		a.as.id.Store(1)
		a.want(t, "PUT", path+"/access", fmt.Sprintf(`{"run_access": %q, "group_ids": [%d]}`, access, group), http.StatusOK)
		for name, who := range people {
			a.as.id.Store(who)
			may := a.want(t, "GET", path, "", http.StatusOK)["may_run"] == true
			r := call(t, a.ts, "POST", path+"/runs", body)
			if ran := r.status == http.StatusAccepted; ran != may {
				t.Errorf("%s, run_access %s: may_run %v, but the run answered %d %s", name, access, may, r.status, r.body)
			}
			a.waitAll(t)
		}
	}
}
