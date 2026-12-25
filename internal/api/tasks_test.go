package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"mangest/internal/access"
	"mangest/internal/inventory"
	"mangest/internal/repos"
	"mangest/internal/repos/repotest"
	"mangest/internal/runs"
	"mangest/internal/servers"
	"mangest/internal/standards"
	"mangest/internal/store"
	"mangest/internal/tags"
	"mangest/internal/targets"
	"mangest/internal/tasks"
)

// taskAPI is the whole API, every service wired as the program does, with
// examples/sample-repo-3 connected as repository 1 (the pack) and
// examples/sample-repo-2 as repository 2, both in project 1, and this
// machine added by hand as server 1 in group web.
type taskAPI struct {
	ts      *httptest.Server
	db      *store.Store
	as      *actingAs
	runs    *runs.Service
	data    string
	pack    string
	inv     string
	invs    *inventory.Service
	targets *targets.Service
	// ending holds, by run id, a channel closed once runs.Wait has returned
	// for that run (ended).
	ending sync.Map
}

// copyRepo makes a git repository of the files in example, with extra
// files added or replaced, and returns its folder.
func copyRepo(t *testing.T, example string, extra map[string]string) string {
	t.Helper()
	src := filepath.Join(t.TempDir(), filepath.Base(example))
	files := map[string]string{}
	err := filepath.WalkDir(example, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(example, p)
		b, err := os.ReadFile(p)
		files[filepath.ToSlash(rel)] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range extra {
		files[name] = text
	}
	writeFiles(t, src, files)
	for _, args := range [][]string{
		{"init", "--quiet", "--initial-branch=main"}, {"add", "--all"}, {"commit", "--quiet", "-m", "files"},
	} {
		if _, err := repotest.Run(src, args...); err != nil {
			t.Fatal(err)
		}
	}
	return src
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// commitTo writes files into a source repository and commits them, all
// changes and removals included.
func commitTo(t *testing.T, src string, files map[string]string, remove ...string) {
	t.Helper()
	writeFiles(t, src, files)
	for _, name := range remove {
		if _, err := repotest.Run(src, "rm", "--quiet", "--", name); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"add", "--all"}, {"commit", "--quiet", "-m", "change"}} {
		if _, err := repotest.Run(src, args...); err != nil {
			t.Fatal(err)
		}
	}
}

func newTaskAPI(t *testing.T, packFiles map[string]string) *taskAPI {
	t.Helper()
	ctx := context.Background()
	a := &taskAPI{as: &actingAs{}, data: t.TempDir()}
	a.as.id.Store(store.AdminUserID)
	a.pack = copyRepo(t, filepath.Join("..", "..", "examples", "sample-repo-3"), packFiles)
	a.inv = copyRepo(t, filepath.Join("..", "..", "examples", "sample-repo-2"), nil)
	st, err := store.Open(ctx, a.data)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	a.db = st
	rps, err := repos.New(st.DB(), repos.Config{DataDir: a.data})
	if err != nil {
		t.Fatal(err)
	}
	knownHosts := filepath.Join(a.data, "known_hosts")
	srvs, err := servers.New(st.DB(), servers.Config{KnownHostsFile: knownHosts, Files: rps})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := srvs.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	inv, err := inventory.New(st.DB(), inventory.Config{Source: rps, Servers: srvs, Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	a.invs = inv
	rns, err := runs.New(st.DB(), runs.Config{DataDir: a.data, KnownHostsFile: knownHosts, Source: rps})
	if err != nil {
		t.Fatal(err)
	}
	a.runs = rns
	cfg := withPeople(st.DB(), Config{Version: "x", Servers: srvs, Repos: rps, Runs: rns, Inventory: inv})
	cfg.Access = access.New(st.DB(), access.Config{Identify: a.as.identify})
	cfg.Tasks = tasks.New(st.DB(), tasks.Config{Scans: rps})
	a.targets = targets.New(rps)
	cfg.Targets = a.targets
	cfg.Tags = tags.New(st.DB())
	cfg.Standards = standards.New(st.DB(), standards.Config{Members: apiMemberAdapter{cfg.Access}})
	a.ts = httptest.NewServer(New(cfg))
	t.Cleanup(a.ts.Close)
	t.Cleanup(func() { a.waitAll(t) })

	a.want(t, "POST", "/api/projects/1/repositories", connectBody("pack", a.pack), http.StatusCreated)
	a.want(t, "POST", "/api/projects/1/repositories", connectBody("inventory", a.inv), http.StatusCreated)
	a.want(t, "POST", "/api/projects/1/servers", `{"name": "this-machine", "connection": "local", "groups": ["web"]}`, http.StatusCreated)
	return a
}

// waitAll waits until no run is running, so none outlives the test.
func (a *taskAPI) waitAll(t *testing.T) {
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		if a.ended(t) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Error("a run was still running at the end of the test")
}

// ended reports whether no run is running and the runs service is done
// ending each one. A run's end is committed before the service calls
// onFinished, which takes a schedule's outcome into account in a
// transaction of its own (Server.New); runs.Service.Wait returns only once
// that has returned.
func (a *taskAPI) ended(t *testing.T) bool {
	t.Helper()
	var n int
	if err := a.db.DB().QueryRow(`SELECT count(*) FROM runs WHERE status = 'running'`).Scan(&n); err != nil || n > 0 {
		return err != nil
	}
	rows, err := a.db.DB().Query(`SELECT id FROM runs`)
	if err != nil {
		return true
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		ch := make(chan struct{})
		w, loaded := a.ending.LoadOrStore(id, ch)
		if !loaded {
			go func() {
				defer close(ch)
				_, _ = a.runs.Wait(context.Background(), id)
			}()
		}
		select {
		case <-w.(chan struct{}):
		default:
			return false
		}
	}
	return true
}

// obj is a decoded JSON object.
type obj = map[string]any

// want makes a call, checks its status, and decodes its JSON body.
func (a *taskAPI) want(t *testing.T, method, path, body string, status int) obj {
	t.Helper()
	r := call(t, a.ts, method, path, body)
	if r.status != status {
		t.Fatalf("%s %s: %d %s, want %d", method, path, r.status, r.body, status)
	}
	if len(r.body) == 0 || r.status == http.StatusNoContent {
		return nil
	}
	var out obj
	if err := json.Unmarshal(r.body, &out); err != nil {
		t.Fatalf("%s %s: %v: %s", method, path, err, r.body)
	}
	return out
}

// refused makes a call and checks it answers status with code.
func (a *taskAPI) refused(t *testing.T, method, path, body string, status int, code string) obj {
	t.Helper()
	out := a.want(t, method, path, body, status)
	e, _ := out["error"].(obj)
	if e == nil || e["code"] != code {
		t.Fatalf("%s %s: %v, want code %s", method, path, out, code)
	}
	return e
}

func jsonText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func id(v any) int64 { return int64(v.(float64)) }

const showValuesTask = `{"repository_id": 1, "playbook": "playbooks/show-values.yml", "name": "Show values", "changes_servers": false,
	"timeout_seconds": 600, "fields": [
	{"variable": "message", "label": "Message", "kind": "text", "required": true},
	{"variable": "lines", "label": "Lines", "kind": "number", "default": 500},
	{"variable": "level", "label": "Level", "kind": "choice", "choices": ["info", "debug"], "default": "info"}]}`

func (a *taskAPI) waitRun(t *testing.T, runID int64) obj {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for {
		run := a.want(t, "GET", fmt.Sprintf("/api/projects/1/runs/%d", runID), "", http.StatusOK)
		if run["status"] != "running" {
			return run
		}
		if time.Now().After(deadline) {
			t.Fatalf("run %d is still running", runID)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestTaskListLastRun(t *testing.T) {
	a := newTaskAPI(t, nil)
	task := a.want(t, "POST", "/api/projects/1/tasks", showValuesTask, http.StatusCreated)
	tid := id(task["id"])
	const path = "/api/projects/1/tasks"
	detail := fmt.Sprintf("%s/%d", path, tid)
	other := a.want(t, "POST", detail+"/copy", `{"slug":"other","name":"Other"}`, http.StatusCreated)
	a.want(t, "POST", "/api/projects", `{"name":"Other"}`, http.StatusCreated)
	db := a.db.DB()
	t.Cleanup(func() {
		if _, err := db.Exec(`DELETE FROM runs WHERE task_id = ?`, tid); err != nil {
			t.Error(err)
		}
	})
	// Runs retain task ids without a composite foreign key. A newer row
	// from another project must neither replace nor hide this project's run.
	_, err := db.Exec(`INSERT INTO runs (repository_id, playbook, arguments_json, dry_run, tags_json,
		skip_tags_json, timeout_seconds, status, message, notes_json, commit_hash, used_last_commit,
		ansible_version, started_by, started_at, project_id, task_id) VALUES
		(1, 'x', '{}', 0, '[]', '[]', 60, 'failed', '', '[]', '', 0, '', 'admin', '2026-12-19T01:00:00Z', 1, ?),
		(1, 'x', '{}', 0, '[]', '[]', 60, 'running', '', '[]', '', 0, '', 'admin', '2026-12-19T02:00:00Z', 1, ?),
		(1, 'x', '{}', 0, '[]', '[]', 60, 'failed', '', '[]', '', 0, '', 'admin', '2026-12-19T03:00:00Z', 2, ?)`, tid, tid, tid)
	if err != nil {
		t.Fatal(err)
	}
	for name, reply := range map[string]obj{
		"create": task, "copy": other, "detail": a.want(t, "GET", detail, "", http.StatusOK),
		"edit": a.want(t, "PATCH", detail, `{"base_version":1,"summary":"edited"}`, http.StatusOK),
	} {
		if _, ok := reply["last_run"]; ok {
			t.Errorf("%s unexpectedly returned last_run", name)
		}
	}
	a.want(t, "PUT", detail+"/tags", `{"tags":[{"key":"team","value":"web"}]}`, http.StatusOK)
	viewer := addUser(t, db, "reader")
	addGroup(t, db, "readers", 1, "viewer", viewer)
	a.as.id.Store(viewer)
	check := func(query string, ids ...int64) {
		t.Helper()
		rows := a.want(t, "GET", path+query, "", http.StatusOK)["tasks"].([]any)
		if len(rows) != len(ids) {
			t.Fatalf("%s: got %d tasks, want %d", query, len(rows), len(ids))
		}
		for i, wantID := range ids {
			row := rows[i].(obj)
			if id(row["id"]) != wantID || row["may_run"] != false {
				t.Errorf("%s: viewer got id=%v may_run=%v", query, row["id"], row["may_run"])
			}
			want := "null"
			if wantID == tid {
				want = `{"started_at":"2026-12-19T02:00:00Z","status":"running"}`
			}
			if last, ok := row["last_run"]; !ok || jsonText(last) != want {
				t.Errorf("%s: task %d last_run present=%v value=%v, want %s", query, wantID, ok, last, want)
			}
		}
	}
	otherID := id(other["id"])
	check("", tid, otherID)
	check("?repository_id=2")
	check("?repository_id=1&tag=team:web", tid)
	a.as.id.Store(store.AdminUserID)
	archived := a.want(t, "POST", detail+"/archive", "", http.StatusOK)
	if _, ok := archived["last_run"]; ok {
		t.Error("archive unexpectedly returned last_run")
	}
	a.as.id.Store(viewer)
	check("", otherID)
	check("?archived=true", tid, otherID)
}

// Acceptance: a task made over the API reads back with its form, its
// playbook's hosts and may_run; a missing playbook, another project's
// repository and a taken slug are refused; an edit from an old version is
// task_changed and changes nothing.
func TestTaskAPICreateEditAndConflict(t *testing.T) {
	a := newTaskAPI(t, nil)
	task := a.want(t, "POST", "/api/projects/1/tasks", showValuesTask, http.StatusCreated)
	if task["slug"] != "show-values" || task["version"] != 1.0 || task["may_run"] != true ||
		jsonText(task["playbook_hosts"]) != `["all"]` || jsonText(task["fields"].([]any)[1]) !=
		`{"choices":[],"default":500,"help":"","kind":"number","label":"Lines","required":false,"variable":"lines"}` {
		t.Errorf("task %v", task)
	}
	tid := id(task["id"])
	a.refused(t, "POST", "/api/projects/1/tasks", showValuesTask, http.StatusConflict, "slug_taken")
	a.refused(t, "POST", "/api/projects/1/tasks", `{"repository_id": 1, "playbook": "playbooks/nope.yml", "name": "x"}`,
		http.StatusUnprocessableEntity, "playbook_not_found")
	a.want(t, "POST", "/api/projects", `{"name": "Other"}`, http.StatusCreated)
	a.refused(t, "POST", "/api/projects/2/tasks", `{"repository_id": 1, "playbook": "playbooks/ping.yml", "name": "x"}`,
		http.StatusNotFound, "repository_not_found")
	a.refused(t, "GET", fmt.Sprintf("/api/projects/2/tasks/%d", tid), "", http.StatusNotFound, "task_not_found")
	e := a.refused(t, "POST", "/api/projects/1/tasks", `{"repository_id": 1, "playbook": "playbooks/show-values.yml", "name": "x",
		"fields": [{"variable": "ok", "label": "ok", "kind": "text"}, {"variable": "mangest_x", "label": "x", "kind": "text"}]}`,
		http.StatusUnprocessableEntity, "validation_error")
	if e["details"].(obj)["field"] != "fields.1.variable" {
		t.Errorf("refused field: %v", e)
	}

	path := fmt.Sprintf("/api/projects/1/tasks/%d", tid)
	edited := a.want(t, "PATCH", path, `{"base_version": 1, "name": "Show the values", "note": "clearer"}`, http.StatusOK)
	if edited["version"] != 2.0 {
		t.Errorf("edited %v", edited)
	}
	e = a.refused(t, "PATCH", path, `{"base_version": 1, "summary": "late"}`, http.StatusConflict, "task_changed")
	if e["details"].(obj)["version"] != 2.0 {
		t.Errorf("task_changed %v", e)
	}
	a.refused(t, "PATCH", path, `{"name": "x"}`, http.StatusUnprocessableEntity, "validation_error")
	if got := a.want(t, "GET", path, "", http.StatusOK); got["summary"] != "" || got["version"] != 2.0 {
		t.Errorf("a refused edit changed the task: %v", got)
	}
	v := a.want(t, "GET", path+"/versions/2", "", http.StatusOK)
	if jsonText(v["changes"]) != `{"name":["Show values","Show the values"]}` || v["saved_by"] != "admin" {
		t.Errorf("version 2: %v", v)
	}
	a.refused(t, "GET", path+"/versions/3", "", http.StatusNotFound, "version_not_found")
	restored := a.want(t, "POST", path+"/versions/1/restore", `{"base_version": 2}`, http.StatusOK)
	if restored["version"] != 3.0 || restored["name"] != "Show values" {
		t.Errorf("restored %v", restored)
	}
	a.want(t, "POST", path+"/archive", "", http.StatusOK)
	a.refused(t, "PATCH", path, `{"base_version": 3, "name": "x"}`, http.StatusConflict, "task_archived")
	if list := a.want(t, "GET", "/api/projects/1/tasks", "", http.StatusOK); len(list["tasks"].([]any)) != 0 {
		t.Errorf("an archived task is listed: %v", list)
	}
	a.want(t, "POST", path+"/unarchive", "{}", http.StatusOK)
	var actions []string
	for _, ev := range a.want(t, "GET", "/api/projects/1/events", "", http.StatusOK)["events"].([]any) {
		if ev.(obj)["subject_type"] == "task" {
			actions = append([]string{ev.(obj)["action"].(string)}, actions...)
		}
	}
	if jsonText(actions) != `["task.created","task.updated","task.restored","task.archived","task.unarchived"]` {
		t.Errorf("events %v", actions)
	}
}

// Acceptance: after a sync that removes the playbook the task's
// playbook_status is missing, and after one that brings it back, present.
func TestTaskPlaybookStatusFollowsTheSync(t *testing.T) {
	a := newTaskAPI(t, nil)
	task := a.want(t, "POST", "/api/projects/1/tasks", showValuesTask, http.StatusCreated)
	path := fmt.Sprintf("/api/projects/1/tasks/%d", id(task["id"]))
	body, err := os.ReadFile(filepath.Join(a.pack, "playbooks", "show-values.yml"))
	if err != nil {
		t.Fatal(err)
	}
	commitTo(t, a.pack, nil, "playbooks/show-values.yml")
	a.want(t, "POST", "/api/projects/1/repositories/1/sync", "", http.StatusOK)
	if got := a.want(t, "GET", path, "", http.StatusOK); got["playbook_status"] != "missing" || jsonText(got["playbook_hosts"]) != "[]" {
		t.Errorf("after the playbook went: %v", got)
	}
	commitTo(t, a.pack, map[string]string{"playbooks/show-values.yml": string(body)})
	a.want(t, "POST", "/api/projects/1/repositories/1/sync", "", http.StatusOK)
	if got := a.want(t, "GET", path, "", http.StatusOK); got["playbook_status"] != "present" {
		t.Errorf("after it came back: %v", got)
	}
}
