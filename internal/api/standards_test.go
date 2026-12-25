package api

import (
	"fmt"
	"net/http"
	"path/filepath"
	"testing"
)

// standardPack is a playbook that writes one file: a dry run differs until
// a real run has written it.
var standardPack = map[string]string{
	"playbooks/marker.yml": `- name: Keep a marker file
  hosts: all
  gather_facts: false
  tasks:
    - name: Write the marker
      ansible.builtin.copy:
        content: "standard\n"
        dest: "{{ path }}"
        mode: "0600"
`,
}

func (a *taskAPI) markerTask(t *testing.T, path string) int64 {
	t.Helper()
	task := a.want(t, "POST", "/api/projects/1/tasks", fmt.Sprintf(`{"repository_id": 1, "playbook": "playbooks/marker.yml", "name": "Marker file",
		"changes_servers": true, "fields": [{"variable": "path", "label": "Path", "kind": "text", "default": %q}]}`, path), http.StatusCreated)
	return id(task["id"])
}

func (a *taskAPI) person(t *testing.T, name, role string) int64 {
	t.Helper()
	uid := addUser(t, a.db.DB(), name)
	giveRole(t, a.db.DB(), 1, uid, role)
	return uid
}

// docs/api-slice-8.md, "Mark": admin only, only with pins, a boolean, and
// the task object says so; not a new version.
func TestStandardMark(t *testing.T) {
	a := newTaskAPI(t, standardPack)
	task := a.markerTask(t, filepath.Join(t.TempDir(), "marker"))
	path := fmt.Sprintf("/api/projects/1/tasks/%d/standard", task)
	viewer, operator := a.person(t, "viewer", "viewer"), a.person(t, "operator", "operator")

	for _, uid := range []int64{viewer, operator} {
		a.as.id.Store(uid)
		e := a.refused(t, "PUT", path, `{"standard": true}`, http.StatusForbidden, "forbidden")
		if d, _ := e["details"].(obj); d == nil || d["needs"] != "admin" {
			t.Errorf("details %v, want needs admin", e["details"])
		}
	}
	a.as.id.Store(1)
	a.refused(t, "PUT", path, `{"standard": true}`, http.StatusUnprocessableEntity, "standard_needs_pins")
	a.want(t, "PUT", fmt.Sprintf("/api/projects/1/tasks/%d/pins", task), `{"pins": [{"environment_id": 1, "group_name": "web"}]}`, http.StatusOK)
	for _, body := range []string{`{}`, `{"standard": "yes"}`, `{"standard": null}`} {
		e := a.refused(t, "PUT", path, body, http.StatusUnprocessableEntity, "validation_error")
		if d, _ := e["details"].(obj); d == nil || d["field"] != "standard" {
			t.Errorf("%s: details %v, want field standard", body, e["details"])
		}
	}
	got := a.want(t, "PUT", path, `{"standard": true}`, http.StatusOK)
	if got["standard"] != true || got["version"] != float64(1) {
		t.Errorf("after marking: standard %v, version %v", got["standard"], got["version"])
	}
	a.want(t, "PUT", path, `{"standard": true}`, http.StatusOK)
	a.refused(t, "PUT", "/api/projects/1/tasks/999/standard", `{"standard": true}`, http.StatusNotFound, "task_not_found")

	// Everyone in the project reads it; only an admin marked it.
	a.as.id.Store(viewer)
	if got := a.want(t, "GET", fmt.Sprintf("/api/projects/1/tasks/%d", task), "", http.StatusOK); got["standard"] != true {
		t.Errorf("the task object says standard %v", got["standard"])
	}
	g := a.want(t, "GET", "/api/projects/1/standards", "", http.StatusOK)
	list, _ := g["standards"].([]any)
	if len(list) != 1 {
		t.Fatalf("standards %v", g["standards"])
	}
	if st := list[0].(obj); st["may_run"] != false || st["task_id"] != float64(task) {
		t.Errorf("as a viewer: %v, want may_run false", st)
	}
	a.as.id.Store(operator)
	if st := a.want(t, "GET", "/api/projects/1/standards", "", http.StatusOK)["standards"].([]any)[0].(obj); st["may_run"] != true {
		t.Errorf("as an operator: may_run %v", st["may_run"])
	}

	a.as.id.Store(1)
	var events int
	if err := a.db.DB().QueryRow(`SELECT count(*) FROM audit_events WHERE action = 'task.standard_updated'`).Scan(&events); err != nil || events != 1 {
		t.Errorf("%d task.standard_updated events, want 1 (err %v)", events, err)
	}
	if got := a.want(t, "PUT", path, `{"standard": false}`, http.StatusOK); got["standard"] != false {
		t.Errorf("after unmarking: %v", got["standard"])
	}
	if g := a.want(t, "GET", "/api/projects/1/standards", "", http.StatusOK); len(g["standards"].([]any)) != 0 || len(g["cells"].([]any)) != 0 {
		t.Errorf("after unmarking: %v", g)
	}
}

// The grid through real runs of the existing run call, on this machine:
// not checked, a dry run that differs, a real run, then meets.
func TestStandardThroughRuns(t *testing.T) {
	a := newTaskAPI(t, standardPack)
	task := a.markerTask(t, filepath.Join(t.TempDir(), "marker"))
	a.want(t, "PUT", fmt.Sprintf("/api/projects/1/tasks/%d/pins", task), `{"pins": [{"environment_id": 1, "group_name": "web"}]}`, http.StatusOK)
	a.want(t, "PUT", fmt.Sprintf("/api/projects/1/tasks/%d/standard", task), `{"standard": true}`, http.StatusOK)

	cell := func() obj {
		t.Helper()
		g := a.want(t, "GET", "/api/projects/1/standards", "", http.StatusOK)
		cells, _ := g["cells"].([]any)
		if len(cells) != 1 {
			t.Fatalf("cells %v", g["cells"])
		}
		return cells[0].(obj)
	}
	if c := cell(); c["state"] != "not_checked" || c["run_id"] != nil || c["checked_at"] != nil {
		t.Fatalf("before any run: %v", c)
	}
	start := func(dry bool) int64 {
		t.Helper()
		run := a.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/runs", task),
			fmt.Sprintf(`{"values": {}, "server_ids": [1], "dry_run": %v, "show_diff": false, "confirm_protected": false, "use_last_commit": false}`, dry), http.StatusAccepted)
		a.waitRun(t, id(run["id"]))
		return id(run["id"])
	}
	check := start(true)
	if c := cell(); c["state"] != "differs" || c["changes"] != float64(1) || c["dry_run"] != true || c["run_id"] != float64(check) || c["stale"] != false {
		t.Fatalf("after a dry run: %v", c)
	}
	start(false)
	if c := cell(); c["state"] != "meets" || c["dry_run"] != false {
		t.Fatalf("after a real run: %v", c)
	}
	again := start(true)
	if c := cell(); c["state"] != "meets" || c["changes"] != float64(0) || c["run_id"] != float64(again) {
		t.Fatalf("after a second dry run: %v", c)
	}

	// A new version of the task makes the check stale; it still says meets.
	a.want(t, "PATCH", fmt.Sprintf("/api/projects/1/tasks/%d", task), `{"base_version": 1, "summary": "Keeps one file."}`, http.StatusOK)
	if c := cell(); c["state"] != "meets" || c["stale"] != true {
		t.Errorf("after a new version: %v", c)
	}
}
