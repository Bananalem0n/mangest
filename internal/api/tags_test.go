package api

import (
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"testing"
)

// tagsOf is the tags a PUT answered or a list entry carries, as "key: value".
func tagsText(t *testing.T, v any) string {
	t.Helper()
	var parts []string
	for _, x := range v.([]any) {
		m := x.(obj)
		if m["value"] == "" {
			parts = append(parts, m["key"].(string))
		} else {
			parts = append(parts, m["key"].(string)+": "+m["value"].(string))
		}
	}
	return strings.Join(parts, ", ")
}

func names(list []any, key string) string {
	var out []string
	for _, x := range list {
		out = append(out, fmt.Sprint(x.(obj)[key]))
	}
	return strings.Join(out, ",")
}

// Tags on a server, a repository and a task: set, listed, filtered, refused
// when they break a rule, checked against the project, and recorded.
func TestTagsOnThings(t *testing.T) {
	a := newTaskAPI(t, nil)
	a.want(t, "POST", "/api/projects/1/servers", `{"name": "db-box", "connection": "local", "groups": ["db"]}`, http.StatusCreated)
	task := id(a.want(t, "POST", "/api/projects/1/tasks", showValuesTask, http.StatusCreated)["id"])

	got := a.want(t, "PUT", "/api/projects/1/servers/1/tags", `{"tags": [{"key": "tier", "value": "1"}, {"key": "team", "value": "web"}, {"key": "canary", "value": ""}]}`, http.StatusOK)
	if s := tagsText(t, got["tags"]); s != "canary, team: web, tier: 1" {
		t.Errorf("server tags, sorted by key: %s", s)
	}
	a.want(t, "PUT", "/api/projects/1/servers/2/tags", `{"tags": [{"key": "team", "value": "data"}]}`, http.StatusOK)
	a.want(t, "PUT", "/api/projects/1/repositories/1/tags", `{"tags": [{"key": "shared", "value": "yes"}]}`, http.StatusOK)
	a.want(t, "PUT", fmt.Sprintf("/api/projects/1/tasks/%d/tags", task), `{"tags": [{"key": "team", "value": "web"}]}`, http.StatusOK)

	// The list filters, on both paths for servers.
	for path, want := range map[string]string{
		"/api/projects/1/servers?tag=team":            "this-machine,db-box",
		"/api/projects/1/servers?tag=team:web":        "this-machine",
		"/api/servers?tag=team:data":                  "db-box",
		"/api/projects/1/servers?tag=canary:":         "this-machine",
		"/api/projects/1/servers?tag=nobody":          "",
		"/api/projects/1/repositories?tag=shared:yes": "pack",
		"/api/projects/1/tasks?tag=team:web":          "Show values",
	} {
		body := a.want(t, "GET", path, "", http.StatusOK)
		var list []any
		for _, k := range []string{"servers", "repositories", "tasks"} {
			if v, ok := body[k]; ok {
				list = v.([]any)
			}
		}
		if got := names(list, "name"); got != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
	all := a.want(t, "GET", "/api/projects/1/tags", "", http.StatusOK)["tags"].([]any)
	if len(all) != 6 {
		t.Errorf("GET …/tags: %d entries: %v", len(all), all)
	}
	srv := a.want(t, "GET", "/api/projects/1/tags?kind=server", "", http.StatusOK)["tags"].([]any)
	if len(srv) != 4 || srv[0].(obj)["kind"] != "server" || srv[0].(obj)["playbook"] != "" {
		t.Errorf("GET …/tags?kind=server: %v", srv)
	}

	// Refusals change nothing.
	a.refused(t, "PUT", "/api/projects/1/servers/1/tags", `{"tags": [{"key": "mangest", "value": "x"}]}`, http.StatusUnprocessableEntity, "validation_error")
	a.refused(t, "PUT", "/api/projects/1/servers/1/tags", `{"tags": [{"key": "Team", "value": "x"}]}`, http.StatusUnprocessableEntity, "validation_error")
	a.refused(t, "PUT", "/api/projects/1/servers/1/tags", `{"tags": [{"key": "a", "value": ""}, {"key": "a", "value": "b"}]}`, http.StatusUnprocessableEntity, "validation_error")
	a.refused(t, "PUT", "/api/projects/1/servers/1/tags", `{}`, http.StatusUnprocessableEntity, "validation_error")
	a.refused(t, "PUT", "/api/projects/1/servers/1/tags", `{"tags": [], "extra": 1}`, http.StatusUnprocessableEntity, "validation_error")
	a.refused(t, "GET", "/api/projects/1/servers?tag=Bad", "", http.StatusUnprocessableEntity, "validation_error")
	a.refused(t, "GET", "/api/projects/1/tags?kind=people", "", http.StatusUnprocessableEntity, "validation_error")
	a.refused(t, "PUT", "/api/projects/1/servers/99/tags", `{"tags": []}`, http.StatusNotFound, "server_not_found")
	if s := tagsText(t, a.want(t, "PUT", "/api/projects/1/servers/1/tags", `{"tags": [{"key": "canary", "value": ""}, {"key": "team", "value": "web"}, {"key": "tier", "value": "1"}]}`, http.StatusOK)["tags"]); s != "canary, team: web, tier: 1" {
		t.Errorf("after the refusals: %s", s)
	}

	// The trail records one event per change that changed something.
	var n int
	if err := a.db.DB().QueryRow(`SELECT count(*) FROM audit_events WHERE action = 'tags.changed'`).Scan(&n); err != nil || n != 4 {
		t.Errorf("tags.changed events: %d %v", n, err)
	}
	// A task's tags make no version.
	if v := a.want(t, "GET", fmt.Sprintf("/api/projects/1/tasks/%d", task), "", http.StatusOK)["version"]; v != float64(1) {
		t.Errorf("task version after tagging: %v", v)
	}
	// Deleting a server takes its tags.
	a.want(t, "DELETE", "/api/projects/1/servers/2", "", http.StatusNoContent)
	if srv := a.want(t, "GET", "/api/projects/1/tags?kind=server", "", http.StatusOK)["tags"].([]any); len(srv) != 3 {
		t.Errorf("after deleting db-box: %v", srv)
	}
}

// Only an admin tags; a viewer reads.
func TestTagsNeedAnAdmin(t *testing.T) {
	a := newTaskAPI(t, nil)
	op := addUser(t, a.db.DB(), "op")
	giveRole(t, a.db.DB(), 1, op, "operator")
	a.as.id.Store(op)
	a.refused(t, "PUT", "/api/projects/1/servers/1/tags", `{"tags": []}`, http.StatusForbidden, "forbidden")
	a.refused(t, "PUT", "/api/projects/1/repositories/1/playbook-notes", `{"playbook": "playbooks/show-values.yml", "description": "x", "tags": []}`, http.StatusForbidden, "forbidden")
	a.want(t, "GET", "/api/projects/1/tags", "", http.StatusOK)
	a.want(t, "GET", "/api/projects/1/repositories/1/playbook-notes", "", http.StatusOK)
}

// A note on a playbook: written, read, emptied, refused for a path the
// scan does not have; the repository is not written to.
func TestPlaybookNotes(t *testing.T) {
	a := newTaskAPI(t, nil)
	n := a.want(t, "PUT", "/api/projects/1/repositories/1/playbook-notes",
		`{"playbook": "playbooks/web-only.yml", "description": "Only the web servers.\nSafe any time.", "tags": [{"key": "risk", "value": "low"}]}`, http.StatusOK)
	if n["description"] != "Only the web servers.\nSafe any time." || tagsText(t, n["tags"]) != "risk: low" || n["updated_by"] != "admin" || n["updated_at"] == nil {
		t.Errorf("note: %v", n)
	}
	a.want(t, "PUT", "/api/projects/1/repositories/1/playbook-notes", `{"playbook": "playbooks/show-values.yml", "description": "", "tags": [{"key": "status", "value": "draft"}]}`, http.StatusOK)
	list := a.want(t, "GET", "/api/projects/1/repositories/1/playbook-notes", "", http.StatusOK)["playbook_notes"].([]any)
	if names(list, "playbook") != "playbooks/show-values.yml,playbooks/web-only.yml" {
		t.Errorf("notes: %v", list)
	}
	if tg := a.want(t, "GET", "/api/projects/1/tags?kind=playbook", "", http.StatusOK)["tags"].([]any); len(tg) != 2 || tg[0].(obj)["playbook"] != "playbooks/show-values.yml" || tg[0].(obj)["id"] != float64(1) {
		t.Errorf("playbook tags: %v", tg)
	}
	a.want(t, "PUT", "/api/projects/1/repositories/1/playbook-notes", `{"playbook": "playbooks/web-only.yml", "description": "", "tags": []}`, http.StatusOK)
	if list := a.want(t, "GET", "/api/projects/1/repositories/1/playbook-notes", "", http.StatusOK)["playbook_notes"].([]any); len(list) != 1 {
		t.Errorf("an emptied note is still listed: %v", list)
	}
	a.refused(t, "PUT", "/api/projects/1/repositories/1/playbook-notes", `{"playbook": "playbooks/nope.yml", "description": "x", "tags": []}`, http.StatusUnprocessableEntity, "playbook_not_found")
	a.refused(t, "PUT", "/api/projects/1/repositories/1/playbook-notes", `{"playbook": "../x.yml", "description": "x", "tags": []}`, http.StatusUnprocessableEntity, "playbook_not_found")
	a.refused(t, "PUT", "/api/projects/1/repositories/1/playbook-notes", `{"playbook": "playbooks/web-only.yml", "tags": []}`, http.StatusUnprocessableEntity, "validation_error")
	a.refused(t, "PUT", "/api/projects/1/repositories/1/playbook-notes", `{"playbook": "playbooks/web-only.yml", "description": "a\tb", "tags": []}`, http.StatusUnprocessableEntity, "validation_error")
	out, err := exec.Command("git", "-C", a.pack, "status", "--porcelain").CombinedOutput()
	if err != nil || len(out) != 0 {
		t.Errorf("the repository changed: %s %v", out, err)
	}
}
