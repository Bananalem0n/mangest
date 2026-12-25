package api

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"mangest/internal/repos/repotest"
)

// Acceptance: with a second project, each of servers, repositories and runs
// of project 1 answers its …_not_found under project 2's path, for GET and
// for a changing call; environment_in_use when a server uses the
// environment.
func TestRecordsOfAnotherProject(t *testing.T) {
	a := newRunsAPI(t)
	run := started(t, a.start(t, `{"repository_id": 1, "playbook": "playbooks/ping.yml", "server_ids": [1], "dry_run": true}`))
	if ended := a.wait(t, run.ID); ended.Status != "succeeded" {
		t.Fatalf("run %+v", ended)
	}
	two := decodeProject(t, call(t, a.ts, "POST", "/api/projects", `{"name": "Two"}`), http.StatusCreated)
	p2 := fmt.Sprintf("/api/projects/%d", two.ID)
	runPath := fmt.Sprintf("/runs/%d", run.ID)

	for _, c := range []struct{ method, path, body, code string }{
		{"GET", "/servers/1", "", "server_not_found"},
		{"POST", "/servers/1/test", "", "server_not_found"},
		{"DELETE", "/servers/1", "", "server_not_found"},
		{"GET", "/repositories/1", "", "repository_not_found"},
		{"GET", "/repositories/1/scan", "", "repository_not_found"},
		{"POST", "/repositories/1/sync", "", "repository_not_found"},
		{"DELETE", "/repositories/1", "", "repository_not_found"},
		{"GET", runPath, "", "run_not_found"},
		{"GET", runPath + "/output?format=text", "", "run_not_found"},
		{"GET", runPath + "/output", "", "run_not_found"},
		{"GET", runPath + "/artifacts", "", "run_not_found"},
		{"GET", runPath + "/artifacts/report.txt", "", "run_not_found"},
		{"POST", runPath + "/cancel", "", "run_not_found"},
		{"POST", "/runs", `{"repository_id": 1, "playbook": "playbooks/ping.yml", "server_ids": [1]}`, "repository_not_found"},
	} {
		wantError(t, call(t, a.ts, c.method, p2+c.path, c.body), http.StatusNotFound, c.code)
	}

	// Lists under project 2 hold none of project 1's records.
	var servers struct {
		Servers []serverJSON `json:"servers"`
	}
	decodeStrict(t, call(t, a.ts, "GET", p2+"/servers", ""), http.StatusOK, &servers)
	var repositories struct {
		Repositories []repoJSON `json:"repositories"`
	}
	decodeStrict(t, call(t, a.ts, "GET", p2+"/repositories", ""), http.StatusOK, &repositories)
	var runList struct {
		Runs []runJSON `json:"runs"`
	}
	decodeStrict(t, call(t, a.ts, "GET", p2+"/runs", ""), http.StatusOK, &runList)
	if len(servers.Servers) != 0 || len(repositories.Repositories) != 0 || len(runList.Runs) != 0 {
		t.Errorf("project 2 lists %+v %+v %+v", servers, repositories, runList)
	}

	// A repository's name is unique in its project only. A run in project 2
	// may not use project 1's server.
	repo := decodeRepo(t, call(t, a.ts, "POST", p2+"/repositories", connectBody("ops", a.source)), http.StatusCreated)
	if repo.ID != 2 {
		t.Fatalf("repository %+v", repo)
	}
	wantError(t, call(t, a.ts, "POST", p2+"/runs", fmt.Sprintf(`{"repository_id": %d, "playbook": "playbooks/ping.yml", "server_ids": [1]}`, repo.ID)),
		http.StatusNotFound, "server_not_found")
	wantError(t, call(t, a.ts, "POST", "/api/runs", fmt.Sprintf(`{"repository_id": %d, "playbook": "playbooks/ping.yml", "server_ids": [1]}`, repo.ID)),
		http.StatusNotFound, "repository_not_found")
	wantError(t, call(t, a.ts, "GET", fmt.Sprintf("/api/repositories/%d", repo.ID), ""), http.StatusNotFound, "repository_not_found")

	// Project 1's records answer under both of its paths, the same. The run
	// gets an artifact, so a download has a file to answer with.
	if err := os.WriteFile(filepath.Join(a.runs.ArtifactsDir(run.ID), "report.txt"), []byte("the report\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/servers", "/servers/1", "/repositories", "/repositories/1", "/runs", runPath,
		runPath + "/artifacts", runPath + "/artifacts/report.txt"} {
		old, now := call(t, a.ts, "GET", "/api"+path, ""), call(t, a.ts, "GET", "/api/projects/1"+path, "")
		if old.status != http.StatusOK || now.status != http.StatusOK || string(old.body) != string(now.body) {
			t.Errorf("%s: %d %s, and under project 1 %d %s", path, old.status, old.body, now.status, now.body)
		}
	}
	// A slice-1 path is a route of its own. No {project_id} a caller sends
	// stands for it: anything but an id is project_not_found, a download
	// too, and changes nothing.
	for _, project := range []string{"slice-1", "default", "1x", "-1", "0"} {
		for _, c := range []struct{ method, path, body string }{
			{"GET", "", ""},
			{"PATCH", "", `{"name": "Renamed"}`},
			{"POST", "/environments", `{"name": "x"}`},
			{"GET", "/servers", ""},
			{"GET", "/servers/1", ""},
			{"DELETE", "/servers/1", ""},
			{"GET", "/repositories/1", ""},
			{"POST", "/repositories/1/sync", ""},
			{"GET", runPath, ""},
			{"POST", runPath + "/cancel", ""},
			{"GET", runPath + "/artifacts", ""},
			{"GET", runPath + "/artifacts/report.txt", ""},
			{"HEAD", runPath + "/artifacts/report.txt", ""},
		} {
			r := call(t, a.ts, c.method, "/api/projects/"+project+c.path, c.body)
			if c.method == "HEAD" {
				if r.status != http.StatusNotFound {
					t.Errorf("HEAD %s under %q: %d", c.path, project, r.status)
				}
				continue
			}
			wantError(t, r, http.StatusNotFound, "project_not_found")
		}
	}
	decodeStrict(t, call(t, a.ts, "GET", "/api/projects/1/runs", ""), http.StatusOK, &runList)
	if len(runList.Runs) != 1 || runList.Runs[0].ID != run.ID {
		t.Errorf("project 1 runs %+v", runList.Runs)
	}
	// A run started under a project's path is found there.
	r := call(t, a.ts, "POST", "/api/projects/1/runs", `{"repository_id": 1, "playbook": "playbooks/ping.yml", "server_ids": [1], "dry_run": true}`)
	if r.status != http.StatusAccepted {
		t.Fatalf("start: %d %s", r.status, r.body)
	}
	second := decodeRun(t, r.body)
	if loc := r.header.Get("Location"); loc != fmt.Sprintf("/api/projects/1/runs/%d", second.ID) {
		t.Errorf("Location %q", loc)
	}
	a.wait(t, second.ID)

	// Server 1 is in project 1's environment 1.
	before := events(t, a.ts, 1)
	e := wantError(t, call(t, a.ts, "DELETE", "/api/projects/1/environments/1", ""), http.StatusConflict, "environment_in_use")
	if e.Error.Message == "" {
		t.Error("no message")
	}
	if got := events(t, a.ts, 1); len(got) != len(before) {
		t.Errorf("a refused delete left events %v", actions(got))
	}
	if want := []string{"repository.connected", "server.added"}; !slices.Equal(actions(before), want) {
		t.Errorf("project 1 events %v, want %v", actions(before), want)
	}
	if want := []string{"repository.connected", "project.created"}; !slices.Equal(actions(events(t, a.ts, two.ID)), want) {
		t.Errorf("project 2 events %v, want %v", actions(events(t, a.ts, two.ID)), want)
	}
}

// Slice 1's calls that change servers and repositories record their
// events, and one that fails records none.
func TestServerAndRepositoryEvents(t *testing.T) {
	ts := newServersAPIIn(t, t.TempDir(), 0)
	s := decodeServer(t, call(t, ts, "POST", "/api/servers", `{"name": "this-machine", "connection": "local"}`), http.StatusCreated)
	wantError(t, call(t, ts, "POST", "/api/servers", `{"name": "this-machine", "connection": "local"}`), http.StatusConflict, "name_taken")
	wantError(t, call(t, ts, "POST", "/api/servers", `{"name": "", "connection": "local"}`), http.StatusUnprocessableEntity, "validation_error")
	if r := call(t, ts, "DELETE", fmt.Sprintf("/api/servers/%d", s.ID), ""); r.status != http.StatusNoContent {
		t.Fatalf("delete: %d %s", r.status, r.body)
	}
	wantError(t, call(t, ts, "DELETE", fmt.Sprintf("/api/servers/%d", s.ID), ""), http.StatusNotFound, "server_not_found")
	ev := events(t, ts, 1)
	if want := []string{"server.removed", "server.added"}; !slices.Equal(actions(ev), want) {
		t.Fatalf("events %v, want %v", actions(ev), want)
	}
	for _, e := range ev {
		if e.SubjectType != "server" || e.SubjectID != s.ID || e.SubjectName != "this-machine" || e.Actor != "admin" || len(e.Changes) != 0 {
			t.Errorf("event %+v", e)
		}
	}

	rts, _ := newReposAPI(t)
	src := repotest.NewSource(t, "main")
	repo := decodeRepo(t, call(t, rts, "POST", "/api/projects/1/repositories", connectBody("ops", src.Dir)), http.StatusCreated)
	wantError(t, call(t, rts, "POST", "/api/repositories", connectBody("ops", src.Dir)), http.StatusConflict, "name_taken")
	wantError(t, call(t, rts, "POST", "/api/repositories", connectBody("gone", src.Dir+"-missing")), http.StatusBadGateway, "clone_failed")
	if r := call(t, rts, "DELETE", fmt.Sprintf("/api/repositories/%d", repo.ID), ""); r.status != http.StatusNoContent {
		t.Fatalf("delete: %d %s", r.status, r.body)
	}
	ev = events(t, rts, 1)
	if want := []string{"repository.deleted", "repository.connected"}; !slices.Equal(actions(ev), want) {
		t.Fatalf("events %v, want %v", actions(ev), want)
	}
	for _, e := range ev {
		if e.SubjectType != "repository" || e.SubjectID != repo.ID || e.SubjectName != "ops" || len(e.Changes) != 0 {
			t.Errorf("event %+v", e)
		}
		at, err := time.Parse(time.RFC3339, e.At)
		if err != nil || time.Since(at) > time.Minute {
			t.Errorf("event at %q", e.At)
		}
	}
}
