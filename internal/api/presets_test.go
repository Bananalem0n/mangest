package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

const presetTask = `{"repository_id": 1, "playbook": "playbooks/show-values.yml", "name": "Show values", "changes_servers": false,
	"fields": [
	{"variable": "message", "label": "Message", "kind": "text", "required": true},
	{"variable": "lines", "label": "Lines", "kind": "number", "default": 500},
	{"variable": "api_token", "label": "API token", "kind": "credential", "credential_kind": "secret"}]}`

// presetView is a preset answer without its id and updated_at, which a
// test cannot know in advance.
func presetView(t *testing.T, p obj) string {
	t.Helper()
	if p["updated_at"] == nil || p["updated_at"] == "" || p["id"] == nil {
		t.Errorf("preset %v has no id or updated_at", p)
	}
	view := obj{}
	for k, v := range p {
		if k != "id" && k != "updated_at" {
			view[k] = v
		}
	}
	return jsonText(view)
}

func (a *taskAPI) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := a.db.DB().QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Acceptance: a preset is a person's own named filling of one
// task's run form. Nobody else sees or changes it, an owner included; it
// refuses what a run would refuse to store, starts nothing, writes nothing
// to the trail, and sets apart a server or field that went away.
func TestPresets(t *testing.T) {
	a := newTaskAPI(t, nil)
	db := a.db.DB()
	tid := id(a.want(t, "POST", "/api/projects/1/tasks", presetTask, http.StatusCreated)["id"])
	second := id(a.want(t, "POST", "/api/projects/1/servers", `{"name": "second", "connection": "local"}`, http.StatusCreated)["id"])
	a.want(t, "POST", "/api/projects", `{"name": "Two"}`, http.StatusCreated)
	foreign := id(a.want(t, "POST", "/api/projects/2/servers", `{"name": "foreign", "connection": "local"}`, http.StatusCreated)["id"])
	viewer, other, nobody := addUser(t, db, "viewer"), addUser(t, db, "other"), addUser(t, db, "nobody")
	giveRole(t, db, 1, viewer, "viewer")
	giveRole(t, db, 1, other, "viewer")
	path := fmt.Sprintf("/api/projects/1/tasks/%d/presets", tid)
	runsBefore := a.count(t, `SELECT count(*) FROM runs`)
	stored := func() int { return a.count(t, `SELECT count(*) FROM task_presets`) }
	list := func(want ...string) {
		t.Helper()
		got := a.want(t, "GET", path, "", http.StatusOK)["presets"].([]any)
		names := []string{}
		for _, p := range got {
			names = append(names, p.(obj)["name"].(string))
		}
		if strings.Join(names, "|") != strings.Join(want, "|") {
			t.Errorf("presets %q, want %q", names, want)
		}
	}

	// A viewer saves one; the name is trimmed and the options default.
	a.as.id.Store(viewer)
	list()
	web := a.want(t, "POST", path, fmt.Sprintf(`{"name": "  Web tier  ", "server_ids": [1, %d],
		"values": {"message": "hi", "lines": 500}, "dry_run": true}`, second), http.StatusCreated)
	pid := id(web["id"])
	want := fmt.Sprintf(`{"dropped_servers":[],"dropped_values":[],"dry_run":true,"name":"Web tier","server_ids":[1,%d],"show_diff":false,"values":{"lines":500,"message":"hi"}}`, second)
	if got := presetView(t, web); got != want {
		t.Errorf("POST answered %s, want %s", got, want)
	}
	a.want(t, "POST", path, `{"name": "alpha", "server_ids": [], "values": {}}`, http.StatusCreated)
	list("alpha", "Web tier")

	// Refusals save nothing.
	for _, c := range []struct {
		body, code, field string
	}{
		{`{"name": "web TIER", "server_ids": [], "values": {}}`, "preset_name_taken", ""},
		{`{"name": "x", "server_ids": [], "values": {"api_token": 1}}`, "validation_error", "values"},
		{`{"name": "x", "server_ids": [], "values": {"nope": 1}}`, "validation_error", "values"},
		{`{"name": "x", "server_ids": [], "values": {"message": {"a": 1}}}`, "validation_error", "values"},
		{`{"name": "x", "server_ids": [], "values": {"message": "` + strings.Repeat("a", 17<<10) + `"}}`, "validation_error", "values"},
		{`{"name": "x", "server_ids": [], "values": []}`, "validation_error", "values"},
		{`{"name": "x", "server_ids": []}`, "validation_error", "values"},
		{`{"name": "x", "values": {}}`, "validation_error", "server_ids"},
		{`{"name": "x", "server_ids": [1, 1], "values": {}}`, "validation_error", "server_ids"},
		{`{"name": "x", "server_ids": [0], "values": {}}`, "validation_error", "server_ids"},
		{`{"server_ids": [], "values": {}}`, "validation_error", "name"},
		{`{"name": "   ", "server_ids": [], "values": {}}`, "validation_error", "name"},
		{`{"name": "` + strings.Repeat("n", 61) + `", "server_ids": [], "values": {}}`, "validation_error", "name"},
		{`{"name": "two\nlines", "server_ids": [], "values": {}}`, "validation_error", "name"},
		{`{"name": "x", "server_ids": [], "values": {}, "confirm_protected": true}`, "validation_error", "confirm_protected"},
		{`{"name": "x", "server_ids": [], "values": {}, "use_last_commit": true}`, "validation_error", "use_last_commit"},
		{fmt.Sprintf(`{"name": "x", "server_ids": [1, %d], "values": {}}`, foreign), "server_not_found", ""},
		{`{"name": "x", "server_ids": [999], "values": {}}`, "server_not_found", ""},
	} {
		status := http.StatusUnprocessableEntity
		switch c.code {
		case "preset_name_taken":
			status = http.StatusConflict
		case "server_not_found":
			status = http.StatusNotFound
		}
		e := a.refused(t, "POST", path, c.body, status, c.code)
		if c.field != "" && e["details"].(obj)["field"] != c.field {
			t.Errorf("%s: details %v, want field %s", c.body, e["details"], c.field)
		}
	}
	if n := stored(); n != 2 {
		t.Errorf("%d presets stored after refusals, want 2", n)
	}
	list("alpha", "Web tier")

	// Replace: everything at once; the preset's own name in another case
	// is no clash, another preset's is.
	got := a.want(t, "PUT", fmt.Sprintf("%s/%d", path, pid), `{"name": "WEB tier", "server_ids": [1], "values": {"lines": 20}, "show_diff": true}`, http.StatusOK)
	want = `{"dropped_servers":[],"dropped_values":[],"dry_run":false,"name":"WEB tier","server_ids":[1],"show_diff":true,"values":{"lines":20}}`
	if v := presetView(t, got); v != want || id(got["id"]) != pid {
		t.Errorf("PUT answered %v, want %s", got, want)
	}
	a.refused(t, "PUT", fmt.Sprintf("%s/%d", path, pid), `{"name": "ALPHA", "server_ids": [], "values": {}}`, http.StatusConflict, "preset_name_taken")
	a.refused(t, "PUT", fmt.Sprintf("%s/%d", path, pid), `{"name": "x", "server_ids": [], "values": {}, "confirm_protected": true}`, http.StatusUnprocessableEntity, "validation_error")

	// Nobody else sees or changes them, an owner included, and never learns
	// that they exist.
	body := `{"name": "mine now", "server_ids": [], "values": {}}`
	for _, who := range []int64{other, 1} {
		a.as.id.Store(who)
		list()
		a.refused(t, "PUT", fmt.Sprintf("%s/%d", path, pid), body, http.StatusNotFound, "preset_not_found")
		a.refused(t, "DELETE", fmt.Sprintf("%s/%d", path, pid), "", http.StatusNotFound, "preset_not_found")
	}
	a.as.id.Store(1)
	two := id(a.want(t, "POST", "/api/projects/1/tasks",
		`{"repository_id": 1, "playbook": "playbooks/show-values.yml", "slug": "other", "name": "Other"}`, http.StatusCreated)["id"])
	a.refused(t, "GET", fmt.Sprintf("/api/projects/2/tasks/%d/presets", tid), "", http.StatusNotFound, "task_not_found")
	a.as.id.Store(viewer)
	a.refused(t, "PUT", fmt.Sprintf("/api/projects/1/tasks/%d/presets/%d", two, pid), body, http.StatusNotFound, "preset_not_found")
	a.refused(t, "DELETE", fmt.Sprintf("/api/projects/1/tasks/%d/presets/%d", two, pid), "", http.StatusNotFound, "preset_not_found")
	a.refused(t, "PUT", fmt.Sprintf("%s/999", path), body, http.StatusNotFound, "preset_not_found")
	a.refused(t, "PUT", fmt.Sprintf("%s/abc", path), body, http.StatusNotFound, "preset_not_found")
	a.as.id.Store(nobody)
	a.refused(t, "GET", path, "", http.StatusNotFound, "project_not_found")
	a.refused(t, "POST", path, "{", http.StatusNotFound, "project_not_found")
	a.as.id.Store(viewer)
	list("alpha", "WEB tier")

	// Saving, replacing and deleting write nothing to the trail.
	trail := a.count(t, `SELECT count(*) FROM audit_events`)
	tmp := id(a.want(t, "POST", path, body, http.StatusCreated)["id"])
	a.want(t, "PUT", fmt.Sprintf("%s/%d", path, tmp), `{"name": "renamed", "server_ids": [1], "values": {}}`, http.StatusOK)
	a.want(t, "DELETE", fmt.Sprintf("%s/%d", path, tmp), "", http.StatusNoContent)
	a.refused(t, "DELETE", fmt.Sprintf("%s/%d", path, tmp), "", http.StatusNotFound, "preset_not_found")
	if n := a.count(t, `SELECT count(*) FROM audit_events`); n != trail {
		t.Errorf("presets wrote %d trail rows", n-trail)
	}

	// At most 20 per person and task; another person has their own 20.
	for i := 0; i < 18; i++ {
		a.want(t, "POST", path, fmt.Sprintf(`{"name": "p%02d", "server_ids": [], "values": {}}`, i), http.StatusCreated)
	}
	e := a.refused(t, "POST", path, `{"name": "one too many", "server_ids": [], "values": {}}`, http.StatusUnprocessableEntity, "validation_error")
	if e["details"].(obj)["field"] != "presets" || !strings.Contains(e["message"].(string), "20") {
		t.Errorf("21st preset refused with %v", e)
	}
	a.as.id.Store(other)
	a.want(t, "POST", path, `{"name": "one too many", "server_ids": [], "values": {}}`, http.StatusCreated)

	// A deleted server and a removed field are set apart, not forgotten.
	a.as.id.Store(viewer)
	a.want(t, "PUT", fmt.Sprintf("%s/%d", path, pid), fmt.Sprintf(`{"name": "Web tier", "server_ids": [%d, 1],
		"values": {"message": "hi", "lines": 20}}`, second), http.StatusOK)
	a.as.id.Store(1)
	a.want(t, "DELETE", fmt.Sprintf("/api/projects/1/servers/%d", second), "", http.StatusNoContent)
	fields := func(version int, lines bool) {
		t.Helper()
		f := `{"variable": "message", "label": "Message", "kind": "text", "required": true}`
		if lines {
			f += `, {"variable": "lines", "label": "Lines", "kind": "number", "default": 500}`
		}
		a.want(t, "PATCH", fmt.Sprintf("/api/projects/1/tasks/%d", tid), fmt.Sprintf(`{"base_version": %d, "fields": [%s]}`, version, f), http.StatusOK)
	}
	fields(1, false)
	a.as.id.Store(viewer)
	find := func() obj {
		t.Helper()
		for _, p := range a.want(t, "GET", path, "", http.StatusOK)["presets"].([]any) {
			if id(p.(obj)["id"]) == pid {
				return p.(obj)
			}
		}
		t.Fatalf("preset %d is gone", pid)
		return nil
	}
	want = fmt.Sprintf(`{"dropped_servers":[{"id":%d,"name":"second"}],"dropped_values":["lines"],"dry_run":false,"name":"Web tier","server_ids":[1],"show_diff":false,"values":{"message":"hi"}}`, second)
	if got := presetView(t, find()); got != want {
		t.Errorf("after the server and field went: %s, want %s", got, want)
	}
	a.as.id.Store(1)
	fields(2, true)
	a.as.id.Store(viewer)
	want = fmt.Sprintf(`{"dropped_servers":[{"id":%d,"name":"second"}],"dropped_values":[],"dry_run":false,"name":"Web tier","server_ids":[1],"show_diff":false,"values":{"lines":20,"message":"hi"}}`, second)
	if got := presetView(t, find()); got != want {
		t.Errorf("after the field came back: %s, want %s", got, want)
	}

	// An archived task is task_not_found; its presets come back with it.
	a.as.id.Store(1)
	a.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/archive", tid), "", http.StatusOK)
	a.as.id.Store(viewer)
	a.refused(t, "GET", path, "", http.StatusNotFound, "task_not_found")
	a.refused(t, "POST", path, body, http.StatusNotFound, "task_not_found")
	a.refused(t, "DELETE", fmt.Sprintf("%s/%d", path, pid), "", http.StatusNotFound, "task_not_found")
	a.as.id.Store(1)
	a.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/unarchive", tid), "", http.StatusOK)
	a.as.id.Store(viewer)
	find()

	if n := a.count(t, `SELECT count(*) FROM runs`); n != runsBefore {
		t.Errorf("presets started %d runs", n-runsBefore)
	}
	if n := a.count(t, `SELECT count(*) FROM task_presets WHERE run_values LIKE '%api_token%'`); n != 0 {
		t.Errorf("%d presets store a credential field", n)
	}
}
