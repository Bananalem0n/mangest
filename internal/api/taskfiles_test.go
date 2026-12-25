package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"mangest/internal/repos/repotest"
	"mangest/internal/tasks"
)

// taskID finds a task of project 1 by its slug, archived ones included.
func (a *taskAPI) taskID(t *testing.T, slug string) int64 {
	t.Helper()
	for _, x := range a.want(t, "GET", "/api/projects/1/tasks?archived=true", "", http.StatusOK)["tasks"].([]any) {
		if x.(obj)["slug"] == slug {
			return id(x.(obj)["id"])
		}
	}
	t.Fatalf("no task %s", slug)
	return 0
}

func head(t *testing.T, src string) string {
	t.Helper()
	out, err := repotest.Run(src, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(out)
}

// Acceptance: switching task files on adds the file tasks at version
// 1 with the commit; a changed file makes a new version at the next sync;
// a broken file sets source_error and keeps the version; a removed file
// archives its task; a slug an app task has is skipped with a reason;
// switching off archives the file tasks and reads nothing. No file in the
// repository changes.
func TestTaskFilesFollowTheRepository(t *testing.T) {
	a := newTaskAPI(t, map[string]string{".mangest/tasks/ping.yml": "name: Ping\nplaybook: playbooks/web-only.yml\n",
		".mangest/tasks/README.md": "not a task\n"})
	a.want(t, "POST", "/api/projects/1/tasks", `{"repository_id": 1, "playbook": "playbooks/web-only.yml", "name": "Ping"}`, http.StatusCreated)
	if got := a.want(t, "GET", "/api/projects/1/repositories/1", "", http.StatusOK); got["task_files"] != false {
		t.Errorf("a new repository has task files on: %v", got)
	}
	got := a.want(t, "PATCH", "/api/projects/1/repositories/1", `{"task_files": true}`, http.StatusOK)
	ch := got["task_changes"].(obj)
	if got["task_files"] != true || jsonText(ch["added"]) != `["show-values"]` || len(ch["skipped"].([]any)) != 2 {
		t.Fatalf("switched on: %v", got)
	}
	skipped := ch["skipped"].([]any)
	if s := skipped[1].(obj); s["path"] != ".mangest/tasks/ping.yml" || !strings.Contains(s["reason"].(string), "slug ping, made in mangest") {
		t.Errorf("skipped %v", skipped)
	}
	tid := a.taskID(t, "show-values")
	task := a.want(t, "GET", fmt.Sprintf("/api/projects/1/tasks/%d", tid), "", http.StatusOK)
	if task["origin"] != "file" || task["source_path"] != ".mangest/tasks/show-values.yml" || task["created_by_user_id"] != nil ||
		task["version"] != 1.0 || task["changes_servers"] != false || task["playbook_status"] != "present" {
		t.Errorf("file task %v", task)
	}
	versions := a.want(t, "GET", fmt.Sprintf("/api/projects/1/tasks/%d/versions", tid), "", http.StatusOK)["versions"].([]any)
	// Read by mangest, saved by the person whose call read it (D12).
	if v := versions[0].(obj); v["source_commit"] != head(t, a.pack) || v["saved_by"] != "admin" || v["saved_by_user_id"] != 1.0 {
		t.Errorf("version 1 %v", v)
	}

	file := strings.Replace(mustRead(t, a.pack, ".mangest/tasks/show-values.yml"), "timeout_seconds: 600", "timeout_seconds: 900", 1)
	commitTo(t, a.pack, map[string]string{".mangest/tasks/show-values.yml": file})
	sync := a.want(t, "POST", "/api/projects/1/repositories/1/sync", "", http.StatusOK)["task_changes"].(obj)
	if jsonText(sync["updated"]) != `["show-values"]` {
		t.Errorf("sync after a change: %v", sync)
	}
	versions = a.want(t, "GET", fmt.Sprintf("/api/projects/1/tasks/%d/versions", tid), "", http.StatusOK)["versions"].([]any)
	if v := versions[0].(obj); v["version"] != 2.0 || v["source_commit"] != head(t, a.pack) {
		t.Errorf("version 2 %v", v)
	}
	if sync = a.want(t, "POST", "/api/projects/1/repositories/1/sync", "", http.StatusOK)["task_changes"].(obj); jsonText(sync["updated"]) != "[]" {
		t.Errorf("a sync with nothing new updated %v", sync)
	}

	commitTo(t, a.pack, map[string]string{".mangest/tasks/show-values.yml": "name: Broken\nnmae: typo\nplaybook: playbooks/show-values.yml\n"})
	sync = a.want(t, "POST", "/api/projects/1/repositories/1/sync", "", http.StatusOK)["task_changes"].(obj)
	if u := sync["unreadable"].([]any); len(u) != 1 || !strings.Contains(u[0].(obj)["error"].(string), `Line 2: unknown key "nmae"`) {
		t.Errorf("broken file: %v", sync)
	}
	task = a.want(t, "GET", fmt.Sprintf("/api/projects/1/tasks/%d", tid), "", http.StatusOK)
	if task["version"] != 2.0 || task["timeout_seconds"] != 900.0 || !strings.Contains(task["source_error"].(string), "nmae") {
		t.Errorf("after a broken file: %v", task)
	}

	commitTo(t, a.pack, nil, ".mangest/tasks/show-values.yml")
	sync = a.want(t, "POST", "/api/projects/1/repositories/1/sync", "", http.StatusOK)["task_changes"].(obj)
	if jsonText(sync["archived"]) != `["show-values"]` {
		t.Errorf("removed file: %v", sync)
	}
	if task = a.want(t, "GET", fmt.Sprintf("/api/projects/1/tasks/%d", tid), "", http.StatusOK); task["archived_at"] == nil {
		t.Errorf("the task of a removed file is not archived: %v", task)
	}

	commitTo(t, a.pack, map[string]string{".mangest/tasks/new-one.yml": "name: New one\nplaybook: playbooks/show-greeting.yml\n"})
	off := a.want(t, "PATCH", "/api/projects/1/repositories/1", `{"task_files": false}`, http.StatusOK)
	if jsonText(off["task_changes"].(obj)["archived"]) != "[]" {
		t.Errorf("switched off: %v", off)
	}
	sync = a.want(t, "POST", "/api/projects/1/repositories/1/sync", "", http.StatusOK)["task_changes"].(obj)
	if jsonText(sync["added"]) != "[]" {
		t.Errorf("a sync with task files off read them: %v", sync)
	}
	var actions []string
	for _, ev := range a.want(t, "GET", "/api/projects/1/events?limit=500", "", http.StatusOK)["events"].([]any) {
		e := ev.(obj)
		if e["subject_type"] == "task" && e["subject_id"] == float64(tid) {
			if e["actor"] != "mangest" {
				t.Errorf("a file read recorded as %v", e["actor"])
			}
			actions = append([]string{e["action"].(string)}, actions...)
		}
	}
	if jsonText(actions) != `["task.created","task.updated","task.unreadable","task.archived"]` {
		t.Errorf("events %v", actions)
	}
	if out, err := repotest.Run(a.pack, "status", "--porcelain"); err != nil || out != "" {
		t.Errorf("the repository changed: %q %v", out, err)
	}
}

func mustRead(t *testing.T, dir, name string) string {
	t.Helper()
	out, err := repotest.Run(dir, "show", "HEAD:"+name)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Acceptance: a file task refuses an edit, archive and restore with
// task_from_file; its copy is an app task at version 1 with the slug
// <slug>-copy; a download of an app task reads back to the same
// definition; a file task may still be handed to groups.
func TestFileTaskIsReadOnly(t *testing.T) {
	a := newTaskAPI(t, nil)
	a.want(t, "PATCH", "/api/projects/1/repositories/1", `{"task_files": true}`, http.StatusOK)
	tid := a.taskID(t, "show-values")
	path := fmt.Sprintf("/api/projects/1/tasks/%d", tid)
	e := a.refused(t, "PATCH", path, `{"base_version": 1, "name": "x"}`, http.StatusConflict, "task_from_file")
	if e["details"].(obj)["path"] != ".mangest/tasks/show-values.yml" {
		t.Errorf("refusal %v", e)
	}
	a.refused(t, "POST", path+"/archive", "", http.StatusConflict, "task_from_file")
	a.refused(t, "POST", path+"/versions/1/restore", "", http.StatusConflict, "task_from_file")
	a.want(t, "PUT", path+"/access", `{"run_access": "groups", "group_ids": []}`, http.StatusOK)

	cp := a.want(t, "POST", path+"/copy", "", http.StatusCreated)
	if cp["origin"] != "app" || cp["slug"] != "show-values-copy" || cp["version"] != 1.0 || cp["source_path"] != "" {
		t.Errorf("copy %v", cp)
	}
	if again := a.want(t, "POST", path+"/copy", `{"name": "Mine"}`, http.StatusCreated); again["slug"] != "show-values-copy-2" || again["name"] != "Mine" {
		t.Errorf("second copy %v", again)
	}
	a.refused(t, "POST", path+"/copy", `{"slug": "show-values-copy"}`, http.StatusConflict, "slug_taken")

	r := call(t, a.ts, "GET", fmt.Sprintf("/api/projects/1/tasks/%d/file", id(cp["id"])), "")
	if r.status != http.StatusOK || r.header.Get("Content-Type") != "application/yaml" ||
		r.header.Get("Content-Disposition") != `attachment; filename=show-values-copy.yml` {
		t.Fatalf("download %d %v", r.status, r.header)
	}
	d, err := tasks.ReadFile(r.body)
	if err != nil {
		t.Fatalf("%v\n%s", err, r.body)
	}
	if d.Name != "Show the values" || d.TimeoutSeconds != 600 || len(d.Fields) != 3 || d.ChangesServers {
		t.Errorf("read back %+v from\n%s", d, r.body)
	}
}
