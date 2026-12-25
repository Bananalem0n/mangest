package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"mangest/internal/access"
	"mangest/internal/inventory"
	"mangest/internal/repos"
	"mangest/internal/runs"
	"mangest/internal/servers"
	"mangest/internal/store"
	"mangest/internal/tags"
	"mangest/internal/tasks"
)

func newInMemoryAPI(t *testing.T) (*Server, *store.Store) {
	t.Helper()
	ctx := context.Background()
	data := t.TempDir()
	st, err := store.Open(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	rps, err := repos.New(st.DB(), repos.Config{DataDir: data})
	if err != nil {
		t.Fatal(err)
	}
	srvs, err := servers.New(st.DB(), servers.Config{KnownHostsFile: filepath.Join(data, "known_hosts"), Files: rps})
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
	rns, err := runs.New(st.DB(), runs.Config{DataDir: data, KnownHostsFile: filepath.Join(data, "known_hosts"), Source: rps})
	if err != nil {
		t.Fatal(err)
	}
	cfg := withPeople(st.DB(), Config{
		Version:   "test",
		Access:    access.New(st.DB(), access.Config{}),
		Servers:   srvs,
		Repos:     rps,
		Inventory: inv,
		Runs:      rns,
		Tasks:     tasks.New(st.DB(), tasks.Config{Scans: rps}),
		Tags:      tags.New(st.DB()),
	})
	return New(cfg), st
}

func recCall(s *Server, method, path, body string) *httptest.ResponseRecorder {
	var r *strings.Reader
	if body != "" {
		r = strings.NewReader(body)
	} else {
		r = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, r)
	req.Host = "127.0.0.1:8080"
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func TestReviewFixesCopyTaskRejectsTrailingJSON(t *testing.T) {
	s, st := newInMemoryAPI(t)
	src := copyRepo(t, filepath.Join("..", "..", "examples", "sample-repo-3"), nil)
	rec := recCall(s, "POST", "/api/projects/1/repositories", `{"name":"pack","url":`+string(mustJSON(t, src))+`,"auto_tasks":false}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("connect repo: %d %s", rec.Code, rec.Body.String())
	}
	rec = recCall(s, "POST", "/api/projects/1/tasks", `{"repository_id":1,"playbook":"playbooks/show-values.yml","name":"Show"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create task: %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	_ = st

	rec = recCall(s, "POST", "/api/projects/1/tasks/"+strconv.FormatInt(created.ID, 10)+"/copy", `{"name":"Copy"} {"extra":true}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("copy with trailing JSON: got %d %s, want 400", rec.Code, rec.Body.String())
	}
	var e errorJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil || e.Error.Code != "invalid_json" {
		t.Fatalf("expected invalid_json, got %s", rec.Body.String())
	}
}

func TestReviewFixesListRunsSince(t *testing.T) {
	s, st := newInMemoryAPI(t)
	src := copyRepo(t, filepath.Join("..", "..", "examples", "sample-repo-3"), nil)
	rec := recCall(s, "POST", "/api/projects/1/repositories", `{"name":"pack","url":`+string(mustJSON(t, src))+`,"auto_tasks":false}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("connect repo: %d %s", rec.Code, rec.Body.String())
	}
	db := st.DB()
	for i, at := range []string{"2026-12-01T10:00:00Z", "2026-12-08T10:00:00Z"} {
		_, err := db.Exec(`INSERT INTO runs
			(id, project_id, repository_id, playbook, arguments_json, dry_run, show_diff, tags_json, skip_tags_json,
			 timeout_seconds, status, message, notes_json, commit_hash, used_last_commit, ansible_version, started_by,
			 started_by_user_id, inventory_path, confirmed_protected, started_at, ran_for_real_json)
			VALUES (?, 1, 1, 'playbooks/show-values.yml', '{}', 0, 0, '[]', '[]', 600, 'succeeded', 'ok', '[]', 'abc', 0, '2.21', 'admin', 1, '', 0, ?, '[]')`,
			i+1, at)
		if err != nil {
			t.Fatal(err)
		}
	}

	rec = recCall(s, "GET", "/api/projects/1/runs?since=not-a-date", "")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad since: got %d %s, want 422", rec.Code, rec.Body.String())
	}
	var e errorJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil || e.Error.Code != "validation_error" || e.Error.Details["field"] != "since" {
		t.Fatalf("unexpected error for bad since: %s", rec.Body.String())
	}

	rec = recCall(s, "GET", "/api/projects/1/runs?since=2026-12-05T00:00:00Z", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("valid since: got %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Runs []struct {
			ID int64 `json:"id"`
		} `json:"runs"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Runs) != 1 || out.Runs[0].ID != 2 {
		t.Fatalf("got runs %+v, want only run 2", out.Runs)
	}
}

func TestReviewFixesRepoTaskSyncSerialized(t *testing.T) {
	s, _ := newInMemoryAPI(t)
	src := copyRepo(t, filepath.Join("..", "..", "examples", "sample-repo-3"), nil)
	rec := recCall(s, "POST", "/api/projects/1/repositories", `{"name":"pack","url":`+string(mustJSON(t, src))+`,"auto_tasks":true}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("connect repo: %d %s", rec.Code, rec.Body.String())
	}

	var wg sync.WaitGroup
	errs := make(chan string, 12)
	for i := range 6 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			r := recCall(s, "POST", "/api/projects/1/repositories/1/sync", "")
			if r.Code != http.StatusOK {
				errs <- r.Body.String()
			}
		}()
		go func(on bool) {
			defer wg.Done()
			body := `{"task_files":true}`
			if !on {
				body = `{"task_files":false}`
			}
			r := recCall(s, "PATCH", "/api/projects/1/repositories/1", body)
			if r.Code != http.StatusOK {
				errs <- r.Body.String()
			}
		}(i%2 == 0)
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Fatalf("concurrent sync/change failed: %s", msg)
	}

	// Deterministic final state: turning task_files off leaves 0 active file tasks.
	rec = recCall(s, "PATCH", "/api/projects/1/repositories/1", `{"task_files":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("final patch: %d %s", rec.Code, rec.Body.String())
	}
	rec = recCall(s, "GET", "/api/projects/1/tasks", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list tasks: %d %s", rec.Code, rec.Body.String())
	}
	var list struct {
		Tasks []struct {
			Origin string `json:"origin"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	for _, tk := range list.Tasks {
		if tk.Origin == "file" {
			t.Fatalf("found active file task after task_files=false: %+v", list.Tasks)
		}
	}
}
