package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"

	"mangest/internal/tasks"
)

// Acceptance: connecting a repository makes a plain task for each
// playbook that runs plays, named after its first play or, when that has
// no usable name, after its file; an import-only playbook gets none; the
// tasks are mangest's. An archived one is not made again; a new playbook
// gets one at the next sync; with auto_tasks off nothing is made, and
// turning it on makes them. A task file for a playbook archives its
// untouched auto task, and an edited one stays.
func TestAutoTasks(t *testing.T) {
	a := newTaskAPI(t, nil)
	src := copyRepo(t, filepath.Join("..", "..", "examples", "sample-repo-3"), map[string]string{
		"site.yml":                    "- import_playbook: playbooks/show-values.yml\n",
		"playbooks/templated.yml":     "- name: \"Deploy {{ release }}\"\n  hosts: all\n  tasks: []\n",
		"playbooks/patch_servers.yml": "- hosts: all\n  tasks: []\n",
	})
	b, _ := json.Marshal(map[string]string{"name": "auto", "url": src})
	repo := a.want(t, "POST", "/api/projects/1/repositories", string(b), http.StatusCreated)
	if repo["auto_tasks"] != true {
		t.Fatalf("a new repository has auto_tasks %v", repo["auto_tasks"])
	}
	rid := id(repo["id"])
	list := func() map[string]obj {
		out := map[string]obj{}
		for _, x := range a.want(t, "GET", fmt.Sprintf("/api/projects/1/tasks?archived=true&repository_id=%d", rid), "", http.StatusOK)["tasks"].([]any) {
			out[x.(obj)["playbook"].(string)] = x.(obj)
		}
		return out
	}
	got := list()
	want := map[string]string{
		"playbooks/by-variable.yml":   "Check the servers a variable names",
		"playbooks/show-greeting.yml": "Show the greeting each server gets",
		"playbooks/show-values.yml":   "Write the values each server was given",
		"playbooks/web-only.yml":      "Check the web servers, apart from the canaries",
		"playbooks/templated.yml":     "Templated",
		"playbooks/patch_servers.yml": "Patch servers",
	}
	if len(got) != len(want) {
		t.Fatalf("tasks made for %d playbooks, want %d: %v", len(got), len(want), got)
	}
	for p, name := range want {
		x := got[p]
		if x == nil || x["name"] != name || x["origin"] != "app" || x["created_by_user_id"] != nil || x["changes_servers"] != true || x["version"] != 1.0 {
			t.Errorf("%s: %v, want a plain task named %q", p, x, name)
		}
	}
	tid := id(got["playbooks/show-greeting.yml"]["id"])
	v := a.want(t, "GET", fmt.Sprintf("/api/projects/1/tasks/%d/versions", tid), "", http.StatusOK)["versions"].([]any)[0].(obj)
	if v["note"] != tasks.AutoNote || v["saved_by"] != "mangest" {
		t.Errorf("version 1 of an auto task: %v", v)
	}

	// An archived task is not made again; a new playbook gets one at the next sync.
	a.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/archive", tid), "", http.StatusOK)
	commitTo(t, src, map[string]string{"playbooks/new-one.yml": "- name: A new one\n  hosts: all\n  tasks: []\n"})
	sync := a.want(t, "POST", fmt.Sprintf("/api/projects/1/repositories/%d/sync", rid), "", http.StatusOK)
	if jsonText(sync["tasks_made"]) != `["a-new-one"]` {
		t.Errorf("sync made %v, want only the new playbook's task", sync["tasks_made"])
	}

	// Off: nothing is made. On again: the waiting playbook gets its task.
	off := a.want(t, "PATCH", fmt.Sprintf("/api/projects/1/repositories/%d", rid), `{"auto_tasks": false}`, http.StatusOK)
	if off["auto_tasks"] != false || jsonText(off["tasks_made"]) != `[]` {
		t.Errorf("switched off: %v", off)
	}
	commitTo(t, src, map[string]string{"playbooks/later.yml": "- name: Later\n  hosts: all\n  tasks: []\n"})
	if s := a.want(t, "POST", fmt.Sprintf("/api/projects/1/repositories/%d/sync", rid), "", http.StatusOK); jsonText(s["tasks_made"]) != `[]` {
		t.Errorf("sync with auto_tasks off made %v", s["tasks_made"])
	}
	on := a.want(t, "PATCH", fmt.Sprintf("/api/projects/1/repositories/%d", rid), `{"auto_tasks": true}`, http.StatusOK)
	if jsonText(on["tasks_made"]) != `["later"]` {
		t.Errorf("switched on made %v", on["tasks_made"])
	}

	// A task file for show-values archives its untouched auto task; an edited
	// auto task (web-only) stays beside the file's.
	web := id(got["playbooks/web-only.yml"]["id"])
	a.want(t, "PATCH", fmt.Sprintf("/api/projects/1/tasks/%d", web), `{"base_version": 1, "summary": "Edited."}`, http.StatusOK)
	commitTo(t, src, map[string]string{".mangest/tasks/web-check.yml": "name: Web check\nplaybook: playbooks/web-only.yml\n"})
	a.want(t, "POST", fmt.Sprintf("/api/projects/1/repositories/%d/sync", rid), "", http.StatusOK)
	a.want(t, "PATCH", fmt.Sprintf("/api/projects/1/repositories/%d", rid), `{"task_files": true}`, http.StatusOK)
	after := map[string][]obj{}
	for _, x := range a.want(t, "GET", fmt.Sprintf("/api/projects/1/tasks?archived=true&repository_id=%d", rid), "", http.StatusOK)["tasks"].([]any) {
		p := x.(obj)["playbook"].(string)
		after[p] = append(after[p], x.(obj))
	}
	values := after["playbooks/show-values.yml"]
	archivedAuto, file := false, false
	for _, x := range values {
		if x["origin"] == "app" && x["archived_at"] != nil {
			archivedAuto = true
		}
		if x["origin"] == "file" && x["archived_at"] == nil {
			file = true
		}
	}
	if !archivedAuto || !file {
		t.Errorf("show-values after its task file: %v", values)
	}
	live := 0
	for _, x := range after["playbooks/web-only.yml"] {
		if x["archived_at"] == nil {
			live++
		}
	}
	if live != 2 {
		t.Errorf("web-only: an edited auto task and the file's should both stay, got %d live", live)
	}

	// Connecting with auto_tasks false makes none.
	src2 := copyRepo(t, filepath.Join("..", "..", "examples", "sample-repo-3"), nil)
	b, _ = json.Marshal(map[string]any{"name": "manual", "url": src2, "auto_tasks": false})
	r2 := a.want(t, "POST", "/api/projects/1/repositories", string(b), http.StatusCreated)
	if n := len(a.want(t, "GET", fmt.Sprintf("/api/projects/1/tasks?repository_id=%v", r2["id"]), "", http.StatusOK)["tasks"].([]any)); n != 0 || r2["auto_tasks"] != false {
		t.Errorf("connected with auto_tasks false: %d tasks, %v", n, r2["auto_tasks"])
	}
	a.refused(t, "POST", "/api/projects/1/repositories", `{"name": "x", "url": "`+src2+`", "auto_tasks": null}`, http.StatusUnprocessableEntity, "validation_error")
}
