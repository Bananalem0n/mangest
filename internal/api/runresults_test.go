package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mangest/internal/store"
)

// docs/api-workspace.md, "Run results": a viewer sees a run's
// status, not what it produced, unless they started it or may run its
// task now. Downloads go through ServeHTTP before ServeMux, so every
// results call is made on both the project path and the slice-1 path.
func TestRunResultsMatrix(t *testing.T) {
	api, ts, as, ids, f := newRouteAPI(t)
	db := f.db
	const at = "2026-12-18T00:00:00Z"
	exec := func(q string, args ...any) int64 {
		t.Helper()
		res, err := db.Exec(q, args...)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	delegated := addUser(t, db, "delegated")
	giveRole(t, db, 1, delegated, "viewer")
	starter := addUser(t, db, "starter")
	giveRole(t, db, 1, starter, "viewer")

	exec(`INSERT INTO repositories (id, project_id, name, url, branch, commit_hash, synced_at, created_by, created_at)
		VALUES (1, 1, 'ops', '/nowhere', 'main', 'abc', ?, 1, ?)`, at, at)
	task := exec(`INSERT INTO tasks (project_id, repository_id, playbook, slug, name, run_access, created_by, created_at, updated_by, updated_at)
		VALUES (1, 1, 'playbooks/t.yml', 't', 'T', 'groups', 1, ?, 1, ?)`, at, at)
	g := addGroup(t, db, "delegates", 1, "viewer", delegated)
	exec(`INSERT INTO task_groups (project_id, task_id, group_id, added_by, added_at) VALUES (1, ?, ?, 1, ?)`, task, g, at)

	insertRun := func(project int64, taskID, startedBy any) int64 {
		id := exec(`INSERT INTO runs (project_id, repository_id, playbook, arguments_json, dry_run, tags_json, skip_tags_json,
			timeout_seconds, status, reason, message, notes_json, commit_hash, used_last_commit, ansible_version,
			started_by, started_at, finished_at, exit_code, task_id, started_by_user_id)
			VALUES (?, 1, 'playbooks/t.yml', '{}', 0, '[]', '[]', 1800, 'succeeded', NULL, '', '[]', 'abc', 0, '2.21.0',
			'someone', ?, ?, 0, ?, ?)`, project, at, at, taskID, startedBy)
		dir := filepath.Join(api.runs.Dir(id), "artifacts")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(api.runs.Dir(id), "output.log"), []byte("secret-ish output\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "report.txt"), []byte("report"), 0o600); err != nil {
			t.Fatal(err)
		}
		return id
	}
	taskRun := insertRun(1, task, store.AdminUserID) // of the delegated task, started by the owner
	ownRun := insertRun(1, nil, starter)             // a custom run the starter started

	who := map[string]int64{"viewer": ids["viewer"], "delegated viewer": delegated, "starter viewer": starter,
		"operator": ids["operator"], "admin": ids["project admin"], "owner": ids["owner"]}
	may := map[string][2]bool{ // {taskRun, ownRun}
		"viewer":           {false, false},
		"delegated viewer": {true, false},
		"starter viewer":   {false, true},
		"operator":         {true, true},
		"admin":            {true, true},
		"owner":            {true, true},
	}
	for name, person := range who {
		as.id.Store(person)
		for i, run := range []int64{taskRun, ownRun} {
			want := may[name][i]
			for _, base := range []string{"/api/projects/1", "/api"} {
				for _, rest := range []string{"/output?format=text", "/output", "/artifacts", "/artifacts/report.txt"} {
					if want && rest == "/output" {
						continue // the live stream of an ended run is covered by follow_test
					}
					path := fmt.Sprintf("%s/runs/%d%s", base, run, rest)
					r := call(t, ts, "GET", path, "")
					if want {
						if r.status != http.StatusOK {
							t.Errorf("%s GET %s: %d, want 200: %s", name, path, r.status, r.body)
						}
						continue
					}
					e := wantError(t, r, http.StatusForbidden, "forbidden")
					if e.Error.Details["needs"] != "operator" || !strings.Contains(e.Error.Message, "status") || strings.Contains(string(r.body), "secret-ish") {
						t.Errorf("%s GET %s: refusal %s", name, path, r.body)
					}
				}
				// The run object says what the page may ask for.
				var one struct {
					MaySeeResults *bool `json:"may_see_results"`
				}
				r := call(t, ts, "GET", fmt.Sprintf("%s/runs/%d", base, run), "")
				if err := json.Unmarshal(r.body, &one); err != nil || one.MaySeeResults == nil || *one.MaySeeResults != want {
					t.Errorf("%s GET run %d: may_see_results %v, want %v: %s", name, run, one.MaySeeResults, want, r.body)
				}
				var list struct {
					Runs []struct {
						ID            int64 `json:"id"`
						MaySeeResults *bool `json:"may_see_results"`
					} `json:"runs"`
				}
				r = call(t, ts, "GET", base+"/runs", "")
				if err := json.Unmarshal(r.body, &list); err != nil {
					t.Fatal(err)
				}
				for _, l := range list.Runs {
					if l.ID == run && (l.MaySeeResults == nil || *l.MaySeeResults != want) {
						t.Errorf("%s list run %d: may_see_results %v, want %v", name, run, l.MaySeeResults, want)
					}
				}
			}
		}
	}

	// A run of another project stays not found, results or not.
	as.id.Store(ids["owner"])
	r := call(t, ts, "POST", "/api/projects", `{"name": "Other"}`)
	var p2 struct{ ID int64 }
	if err := json.Unmarshal(r.body, &p2); err != nil || p2.ID == 0 {
		t.Fatalf("project: %s", r.body)
	}
	other := insertRun(p2.ID, nil, store.AdminUserID)
	for _, name := range []string{"viewer", "operator", "starter viewer"} {
		as.id.Store(who[name])
		for _, rest := range []string{"/output?format=text", "/artifacts", "/artifacts/report.txt", ""} {
			wantError(t, call(t, ts, "GET", fmt.Sprintf("/api/projects/1/runs/%d%s", other, rest), ""), http.StatusNotFound, "run_not_found")
		}
	}
}
