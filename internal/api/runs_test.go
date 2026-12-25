package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"mangest/internal/repos"
	"mangest/internal/repos/repotest"
	"mangest/internal/runs"
	"mangest/internal/servers"
	"mangest/internal/store"
)

// runFiles are the playbooks the run tests add to examples/sample-repo.
var runFiles = map[string]string{
	// Runs until the file named by the release argument exists.
	"playbooks/wait.yml": `- name: Wait for the test
  hosts: all
  gather_facts: false
  tasks:
    - name: Wait for the release file
      ansible.builtin.wait_for:
        path: "{{ release }}"
        timeout: 120
`,
	"playbooks/write.yml": `- name: Write artifacts
  hosts: all
  gather_facts: false
  tasks:
    - name: Make a subfolder
      ansible.builtin.file:
        path: "{{ mangest_artifacts_dir }}/sub"
        state: directory
    - name: Write a report
      ansible.builtin.copy:
        content: "the report\n"
        dest: "{{ mangest_artifacts_dir }}/report.txt"
    - name: Write a file in the subfolder
      ansible.builtin.copy:
        content: "inner\n"
        dest: "{{ mangest_artifacts_dir }}/sub/inner.txt"
    - name: Link to a file outside the artifacts folder
      ansible.builtin.file:
        src: "{{ outside }}"
        dest: "{{ mangest_artifacts_dir }}/escape"
        state: link
    - name: Link out through a relative path
      ansible.builtin.file:
        src: ../../output.log
        dest: "{{ mangest_artifacts_dir }}/sub/up"
        state: link
        force: true
`,
}

type runsAPI struct {
	ts    *httptest.Server
	api   *Server
	runs  *runs.Service
	repos *repos.Service
	db    *store.Store
	data  string
	// source is the folder of the connected repository.
	source string
	// release, when it exists, lets every run of wait.yml end.
	release string
}

// newRunsAPI wires every call the way the program does, connects a
// repository holding examples/sample-repo and runFiles, and adds this
// machine as server 1. The connection test is the real Ansible. setup, if
// given, changes the API before it serves.
func newRunsAPI(t *testing.T, setup ...func(*Server)) *runsAPI {
	t.Helper()
	return newRunsAPIWith(t, nil, setup...)
}

// newRunsAPIWith is newRunsAPI with the runs Service's configuration
// changed by runsConfig, when given.
func newRunsAPIWith(t *testing.T, runsConfig func(*runs.Config), setup ...func(*Server)) *runsAPI {
	t.Helper()
	ctx := context.Background()
	data := t.TempDir()
	st, err := store.Open(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	srvs, err := servers.New(st.DB(), servers.Config{KnownHostsFile: filepath.Join(data, "known_hosts")})
	if err != nil {
		t.Fatal(err)
	}
	rps, err := repos.New(st.DB(), repos.Config{DataDir: data})
	if err != nil {
		t.Fatal(err)
	}
	cfg := runs.Config{DataDir: data, KnownHostsFile: filepath.Join(data, "known_hosts"), Source: rps}
	if runsConfig != nil {
		runsConfig(&cfg)
	}
	rns, err := runs.New(st.DB(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	api := New(withPeople(st.DB(), Config{Version: "x", Servers: srvs, Repos: rps, Runs: rns}))
	for _, f := range setup {
		f(api)
	}
	ts := httptest.NewServer(api)
	t.Cleanup(ts.Close)
	a := &runsAPI{ts: ts, api: api, runs: rns, repos: rps, db: st, data: data, source: newRunSource(t),
		release: filepath.Join(t.TempDir(), "release")}
	// Runs first: no run outlives the test's folders or database.
	t.Cleanup(func() { a.endAll(t) })

	if s := decodeServer(t, call(t, ts, "POST", "/api/servers", `{"name": "this-machine", "connection": "local"}`), http.StatusCreated); s.ID != 1 || s.Test.Status != "passed" {
		t.Fatalf("server %+v", s)
	}
	if r := decodeRepo(t, call(t, ts, "POST", "/api/repositories", connectBody("ops", a.source)), http.StatusCreated); r.ID != 1 {
		t.Fatalf("repository %+v", r)
	}
	return a
}

// endAll lets every waiting run end and waits until none is running.
func (a *runsAPI) endAll(t *testing.T) {
	if err := os.WriteFile(a.release, nil, 0o644); err != nil && !os.IsExist(err) {
		t.Error(err)
	}
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		var n int
		if err := a.db.DB().QueryRow(`SELECT COUNT(*) FROM runs WHERE status = 'running'`).Scan(&n); err != nil || n == 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Error("runs were still running when the test ended")
}

func newRunSource(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "source")
	sample := filepath.Join("..", "..", "examples", "sample-repo")
	files := map[string]string{}
	err := filepath.WalkDir(sample, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(sample, p)
		b, err := os.ReadFile(p)
		files[rel] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range runFiles {
		files[filepath.FromSlash(name)] = content
	}
	for name, content := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"init", "--quiet", "--initial-branch=main"},
		{"add", "--all"},
		{"commit", "--quiet", "--message", "sample"},
	} {
		if _, err := repotest.Run(dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// runJSON is the contract's run object, decoded strictly so a missing or
// extra field shows.
type runJSON struct {
	ID                 int64           `json:"id"`
	ProjectID          int64           `json:"project_id"`
	RepositoryID       int64           `json:"repository_id"`
	Playbook           string          `json:"playbook"`
	ServerIDs          []int64         `json:"server_ids"`
	Arguments          json.RawMessage `json:"arguments"`
	DryRun             bool            `json:"dry_run"`
	ShowDiff           bool            `json:"show_diff"`
	Tags               []string        `json:"tags"`
	SkipTags           []string        `json:"skip_tags"`
	TimeoutSeconds     int             `json:"timeout_seconds"`
	Status             string          `json:"status"`
	Reason             *string         `json:"reason"`
	Message            string          `json:"message"`
	Notes              []string        `json:"notes"`
	Commit             string          `json:"commit"`
	UsedLastCommit     bool            `json:"used_last_commit"`
	AnsibleVersion     string          `json:"ansible_version"`
	StartedBy          string          `json:"started_by"`
	StartedByUserID    *int64          `json:"started_by_user_id"`
	InventoryPath      string          `json:"inventory_path"`
	ConfirmedProtected bool            `json:"confirmed_protected"`
	TaskID             *int64          `json:"task_id"`
	TaskName           string          `json:"task_name"`
	TaskVersion        *int            `json:"task_version"`
	// InventoryRepositoryID and InventoryCommit: docs/api-slice-3.md.
	InventoryRepositoryID *int64   `json:"inventory_repository_id"`
	InventoryCommit       string   `json:"inventory_commit"`
	StartedAt             string   `json:"started_at"`
	FinishedAt            *string  `json:"finished_at"`
	ExitCode              *int     `json:"exit_code"`
	RanForReal            []string `json:"ran_for_real"`
	Results               []struct {
		ServerID    int64          `json:"server_id"`
		ServerName  string         `json:"server_name"`
		Environment string         `json:"environment"`
		Address     string         `json:"address"`
		Status      string         `json:"status"`
		Counts      map[string]int `json:"counts"`
	} `json:"results"`
	// MaySeeResults is set by the run list and the single run only
	// (docs/api-workspace.md, "Run results").
	MaySeeResults *bool `json:"may_see_results"`
}

func decodeRun(t *testing.T, raw []byte) runJSON {
	t.Helper()
	var run runJSON
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&run); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	for _, list := range [][]string{run.Tags, run.SkipTags, run.Notes, run.RanForReal} {
		if list == nil {
			t.Errorf("run %s has a null list", raw)
		}
	}
	if run.ServerIDs == nil || run.Results == nil || !rfc3339UTC.MatchString(run.StartedAt) {
		t.Errorf("run %s breaks the contract's shape", raw)
	}
	return run
}

func (a *runsAPI) start(t *testing.T, body string) response {
	t.Helper()
	return call(t, a.ts, "POST", "/api/runs", body)
}

// started checks a 202 answer and returns its run.
func started(t *testing.T, r response) runJSON {
	t.Helper()
	if r.status != http.StatusAccepted {
		t.Fatalf("start: %d %s, want 202", r.status, r.body)
	}
	run := decodeRun(t, r.body)
	if run.Status != "running" || run.Reason != nil || run.FinishedAt != nil || run.ExitCode != nil ||
		run.Message != "" || len(run.Results) != 0 {
		t.Errorf("started run %s, want it running with no outcome", r.body)
	}
	if loc := r.header.Get("Location"); loc != fmt.Sprintf("/api/runs/%d", run.ID) {
		t.Errorf("Location %q", loc)
	}
	return run
}

// wait polls the run until it ends.
func (a *runsAPI) wait(t *testing.T, id int64) runJSON {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for {
		r := call(t, a.ts, "GET", fmt.Sprintf("/api/runs/%d", id), "")
		if r.status != http.StatusOK {
			t.Fatalf("get run %d: %d %s", id, r.status, r.body)
		}
		run := decodeRun(t, r.body)
		if run.Status != "running" {
			return run
		}
		if time.Now().After(deadline) {
			t.Fatalf("run %d is still running", id)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (a *runsAPI) waitBody(serverIDs string) string {
	return fmt.Sprintf(`{"repository_id": 1, "playbook": "playbooks/wait.yml", "server_ids": %s, "arguments": {"release": %q}}`,
		serverIDs, a.release)
}

func (a *runsAPI) letRunsEnd(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(a.release, nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

// Acceptance: scripts/demo.sh's path, call by call, with the contract's
// shapes, and the list's filters.
func TestRunCalls(t *testing.T) {
	a := newRunsAPI(t)
	run := started(t, a.start(t, `{"repository_id": 1, "playbook": "playbooks/ping.yml", "server_ids": [1],
		"arguments": {"note": "x", "n": 1.50}, "skip_tags": ["t1"], "timeout_seconds": 60}`))
	if run.RepositoryID != 1 || run.Playbook != "playbooks/ping.yml" || !slices.Equal(run.ServerIDs, []int64{1}) ||
		string(run.Arguments) != `{"note":"x","n":1.50}` || !slices.Equal(run.SkipTags, []string{"t1"}) ||
		run.TimeoutSeconds != 60 || run.UsedLastCommit || len(run.Commit) != 40 || run.StartedBy != "admin" {
		t.Errorf("started %+v", run)
	}
	ended := a.wait(t, run.ID)
	if ended.Status != "succeeded" || len(ended.Results) != 1 || ended.Results[0].ServerName != "this-machine" ||
		ended.FinishedAt == nil || ended.ExitCode == nil || *ended.ExitCode != 0 {
		t.Errorf("ended %+v", ended)
	}
	if len(ended.RanForReal) != 0 || len(ended.Notes) != 0 {
		t.Errorf("a run that is not a dry run: ran_for_real %q, notes %q; want none", ended.RanForReal, ended.Notes)
	}

	r := call(t, a.ts, "GET", fmt.Sprintf("/api/runs/%d/output?format=text", run.ID), "")
	if r.status != http.StatusOK || !strings.HasPrefix(r.header.Get("Content-Type"), "text/plain") ||
		!strings.Contains(string(r.body), "PLAY RECAP") {
		t.Errorf("output: %d %s %q", r.status, r.header.Get("Content-Type"), r.body)
	}
	wantError(t, call(t, a.ts, "GET", "/api/runs/99/output?format=text", ""), http.StatusNotFound, "run_not_found")
	wantError(t, call(t, a.ts, "GET", "/api/runs/1/output?format=html", ""), http.StatusUnprocessableEntity, "validation_error")

	failed := a.wait(t, started(t, a.start(t, `{"repository_id": 1, "playbook": "playbooks/web-only.yml", "server_ids": [1]}`)).ID)
	if failed.Status != "failed" {
		t.Errorf("web-only on a server in no group: %+v", failed)
	}

	list := func(query string) []int64 {
		t.Helper()
		r := call(t, a.ts, "GET", "/api/runs"+query, "")
		var body struct {
			Runs []json.RawMessage `json:"runs"`
		}
		if r.status != http.StatusOK || json.Unmarshal(r.body, &body) != nil || body.Runs == nil {
			t.Fatalf("list %s: %d %s", query, r.status, r.body)
		}
		ids := []int64{}
		for _, raw := range body.Runs {
			ids = append(ids, decodeRun(t, raw).ID)
		}
		return ids
	}
	for query, want := range map[string][]int64{
		"":                         {failed.ID, run.ID},
		"?status=succeeded":        {run.ID},
		"?status=running":          {},
		"?server_id=1":             {failed.ID, run.ID},
		"?server_id=2":             {},
		"?repository_id=1&limit=1": {failed.ID},
		"?repository_id=7":         {},
	} {
		if got := list(query); !slices.Equal(got, want) {
			t.Errorf("list %q: %v, want %v", query, got, want)
		}
	}
	for query, field := range map[string]string{
		"?status=done":      "status",
		"?limit=0":          "limit",
		"?limit=501":        "limit",
		"?limit=x":          "limit",
		"?server_id=0":      "server_id",
		"?repository_id=-1": "repository_id",
	} {
		e := wantError(t, call(t, a.ts, "GET", "/api/runs"+query, ""), http.StatusUnprocessableEntity, "validation_error")
		if e.Error.Details["field"] != field {
			t.Errorf("list %q: details %v, want field %s", query, e.Error.Details, field)
		}
	}
	wantError(t, call(t, a.ts, "GET", "/api/runs/99", ""), http.StatusNotFound, "run_not_found")
	wantError(t, call(t, a.ts, "GET", "/api/runs/x", ""), http.StatusNotFound, "run_not_found")
}

// Acceptance: a dry run in which every task stays dry answers
// ran_for_real [] and exactly the contract's dry-run note.
func TestDryRunCall(t *testing.T) {
	a := newRunsAPI(t)
	run := started(t, a.start(t, `{"repository_id": 1, "playbook": "playbooks/ping.yml", "server_ids": [1], "dry_run": true}`))
	if !run.DryRun || len(run.RanForReal) != 0 {
		t.Errorf("started %+v, want a dry run with ran_for_real []", run)
	}
	ended := a.wait(t, run.ID)
	const note = "Dry run: every task ran in dry-run mode. Tasks that run commands are skipped in a dry run, so this is a guide, not a guarantee."
	if ended.Status != "succeeded" || len(ended.RanForReal) != 0 || !slices.Equal(ended.Notes, []string{note}) {
		t.Errorf("ended %+v, want ran_for_real [] and the dry-run note", ended)
	}
}

// Acceptance: two start calls sent at the same moment for the same server:
// exactly one is accepted, and the other gets server_busy naming the
// server and run. While the run goes on, the server and the repository
// cannot be deleted. Once it ends, the server takes a new run.
func TestStartsAtTheSameMomentForOneServer(t *testing.T) {
	a := newRunsAPI(t)
	var (
		wg      sync.WaitGroup
		begin   = make(chan struct{})
		answers [2]response
	)
	for i := range answers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-begin
			answers[i] = a.start(t, a.waitBody("[1]"))
		}()
	}
	close(begin)
	wg.Wait()
	slices.SortFunc(answers[:], func(x, y response) int { return x.status - y.status })
	run := started(t, answers[0])
	e := wantError(t, answers[1], http.StatusConflict, "server_busy")
	busy, _ := json.Marshal(e.Error.Details["servers"])
	if want := fmt.Sprintf(`[{"id":1,"name":"this-machine","run_id":%d}]`, run.ID); string(busy) != want {
		t.Errorf("details.servers %s, want %s", busy, want)
	}
	if want := fmt.Sprintf("this-machine is in run %d.", run.ID); !strings.Contains(e.Error.Message, want) {
		t.Errorf("message %q, want it to say %q", e.Error.Message, want)
	}

	e = wantError(t, call(t, a.ts, "DELETE", "/api/servers/1", ""), http.StatusConflict, "server_busy")
	if busy, _ := json.Marshal(e.Error.Details["servers"]); !strings.Contains(string(busy), fmt.Sprintf(`"run_id":%d`, run.ID)) {
		t.Errorf("delete server: details %s", busy)
	}
	wantError(t, call(t, a.ts, "DELETE", "/api/repositories/1", ""), http.StatusConflict, "repository_busy")
	// The playbook is checked before the servers, as docs/api.md orders.
	wantError(t, a.start(t, `{"repository_id": 1, "playbook": "playbooks/nope.yml", "server_ids": [1]}`),
		http.StatusUnprocessableEntity, "playbook_not_found")

	a.letRunsEnd(t)
	if ended := a.wait(t, run.ID); ended.Status != "succeeded" {
		t.Fatalf("ended %+v", ended)
	}
	again := a.wait(t, started(t, a.start(t, a.waitBody("[1]"))).ID)
	if again.Status != "succeeded" {
		t.Errorf("the next run %+v", again)
	}
	if r := call(t, a.ts, "DELETE", "/api/repositories/1", ""); r.status != http.StatusNoContent {
		t.Errorf("delete the repository after the runs: %d %s", r.status, r.body)
	}
	if r := call(t, a.ts, "DELETE", "/api/servers/1", ""); r.status != http.StatusNoContent {
		t.Errorf("delete the server after the runs: %d %s", r.status, r.body)
	}
	// Past runs keep their results.
	if kept := a.wait(t, run.ID); len(kept.Results) != 1 || kept.Results[0].ServerName != "this-machine" {
		t.Errorf("after the deletes, run %+v", kept)
	}
}

func TestStartRunRefusals(t *testing.T) {
	a := newRunsAPI(t)
	ping := `"repository_id": 1, "playbook": "playbooks/ping.yml", "server_ids": [1]`

	// Acceptance: reserved_argument lists every offending name.
	e := wantError(t, a.start(t, `{`+ping+`, "arguments": {"ansible_user": "x", "keep": 1, "mangest_run_id": 2, "ansible_become": true}}`),
		http.StatusUnprocessableEntity, "reserved_argument")
	if names, _ := json.Marshal(e.Error.Details["names"]); string(names) != `["ansible_become","ansible_user","mangest_run_id"]` {
		t.Errorf("details.names %s", names)
	}

	// Acceptance: a playbook path that is not in the scan, including one
	// with "..", is refused with playbook_not_found.
	for _, path := range []string{
		"playbooks/missing.yml",
		"playbooks/../playbooks/ping.yml",
		"../playbooks/ping.yml",
		"./playbooks/ping.yml",
		"/playbooks/ping.yml",
		"playbooks",
		"README.md",
		"PLAYBOOKS/PING.YML",
	} {
		body := fmt.Sprintf(`{"repository_id": 1, "playbook": %q, "server_ids": [1]}`, path)
		wantError(t, a.start(t, body), http.StatusUnprocessableEntity, "playbook_not_found")
	}

	for _, tc := range []struct{ body, field string }{
		{`{"playbook": "playbooks/ping.yml", "server_ids": [1]}`, "repository_id"},
		{`{"repository_id": 1, "server_ids": [1]}`, "playbook"},
		{`{"repository_id": 1, "playbook": "playbooks/ping.yml", "server_ids": []}`, "server_ids"},
		{`{"repository_id": 1, "playbook": "playbooks/ping.yml", "server_ids": [1, 1]}`, "server_ids"},
		{`{"repository_id": 1, "playbook": "playbooks/ping.yml", "server_ids": ["1"]}`, "server_ids"},
		{`{` + ping + `, "arguments": [1]}`, "arguments"},
		{`{` + ping + `, "arguments": {"a": {"__ansible_unsafe": "x"}}}`, "arguments"},
		{`{` + ping + `, "arguments": {"n": ` + strings.Repeat("1", 4301) + `}}`, "arguments"},
		{`{` + ping + `, "tags": ["no spaces"]}`, "tags"},
		{`{` + ping + `, "timeout_seconds": 0}`, "timeout_seconds"},
		{`{` + ping + `, "dry_run": "no"}`, "dry_run"},
		// Optional fields may be left out, but null is not a value of
		// their types. Each is refused before anything is recorded.
		{`{` + ping + `, "arguments": null}`, "arguments"},
		{`{` + ping + `, "dry_run": null}`, "dry_run"},
		{`{` + ping + `, "tags": null}`, "tags"},
		{`{` + ping + `, "skip_tags": null}`, "skip_tags"},
		{`{` + ping + `, "timeout_seconds": null}`, "timeout_seconds"},
		{`{` + ping + `, "use_last_commit": null}`, "use_last_commit"},
		{`{` + ping + `, "Playbook": "x"}`, "Playbook"},
		{`{` + ping + `, "use_last": true}`, "use_last"},
	} {
		e := wantError(t, a.start(t, tc.body), http.StatusUnprocessableEntity, "validation_error")
		if e.Error.Details["field"] != tc.field {
			t.Errorf("%s: details %v, want field %s", tc.body[:min(80, len(tc.body))], e.Error.Details, tc.field)
		}
	}
	wantError(t, a.start(t, `{"repository_id": 2, "playbook": "playbooks/ping.yml", "server_ids": [1]}`), http.StatusNotFound, "repository_not_found")
	wantError(t, a.start(t, `{"repository_id": 1, "playbook": "playbooks/ping.yml", "server_ids": [1, 5]}`), http.StatusNotFound, "server_not_found")
	wantError(t, a.start(t, `[1]`), http.StatusBadRequest, "invalid_json")
	wantError(t, a.start(t, `{`), http.StatusBadRequest, "invalid_json")

	var n int
	if err := a.db.DB().QueryRow(`SELECT COUNT(*) FROM runs`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d runs recorded (%v), want none", n, err)
	}
}

// Acceptance: use_last_commit set to true lets a run start when the source
// repository has been removed, and the run records used_last_commit.
func TestUseLastCommitWhenTheSourceIsGone(t *testing.T) {
	a := newRunsAPI(t)
	commit := strings.TrimSpace(mustGit(t, a.source, "rev-parse", "HEAD"))
	if err := os.RemoveAll(a.source); err != nil {
		t.Fatal(err)
	}
	ping := `"repository_id": 1, "playbook": "playbooks/ping.yml", "server_ids": [1]`
	e := wantError(t, a.start(t, `{`+ping+`}`), http.StatusBadGateway, "sync_failed")
	if !strings.Contains(e.Error.Message, "use_last_commit") {
		t.Errorf("message %q does not offer use_last_commit", e.Error.Message)
	}
	wantError(t, a.start(t, `{`+ping+`, "use_last_commit": false}`), http.StatusBadGateway, "sync_failed")

	run := started(t, a.start(t, `{`+ping+`, "use_last_commit": true}`))
	if !run.UsedLastCommit || run.Commit != commit || len(run.Notes) != 1 || !strings.Contains(run.Notes[0], commit[:12]) {
		t.Errorf("run %+v, want used_last_commit at %s with a note", run, commit)
	}
	ended := a.wait(t, run.ID)
	if ended.Status != "succeeded" || !ended.UsedLastCommit || !slices.Equal(ended.Notes, run.Notes) {
		t.Errorf("ended %+v", ended)
	}
	// A playbook check still applies to the last commit.
	wantError(t, a.start(t, `{"repository_id": 1, "playbook": "playbooks/nope.yml", "server_ids": [1], "use_last_commit": true}`),
		http.StatusUnprocessableEntity, "playbook_not_found")
}

// A start whose run is recorded but whose Ansible cannot start answers an
// error, not 202: docs/api.md answers 202 only once Ansible has started.
// The run stays in the history, ended as failed, and frees its server.
func TestStartThatCannotLaunchAnswersAnError(t *testing.T) {
	a := newRunsAPI(t)
	// Nothing can make a run's folder in a runs folder that cannot be
	// written to.
	runsDir := filepath.Join(a.data, "runs")
	if err := os.Chmod(runsDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(runsDir, 0o700) })
	ping := `{"repository_id": 1, "playbook": "playbooks/ping.yml", "server_ids": [1]}`
	e := wantError(t, a.start(t, ping), http.StatusInternalServerError, "internal_error")
	id, _ := e.Error.Details["run_id"].(float64)
	if id < 1 || !strings.Contains(e.Error.Message, "nothing ran") || strings.Contains(e.Error.Message, a.data) {
		t.Errorf("error %+v, want the failed run's id and a plain message", e.Error)
	}
	r := call(t, a.ts, "GET", fmt.Sprintf("/api/runs/%d", int64(id)), "")
	failed := decodeRun(t, r.body)
	if r.status != http.StatusOK || failed.Status != "failed" || failed.Reason == nil || *failed.Reason != "ansible_error" ||
		failed.ExitCode != nil || failed.FinishedAt == nil || failed.Message != e.Error.Message {
		t.Errorf("the run that could not start: %d %s", r.status, r.body)
	}

	if err := os.Chmod(runsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if again := a.wait(t, started(t, a.start(t, ping)).ID); again.Status != "succeeded" {
		t.Errorf("the next run on the same server: %+v", again)
	}
}

// A sync of the repository that overlaps a run's start waits until the run
// has its files. The commit the start synced is the one it checks the
// playbook against and the one it runs, even though the overlapping sync
// brings a commit without that playbook.
func TestStartPinsTheCommitItSynced(t *testing.T) {
	var (
		once       sync.Once
		pinned     = make(chan *runsAPI, 1)
		overlapped = make(chan error, 1)
	)
	a := newRunsAPI(t, func(s *Server) {
		s.afterSync = func() {
			once.Do(func() {
				a := <-pinned
				// The source moves to a commit without ping.yml, and a sync
				// of it is tried while the start is between its sync and
				// its scan.
				for _, args := range [][]string{
					{"rm", "--quiet", "playbooks/ping.yml"},
					{"commit", "--quiet", "--message", "drop ping"},
				} {
					if _, err := repotest.Run(a.source, args...); err != nil {
						overlapped <- err
						return
					}
				}
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				_, err := a.repos.Sync(ctx, 1)
				overlapped <- err
			})
		}
	})
	pinned <- a
	first := strings.TrimSpace(mustGit(t, a.source, "rev-parse", "HEAD"))

	run := started(t, a.start(t, `{"repository_id": 1, "playbook": "playbooks/ping.yml", "server_ids": [1]}`))
	if err := <-overlapped; !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the overlapping sync returned %v, want it still waiting for the start", err)
	}
	if run.Commit != first {
		t.Errorf("the run is on commit %s, want %s, the one its start synced", run.Commit, first)
	}
	if ended := a.wait(t, run.ID); ended.Status != "succeeded" {
		t.Errorf("ended %+v, want ping.yml of the synced commit to run", ended)
	}

	repo, err := a.repos.Sync(context.Background(), 1)
	second := strings.TrimSpace(mustGit(t, a.source, "rev-parse", "HEAD"))
	if err != nil || repo.Commit != second || second == first {
		t.Fatalf("sync after the start: %+v, %v; want commit %s", repo, err, second)
	}
	wantError(t, a.start(t, `{"repository_id": 1, "playbook": "playbooks/ping.yml", "server_ids": [1]}`),
		http.StatusUnprocessableEntity, "playbook_not_found")
}

// stalledWriter is a client that stops reading: its WriteHeader holds the
// handler until resume is closed. reached is closed when it is called.
type stalledWriter struct {
	header  http.Header
	status  int
	body    strings.Builder
	reached chan struct{}
	resume  chan struct{}
}

func (w *stalledWriter) Header() http.Header { return w.header }

func (w *stalledWriter) WriteHeader(status int) {
	w.status = status
	close(w.reached)
	<-w.resume
}

func (w *stalledWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.body.WriteString(string(b))
}

// A start's answer can wait on a slow client, but the repository's pin
// does not wait with it: once Ansible has its files, a sync of the
// repository goes ahead and a delete answers repository_busy at once.
func TestStartFreesTheRepositoryBeforeItAnswers(t *testing.T) {
	a := newRunsAPI(t)
	w := &stalledWriter{header: http.Header{}, reached: make(chan struct{}), resume: make(chan struct{})}
	req := httptest.NewRequest("POST", "http://127.0.0.1/api/runs", strings.NewReader(a.waitBody("[1]")))
	req.Header.Set("Content-Type", "application/json")
	served := make(chan struct{})
	go func() {
		defer close(served)
		a.api.ServeHTTP(w, req)
	}()
	var once sync.Once
	resume := func() { once.Do(func() { close(w.resume) }) }
	// Before newRunsAPI's cleanup, which waits for the run to end.
	t.Cleanup(func() {
		resume()
		<-served
	})
	select {
	case <-w.reached:
	case <-time.After(time.Minute):
		t.Fatal("the start never answered")
	}
	if w.status != http.StatusAccepted {
		t.Fatalf("start: %d, want 202", w.status)
	}

	// within calls path and gives up after a few seconds, which a call
	// held by the start's pin would take.
	within := func(method, path string) response {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, method, a.ts.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := a.ts.Client().Do(req)
		if err != nil {
			t.Fatalf("%s %s while the start's answer waits on its client: %v", method, path, err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response{status: resp.StatusCode, header: resp.Header, body: b}
	}
	wantError(t, within("DELETE", "/api/repositories/1"), http.StatusConflict, "repository_busy")
	if r := within("POST", "/api/repositories/1/sync"); r.status != http.StatusOK {
		t.Errorf("sync while the start's answer waits: %d %s", r.status, r.body)
	}

	resume()
	<-served
	run := started(t, response{status: w.status, header: w.header, body: []byte(w.body.String())})
	a.letRunsEnd(t)
	if ended := a.wait(t, run.ID); ended.Status != "succeeded" {
		t.Errorf("ended %+v", ended)
	}
}

func mustGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := repotest.Run(dir, args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// A run's output.log or artifacts folder replaced by a link, which a
// playbook can do, is not read through: the output is an error answer and
// a download through the folder is invalid_path.
func TestOutputAndArtifactsAreNotReadThroughALink(t *testing.T) {
	a := newRunsAPI(t)
	outside := t.TempDir()
	for _, name := range []string{"secret.txt", "report.txt"} {
		if err := os.WriteFile(filepath.Join(outside, name), []byte("secret\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run := a.wait(t, started(t, a.start(t, `{"repository_id": 1, "playbook": "playbooks/ping.yml", "server_ids": [1]}`)).ID)
	for name, target := range map[string]string{
		a.runs.OutputPath(run.ID):   filepath.Join(outside, "secret.txt"),
		a.runs.ArtifactsDir(run.ID): outside,
	} {
		if err := os.RemoveAll(name); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, name); err != nil {
			t.Fatal(err)
		}
	}
	r := call(t, a.ts, "GET", fmt.Sprintf("/api/runs/%d/output?format=text", run.ID), "")
	if e := wantError(t, r, http.StatusInternalServerError, "internal_error"); strings.Contains(string(r.body), "secret") ||
		strings.Contains(e.Error.Message, a.data) {
		t.Errorf("output through a link: %s", r.body)
	}
	wantError(t, call(t, a.ts, "GET", fmt.Sprintf("/api/runs/%d/artifacts/report.txt", run.ID), ""),
		http.StatusBadRequest, "invalid_path")
	r = call(t, a.ts, "GET", fmt.Sprintf("/api/runs/%d/artifacts", run.ID), "")
	if r.status != http.StatusOK || strings.TrimSpace(string(r.body)) != `{"artifacts":[]}` {
		t.Errorf("list through a linked folder: %d %s", r.status, r.body)
	}
}

// Acceptance: a download refuses "..", an absolute path, an encoded "..",
// and a symbolic link inside artifacts that points outside it, each with
// invalid_path.
func TestArtifactCalls(t *testing.T) {
	a := newRunsAPI(t)
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := started(t, a.start(t, fmt.Sprintf(`{"repository_id": 1, "playbook": "playbooks/write.yml", "server_ids": [1], "arguments": {"outside": %q}}`, outside)))
	if ended := a.wait(t, run.ID); ended.Status == "failed" {
		r := call(t, a.ts, "GET", fmt.Sprintf("/api/runs/%d/output?format=text", run.ID), "")
		t.Fatalf("write.yml failed: %+v\n%s", ended, r.body)
	}
	base := fmt.Sprintf("/api/runs/%d/artifacts", run.ID)

	r := call(t, a.ts, "GET", base, "")
	var list struct {
		Artifacts []struct {
			Path       string `json:"path"`
			Size       int64  `json:"size"`
			ModifiedAt string `json:"modified_at"`
		} `json:"artifacts"`
	}
	dec := json.NewDecoder(strings.NewReader(string(r.body)))
	dec.DisallowUnknownFields()
	if r.status != http.StatusOK || dec.Decode(&list) != nil {
		t.Fatalf("list: %d %s", r.status, r.body)
	}
	var paths []string
	for _, art := range list.Artifacts {
		paths = append(paths, art.Path)
		if !rfc3339UTC.MatchString(art.ModifiedAt) {
			t.Errorf("modified_at %q", art.ModifiedAt)
		}
	}
	if want := []string{"report.txt", "sub/inner.txt"}; !slices.Equal(paths, want) {
		t.Errorf("listed %q, want %q", paths, want)
	}

	r = call(t, a.ts, "GET", base+"/sub/inner.txt", "")
	if r.status != http.StatusOK || string(r.body) != "inner\n" ||
		r.header.Get("Content-Type") != "application/octet-stream" ||
		r.header.Get("Content-Disposition") != `attachment; filename=inner.txt` {
		t.Errorf("download: %d %q %v", r.status, r.body, r.header)
	}

	for _, path := range []string{
		"/..",
		"/../output.log",
		"/sub/../../output.log",
		"/sub/../report.txt",
		"/%2e%2e/output.log",
		"/%2E%2E%2Foutput.log",
		"/..%2foutput.log",
		"/sub%2f..%2f..%2foutput.log",
		"//etc/hosts",
		"/%2Fetc%2Fhosts",
		"//" + urlPath(outside),
		"/escape",
		"/sub/up",
	} {
		wantError(t, call(t, a.ts, "GET", base+path, ""), http.StatusBadRequest, "invalid_path")
	}
	for _, path := range []string{"/missing.txt", "/sub", "/sub/", "/", "/report.txt/x"} {
		wantError(t, call(t, a.ts, "GET", base+path, ""), http.StatusNotFound, "artifact_not_found")
	}
	wantError(t, call(t, a.ts, "GET", "/api/runs/99/artifacts", ""), http.StatusNotFound, "run_not_found")
	wantError(t, call(t, a.ts, "GET", "/api/runs/99/artifacts/report.txt", ""), http.StatusNotFound, "run_not_found")
	wantError(t, call(t, a.ts, "DELETE", base+"/report.txt", ""), http.StatusMethodNotAllowed, "method_not_allowed")

	// S3, Small corrections: a path with an empty or "." segment is
	// not_found as JSON, with no Location, on a download too, though the
	// file it would name is there. One that leaves the folder stays
	// invalid_path, above.
	for _, path := range []string{
		base + "/sub//inner.txt",
		base + "/sub/./inner.txt",
		base + "/./report.txt",
		base + "/sub/inner.txt//",
		fmt.Sprintf("/api/runs/%d//artifacts/report.txt", run.ID),
		"/api/runs//artifacts/report.txt",
		"/api/runs/./artifacts/report.txt",
		fmt.Sprintf("/api//runs/%d/artifacts/report.txt", run.ID),
	} {
		resp, body := noRedirects(t, "GET", a.ts.URL+path, "")
		checkError(t, resp, body, http.StatusNotFound, "not_found")
		if loc := resp.Header.Get("Location"); loc != "" {
			t.Errorf("GET %s: Location %q, want none", path, loc)
		}
	}
	if resp, body := noRedirects(t, "GET", a.ts.URL+base+"/sub/inner.txt", ""); resp.StatusCode != http.StatusOK || string(body) != "inner\n" {
		t.Errorf("download: %d %q", resp.StatusCode, body)
	}
}

// urlPath writes an absolute path the way it would sit in a URL.
func urlPath(path string) string {
	return strings.TrimPrefix(filepath.ToSlash(path), "/")
}
