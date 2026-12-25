package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"mangest/internal/repos"
	"mangest/internal/repos/repotest"
	"mangest/internal/store"
)

// newReposAPI wires the repository calls the way the program does, with a
// new data folder, and returns the folder too.
func newReposAPI(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	svc, err := repos.New(st.DB(), repos.Config{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(New(withPeople(st.DB(), Config{Version: "x", Repos: svc})))
	t.Cleanup(ts.Close)
	return ts, dir
}

// repoJSON is the contract's repository object, decoded strictly so a
// missing or extra field shows.
type repoJSON struct {
	ID               int64   `json:"id"`
	ProjectID        int64   `json:"project_id"`
	Name             string  `json:"name"`
	URL              string  `json:"url"`
	Branch           string  `json:"branch"`
	Commit           string  `json:"commit"`
	Writable         bool    `json:"writable"`
	SyncedAt         string  `json:"synced_at"`
	CreatedAt        string  `json:"created_at"`
	SyncStatus       string  `json:"sync_status"`
	SyncError        string  `json:"sync_error"`
	SyncDetail       string  `json:"sync_detail"`
	SyncFailedAt     *string `json:"sync_failed_at"`
	TaskFiles        bool    `json:"task_files"`
	AutoTasks        bool    `json:"auto_tasks"`
	AuthCredentialID *int64  `json:"auth_credential_id"`
	// The git host's key (docs/api-slice-7.md, "The repository's git host").
	SSHHost            string `json:"ssh_host"`
	SSHPort            int    `json:"ssh_port"`
	HostKeyState       string `json:"host_key_state"`
	HostKeyType        string `json:"host_key_type"`
	HostKeyFingerprint string `json:"host_key_fingerprint"`
	// Ruling D14 (docs/api-slice-7.md, "A changed git host key").
	HostKeyConfirmedAt        *string `json:"host_key_confirmed_at"`
	HostKeyConfirmedBy        string  `json:"host_key_confirmed_by"`
	HostKeyChangedFingerprint string  `json:"host_key_changed_fingerprint"`
	HostKeyChangedType        string  `json:"host_key_changed_type"`
	HostKeyChangedAt          *string `json:"host_key_changed_at"`
	// InventoryChanges and TaskChanges are only in the answer to a sync.
	InventoryChanges *json.RawMessage `json:"inventory_changes"`
	TaskChanges      *json.RawMessage `json:"task_changes"`
	TasksMade        *json.RawMessage `json:"tasks_made"`
}

func decodeRepo(t *testing.T, r response, status int) repoJSON {
	t.Helper()
	if r.status != status {
		t.Fatalf("status %d, want %d: %s", r.status, status, r.body)
	}
	if ct := r.header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type %q", ct)
	}
	var repo repoJSON
	dec := json.NewDecoder(strings.NewReader(string(r.body)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&repo); err != nil {
		t.Fatalf("decode %s: %v", r.body, err)
	}
	checkRepoShape(t, r.body, repo)
	return repo
}

// checkRepoShape checks what the contract fixes for every repository
// object.
func checkRepoShape(t *testing.T, raw []byte, repo repoJSON) {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"id", "project_id", "name", "url", "branch", "commit", "writable", "synced_at", "created_at",
		"sync_status", "sync_error", "sync_detail", "sync_failed_at"} {
		if _, ok := fields[f]; !ok {
			t.Errorf("repository object lacks %s: %s", f, raw)
		}
	}
	if string(fields["writable"]) != "false" {
		t.Errorf("writable is %s, want false", fields["writable"])
	}
	if len(repo.Commit) != 40 {
		t.Errorf("commit %q is not a full hash", repo.Commit)
	}
	if !rfc3339UTC.MatchString(repo.SyncedAt) || !rfc3339UTC.MatchString(repo.CreatedAt) {
		t.Errorf("synced_at %q, created_at %q: want RFC 3339 in UTC", repo.SyncedAt, repo.CreatedAt)
	}
}

func connectBody(name, url string) string {
	// Existing tests connect without the playbooks' own tasks; auto tasks
	// are tested on their own (TestAutoTasks).
	b, _ := json.Marshal(map[string]any{"name": name, "url": url, "auto_tasks": false})
	return string(b)
}

func reposFolder(t *testing.T, data string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(data, "repos"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// Acceptance: connect returns the source branch's commit with writable
// false; sync returns a new commit, and the source's commit after its
// history is rewritten. repotest.Source fails the test if the source's
// refs or working tree change behind it.
func TestRepositoryCalls(t *testing.T) {
	ts, data := newReposAPI(t)
	src := repotest.NewSource(t, "main")

	repo := decodeRepo(t, call(t, ts, "POST", "/api/repositories", connectBody("ops", src.Dir)), http.StatusCreated)
	if repo.ID != 1 || repo.Name != "ops" || repo.URL != src.Dir || repo.Branch != "main" || repo.Commit != src.Head(t) {
		t.Errorf("connected %+v, source at %s", repo, src.Head(t))
	}
	if names := reposFolder(t, data); len(names) != 1 || names[0] != "1" {
		t.Errorf("repos folder holds %v, want [1]", names)
	}

	r := call(t, ts, "GET", "/api/repositories", "")
	var list struct {
		Repositories []json.RawMessage `json:"repositories"`
	}
	if err := json.Unmarshal(r.body, &list); err != nil || r.status != http.StatusOK || len(list.Repositories) != 1 {
		t.Fatalf("list: %d %s", r.status, r.body)
	}
	if got := decodeRepo(t, response{status: 200, header: r.header, body: list.Repositories[0]}, 200); got != repo {
		t.Errorf("listed %+v, want %+v", got, repo)
	}
	if got := decodeRepo(t, call(t, ts, "GET", "/api/repositories/1", ""), http.StatusOK); got != repo {
		t.Errorf("got %+v, want %+v", got, repo)
	}

	base := src.Head(t)
	next := src.Commit(t, "second")
	synced := decodeRepo(t, call(t, ts, "POST", "/api/repositories/1/sync", ""), http.StatusOK)
	if synced.Commit != next || synced.CreatedAt != repo.CreatedAt {
		t.Errorf("synced %+v, want commit %s", synced, next)
	}

	src.Git(t, "reset", "--quiet", "--hard", base)
	rewritten := src.Commit(t, "rewritten")
	synced = decodeRepo(t, call(t, ts, "POST", "/api/repositories/1/sync", ""), http.StatusOK)
	if synced.Commit != rewritten {
		t.Errorf("after the rewrite, synced to %s, want %s", synced.Commit, rewritten)
	}

	r = call(t, ts, "DELETE", "/api/repositories/1", "")
	if r.status != http.StatusNoContent || len(r.body) != 0 {
		t.Errorf("delete: %d %s", r.status, r.body)
	}
	if names := reposFolder(t, data); len(names) != 0 {
		t.Errorf("repos folder holds %v after delete", names)
	}
	wantError(t, call(t, ts, "GET", "/api/repositories/1", ""), http.StatusNotFound, "repository_not_found")
	wantError(t, call(t, ts, "POST", "/api/repositories/1/sync", ""), http.StatusNotFound, "repository_not_found")
	wantError(t, call(t, ts, "DELETE", "/api/repositories/1", ""), http.StatusNotFound, "repository_not_found")
	if r := call(t, ts, "GET", "/api/repositories", ""); strings.TrimSpace(string(r.body)) != `{"repositories":[]}` {
		t.Errorf("list after delete: %s", r.body)
	}
}

func TestConnectNamedBranchCall(t *testing.T) {
	ts, _ := newReposAPI(t)
	src := repotest.NewSource(t, "main")
	src.Git(t, "switch", "--quiet", "--create", "stable")
	want := src.Commit(t, "stable work")
	src.Git(t, "switch", "--quiet", "main")
	repo := decodeRepo(t, call(t, ts, "POST", "/api/repositories",
		`{"name": "ops", "url": "`+src.Dir+`", "branch": "stable"}`), http.StatusCreated)
	if repo.Branch != "stable" || repo.Commit != want {
		t.Errorf("connected %s at %s, want stable at %s", repo.Branch, repo.Commit, want)
	}
}

// Acceptance: sending writable is a validation_error, whatever its value.
func TestRepositoryFieldErrors(t *testing.T) {
	ts, data := newReposAPI(t)
	src := repotest.NewSource(t, "main")
	url := `"` + src.Dir + `"`
	for _, c := range []struct {
		name, body, field string
	}{
		{"writable false", `{"name": "ops", "url": ` + url + `, "writable": false}`, "writable"},
		{"writable true", `{"name": "ops", "url": ` + url + `, "writable": true}`, "writable"},
		{"writable null", `{"name": "ops", "url": ` + url + `, "writable": null}`, "writable"},
		{"no name", `{"url": ` + url + `}`, "name"},
		{"bad name", `{"name": "Ops!", "url": ` + url + `}`, "name"},
		{"name not text", `{"name": 1, "url": ` + url + `}`, "name"},
		{"no url", `{"name": "ops"}`, "url"},
		{"relative url", `{"name": "ops", "url": "ops.git"}`, "url"},
		{"url with password", `{"name": "ops", "url": "https://me:secret@example.com/ops.git"}`, "url"},
		{"url as option", `{"name": "ops", "url": "--upload-pack=touch x"}`, "url"},
		{"ext url", `{"name": "ops", "url": "ext::sh -c true"}`, "url"},
		{"url not text", `{"name": "ops", "url": ["x"]}`, "url"},
		{"bad branch", `{"name": "ops", "url": ` + url + `, "branch": "a b"}`, "branch"},
		{"null branch", `{"name": "ops", "url": ` + url + `, "branch": null}`, "branch"},
		{"unknown field", `{"name": "ops", "url": ` + url + `, "commit": "abc"}`, "commit"},
		{"field name case", `{"Name": "ops", "url": ` + url + `}`, "Name"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := wantError(t, call(t, ts, "POST", "/api/repositories", c.body), http.StatusUnprocessableEntity, "validation_error")
			if e.Error.Details["field"] != c.field {
				t.Errorf("details %v, want field %s", e.Error.Details, c.field)
			}
			if strings.Contains(e.Error.Message, "secret") {
				t.Errorf("message repeats the password: %s", e.Error.Message)
			}
		})
	}
	wantError(t, call(t, ts, "POST", "/api/repositories", `{"name": `), http.StatusBadRequest, "invalid_json")
	wantError(t, call(t, ts, "POST", "/api/repositories", `[]`), http.StatusBadRequest, "invalid_json")
	if names := reposFolder(t, data); len(names) != 0 {
		t.Errorf("repos folder holds %v after refused requests", names)
	}
}

// keys returns the field names of the JSON object raw, sorted.
func keys(t *testing.T, raw []byte) []string {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Pins the shapes docs/api.md (frozen at slice-1-frozen) fixes: the list
// is {"repositories": [...]} ordered by id; every error is exactly
// {"error": {"code", "message", "details"}} with details an object; a
// missing record is repository_not_found, a bad body invalid_json; and a
// name matches ^[a-z0-9][a-z0-9-]{0,62}$. Also: a url with a token in its
// query, or inside the data folder, is refused without echoing the token
// or touching the folder.
func TestRepositoryResponsesFollowFrozenContract(t *testing.T) {
	ts, data := newReposAPI(t)
	a := repotest.NewSource(t, "main")
	b := repotest.NewSource(t, "main")
	decodeRepo(t, call(t, ts, "POST", "/api/repositories", connectBody("ops-a", a.Dir)), http.StatusCreated)
	decodeRepo(t, call(t, ts, "POST", "/api/repositories", connectBody("ops-b", b.Dir)), http.StatusCreated)

	r := call(t, ts, "GET", "/api/repositories", "")
	if r.status != http.StatusOK || strings.Join(keys(t, r.body), ",") != "repositories" {
		t.Fatalf("list: %d %s", r.status, r.body)
	}
	var list struct {
		Repositories []repoJSON `json:"repositories"`
	}
	if err := json.Unmarshal(r.body, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Repositories) != 2 || list.Repositories[0].ID != 1 || list.Repositories[1].ID != 2 {
		t.Errorf("list %s, want ids 1 then 2", r.body)
	}

	for _, c := range []struct {
		name, method, path, body string
		status                   int
		code, field              string
	}{
		{"get missing", "GET", "/api/repositories/99", "", http.StatusNotFound, "repository_not_found", ""},
		{"sync missing", "POST", "/api/repositories/99/sync", "", http.StatusNotFound, "repository_not_found", ""},
		{"delete missing", "DELETE", "/api/repositories/99", "", http.StatusNotFound, "repository_not_found", ""},
		{"unknown route", "GET", "/api/repositories/1/nothing", "", http.StatusNotFound, "not_found", ""},
		{"malformed body", "POST", "/api/repositories", `{"name": `, http.StatusBadRequest, "invalid_json", ""},
		{"name outside the rule", "POST", "/api/repositories", connectBody("Ops.v1_Prod", a.Dir), http.StatusUnprocessableEntity, "validation_error", "name"},
		{"token in query", "POST", "/api/repositories", connectBody("ops-c", "https://example.com/ops.git?access_token=tok123"), http.StatusUnprocessableEntity, "validation_error", "url"},
		{"token in fragment", "POST", "/api/repositories", connectBody("ops-c", "https://example.com/ops.git#tok123"), http.StatusUnprocessableEntity, "validation_error", "url"},
		{"mangest's own checkout", "POST", "/api/repositories", connectBody("ops-c", filepath.Join(data, "repos", "1")), http.StatusUnprocessableEntity, "validation_error", "url"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := call(t, ts, c.method, c.path, c.body)
			e := wantError(t, r, c.status, c.code)
			if got := strings.Join(keys(t, r.body), ","); got != "error" {
				t.Errorf("top-level fields %s, want error: %s", got, r.body)
			}
			var top struct{ Error json.RawMessage }
			if err := json.Unmarshal(r.body, &top); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(keys(t, top.Error), ","); got != "code,details,message" {
				t.Errorf("error fields %s, want code, details, message: %s", got, r.body)
			}
			if c.field != "" && e.Error.Details["field"] != c.field {
				t.Errorf("details %v, want field %s", e.Error.Details, c.field)
			}
			if strings.Contains(string(r.body), "tok123") {
				t.Errorf("the response repeats the token: %s", r.body)
			}
		})
	}
	if names := reposFolder(t, data); strings.Join(names, ",") != "1,2" {
		t.Errorf("repos folder holds %v, want 1 and 2", names)
	}
}

// Acceptance: a URL that does not exist returns clone_failed with git's
// text, and leaves no folder and no record.
func TestConnectMissingRepositoryCall(t *testing.T) {
	ts, data := newReposAPI(t)
	missing := filepath.Join(t.TempDir(), "nothing-here")
	e := wantError(t, call(t, ts, "POST", "/api/repositories", connectBody("ops", missing)), http.StatusBadGateway, "clone_failed")
	output, _ := e.Error.Details["output"].(string)
	if !strings.Contains(output, "does not exist") {
		t.Errorf("details.output %q lacks git's text", output)
	}
	if strings.Contains(e.Error.Message, "fatal:") {
		t.Errorf("message carries git's raw text: %s", e.Error.Message)
	}
	if names := reposFolder(t, data); len(names) != 0 {
		t.Errorf("repos folder holds %v", names)
	}
	if r := call(t, ts, "GET", "/api/repositories", ""); strings.TrimSpace(string(r.body)) != `{"repositories":[]}` {
		t.Errorf("list: %s", r.body)
	}
}

func TestSyncFailedCall(t *testing.T) {
	ts, _ := newReposAPI(t)
	src := repotest.NewSource(t, "main")
	src.Git(t, "branch", "feature")
	before := decodeRepo(t, call(t, ts, "POST", "/api/repositories",
		`{"name": "ops", "url": "`+src.Dir+`", "branch": "feature"}`), http.StatusCreated)
	src.Git(t, "branch", "--quiet", "--delete", "feature")
	e := wantError(t, call(t, ts, "POST", "/api/repositories/1/sync", ""), http.StatusBadGateway, "sync_failed")
	if output, _ := e.Error.Details["output"].(string); !strings.Contains(output, "feature") {
		t.Errorf("details.output %q", output)
	}
	if after := decodeRepo(t, call(t, ts, "GET", "/api/repositories/1", ""), http.StatusOK); after.Commit != before.Commit ||
		after.SyncedAt != before.SyncedAt || after.SyncStatus != "sync_failed" || after.SyncError != e.Error.Message ||
		!strings.Contains(after.SyncDetail, "feature") || after.SyncFailedAt == nil {
		t.Errorf("after a failed sync the repository is %+v, was %+v", after, before)
	}
}

func TestDuplicateRepositoryName(t *testing.T) {
	ts, data := newReposAPI(t)
	src := repotest.NewSource(t, "main")
	decodeRepo(t, call(t, ts, "POST", "/api/repositories", connectBody("ops", src.Dir)), http.StatusCreated)
	e := wantError(t, call(t, ts, "POST", "/api/repositories", connectBody("ops", src.Dir)), http.StatusConflict, "name_taken")
	if !strings.Contains(e.Error.Message, "ops") {
		t.Errorf("message %q does not name the repository", e.Error.Message)
	}
	if names := reposFolder(t, data); len(names) != 1 {
		t.Errorf("repos folder holds %v, want one checkout", names)
	}
}

func TestRepositoryIDsThatNameNothing(t *testing.T) {
	ts, _ := newReposAPI(t)
	for _, id := range []string{"0", "-1", "abc", "1.5", "99", "9999999999999999999"} {
		wantError(t, call(t, ts, "GET", "/api/repositories/"+id, ""), http.StatusNotFound, "repository_not_found")
		wantError(t, call(t, ts, "POST", "/api/repositories/"+id+"/sync", ""), http.StatusNotFound, "repository_not_found")
		wantError(t, call(t, ts, "DELETE", "/api/repositories/"+id, ""), http.StatusNotFound, "repository_not_found")
	}
	wantError(t, call(t, ts, "PUT", "/api/repositories/1", ""), http.StatusMethodNotAllowed, "method_not_allowed")
}

func TestRepositoryCallsWithoutGit(t *testing.T) {
	ts, data := newReposAPI(t)
	src := repotest.NewSource(t, "main")
	t.Setenv("PATH", t.TempDir())
	e := wantError(t, call(t, ts, "POST", "/api/repositories", connectBody("ops", src.Dir)), http.StatusServiceUnavailable, "tool_missing")
	if e.Error.Details["tool"] != "git" {
		t.Errorf("details %v", e.Error.Details)
	}
	if names := reposFolder(t, data); len(names) != 0 {
		t.Errorf("repos folder holds %v", names)
	}
}

func TestRepositoryCallsWithoutService(t *testing.T) {
	ts := httptest.NewServer(New(Config{Version: "x"}))
	defer ts.Close()
	wantError(t, call(t, ts, "GET", "/api/repositories", ""), http.StatusInternalServerError, "internal_error")
}
