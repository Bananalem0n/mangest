package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mangest/internal/access"
	"mangest/internal/approvals"
	"mangest/internal/credentials"
	"mangest/internal/inventory"
	"mangest/internal/repos"
	"mangest/internal/revisions"
	"mangest/internal/runs"
	"mangest/internal/schedules"
	"mangest/internal/secrets"
	"mangest/internal/servers"
	"mangest/internal/store"
	"mangest/internal/tags"
	"mangest/internal/targets"
	"mangest/internal/tasks"
)

func doInProcess(t *testing.T, h http.Handler, method, path, body string) (int, map[string]any) {
	t.Helper()
	var reader *strings.Reader
	if body != "" {
		reader = strings.NewReader(body)
	} else {
		reader = strings.NewReader("")
	}
	req := httptest.NewRequest(method, "http://127.0.0.1:8080"+path, reader)
	req.Host = "127.0.0.1:8080"
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s %s (%d): decode %q: %v", method, path, rec.Code, rec.Body.String(), err)
		}
	}
	return rec.Code, out
}

func TestV100TaskProtectedScopingAndCredentialValueErrorField(t *testing.T) {
	ctx := context.Background()
	data := t.TempDir()
	var currentUser atomic.Int64
	currentUser.Store(store.AdminUserID)

	pack := copyRepo(t, filepath.Join("..", "..", "examples", "sample-repo-3"), nil)
	st, err := store.Open(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	credSvc, err := credentials.New(st.DB(), key)
	if err != nil {
		t.Fatal(err)
	}
	rps, err := repos.New(st.DB(), repos.Config{DataDir: data})
	if err != nil {
		t.Fatal(err)
	}
	knownHosts := filepath.Join(data, "known_hosts")
	srvs, err := servers.New(st.DB(), servers.Config{DataDir: data, KnownHostsFile: knownHosts, Files: rps, Credentials: credSvc})
	if err != nil {
		t.Fatal(err)
	}
	defer srvs.Shutdown(ctx)
	inv, err := inventory.New(st.DB(), inventory.Config{Source: rps, Servers: srvs, Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	rns, err := runs.New(st.DB(), runs.Config{DataDir: data, KnownHostsFile: knownHosts, Source: rps, Credentials: credSvc})
	if err != nil {
		t.Fatal(err)
	}
	acc := access.New(st.DB(), access.Config{
		Identify: func(*http.Request) (int64, error) { return currentUser.Load(), nil },
	})
	cfg := withPeople(st.DB(), Config{
		Version:     "1.0.0",
		Servers:     srvs,
		Repos:       rps,
		Inventory:   inv,
		Runs:        rns,
		Tasks:       tasks.New(st.DB(), tasks.Config{Scans: rps}),
		Targets:     targets.New(rps),
		Tags:        tags.New(st.DB()),
		Credentials: credSvc,
	})
	cfg.Access = acc
	srv := New(cfg)

	// Connect repository, create protected Production environment, and add a local server in Production.
	if code, body := doInProcess(t, srv, "POST", "/api/projects/1/repositories", connectBody("pack", pack)); code != http.StatusCreated {
		t.Fatalf("connect repo: %d %v", code, body)
	}
	code, envOut := doInProcess(t, srv, "POST", "/api/projects/1/environments", `{"name":"Production","protected":true}`)
	if code != http.StatusCreated {
		t.Fatalf("create env: %d %v", code, envOut)
	}
	prodEnvID := int64(envOut["id"].(float64))

	code, srvOut := doInProcess(t, srv, "POST", "/api/projects/1/servers",
		fmt.Sprintf(`{"name":"prod-local","connection":"local","groups":["web"],"environment_id":%d}`, prodEnvID))
	if code != http.StatusCreated {
		t.Fatalf("create server: %d %v", code, srvOut)
	}
	prodSrvID := int64(srvOut["id"].(float64))

	// Create a task with a required credential field 'api_token'.
	code, taskOut := doInProcess(t, srv, "POST", "/api/projects/1/tasks", `{
		"repository_id": 1,
		"playbook": "playbooks/show-values.yml",
		"name": "Secret task",
		"fields": [
			{"variable": "message", "label": "Message", "kind": "text", "required": true},
			{"variable": "api_token", "label": "API Token", "kind": "credential", "credential_kind": "secret", "required": true}
		]
	}`)
	if code != http.StatusCreated {
		t.Fatalf("create task: %d %v", code, taskOut)
	}
	tid := int64(taskOut["id"].(float64))

	// 1. Passing a nonexistent credential ID in values.api_token must report details.field = "values.api_token".
	code, errBody := doInProcess(t, srv, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/runs", tid),
		fmt.Sprintf(`{"values":{"message":"hi","api_token":9999},"server_ids":[%d],"confirm_protected":true}`, prodSrvID))
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for unknown credential id, got %d: %v", code, errBody)
	}
	errMap := errBody["error"].(map[string]any)
	detailsMap := errMap["details"].(map[string]any)
	if detailsMap["field"] != "values.api_token" {
		t.Errorf("details.field = %v, want values.api_token", detailsMap["field"])
	}

	// 2. Viewer Sari in general-viewers (may_run_protected=true) AND junior-ops (may_run_protected=false),
	// where the task is handed ONLY to junior-ops: targets must report may_run=false and POST .../runs must answer 403 environment_forbidden.
	code, uOut := doInProcess(t, srv, "POST", "/api/users", `{"email":"sari@example.test","display_name":"Sari"}`)
	if code != http.StatusCreated {
		t.Fatalf("create user: %d %v", code, uOut)
	}
	sariID := int64(uOut["id"].(float64))

	_, g1 := doInProcess(t, srv, "POST", "/api/groups", `{"name":"General viewers"}`)
	g1ID := int64(g1["id"].(float64))
	_, g2 := doInProcess(t, srv, "POST", "/api/groups", `{"name":"Junior ops"}`)
	g2ID := int64(g2["id"].(float64))

	doInProcess(t, srv, "PUT", fmt.Sprintf("/api/groups/%d/members/%d", g1ID, sariID), "")
	doInProcess(t, srv, "PUT", fmt.Sprintf("/api/groups/%d/members/%d", g2ID, sariID), "")
	doInProcess(t, srv, "PUT", fmt.Sprintf("/api/projects/1/groups/%d", g1ID), `{"role":"viewer","may_run_protected":true}`)
	doInProcess(t, srv, "PUT", fmt.Sprintf("/api/projects/1/groups/%d", g2ID), `{"role":"viewer","may_run_protected":false}`)

	if code, b := doInProcess(t, srv, "PUT", fmt.Sprintf("/api/projects/1/tasks/%d/access", tid),
		fmt.Sprintf(`{"run_access":"groups","group_ids":[%d]}`, g2ID)); code != http.StatusOK {
		t.Fatalf("set task access: %d %v", code, b)
	}

	cred, err := credSvc.Create(ctx, 1, "tok", credentials.KindSecret, "valid-secret-123")
	if err != nil {
		t.Fatal(err)
	}

	// Act as Sari.
	currentUser.Store(sariID)

	code, targetsOut := doInProcess(t, srv, "GET", fmt.Sprintf("/api/projects/1/tasks/%d/targets", tid), "")
	if code != http.StatusOK {
		t.Fatalf("GET targets as Sari: %d %v", code, targetsOut)
	}
	foundProd := false
	for _, rawSrv := range targetsOut["servers"].([]any) {
		m := rawSrv.(map[string]any)
		if int64(m["id"].(float64)) == prodSrvID {
			foundProd = true
			if m["may_run"] != false {
				t.Errorf("targets reported may_run=%v for Production server, want false", m["may_run"])
			}
		}
	}
	if !foundProd {
		t.Error("prod-local missing from targets response")
	}

	code, runErr := doInProcess(t, srv, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/runs", tid),
		fmt.Sprintf(`{"values":{"message":"hi","api_token":%d},"server_ids":[%d],"confirm_protected":true}`, cred.ID, prodSrvID))
	if code != http.StatusForbidden {
		t.Fatalf("POST task run on Production as Sari: status %d (%v), want 403", code, runErr)
	}
	if runErr["error"].(map[string]any)["code"] != "environment_forbidden" {
		t.Errorf("error code = %v, want environment_forbidden", runErr["error"])
	}
}

func TestV110ScheduledTaskRunEndToEnd(t *testing.T) {
	ctx := context.Background()
	data := t.TempDir()
	pack := copyRepo(t, filepath.Join("..", "..", "examples", "sample-repo-3"), nil)
	st, err := store.Open(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	credSvc, err := credentials.New(st.DB(), key)
	if err != nil {
		t.Fatal(err)
	}
	rps, err := repos.New(st.DB(), repos.Config{DataDir: data})
	if err != nil {
		t.Fatal(err)
	}
	knownHosts := filepath.Join(data, "known_hosts")
	srvs, err := servers.New(st.DB(), servers.Config{DataDir: data, KnownHostsFile: knownHosts, Files: rps, Credentials: credSvc})
	if err != nil {
		t.Fatal(err)
	}
	defer srvs.Shutdown(ctx)
	inv, err := inventory.New(st.DB(), inventory.Config{Source: rps, Servers: srvs, Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	rns, err := runs.New(st.DB(), runs.Config{DataDir: data, KnownHostsFile: knownHosts, Source: rps, Credentials: credSvc})
	if err != nil {
		t.Fatal(err)
	}
	defer rns.Shutdown(ctx)

	schedSvc := schedules.New(st.DB())
	cfg := withPeople(st.DB(), Config{
		Version:     "1.1.0",
		Servers:     srvs,
		Repos:       rps,
		Inventory:   inv,
		Runs:        rns,
		Tasks:       tasks.New(st.DB(), tasks.Config{Scans: rps}),
		Targets:     targets.New(rps),
		Tags:        tags.New(st.DB()),
		Credentials: credSvc,
		Schedules:   schedSvc,
	})
	cfg.Access = access.New(st.DB(), access.Config{})
	srv := New(cfg)

	if code, body := doInProcess(t, srv, "POST", "/api/projects/1/repositories", connectBody("pack", pack)); code != http.StatusCreated {
		t.Fatalf("connect repo: %d %v", code, body)
	}
	code, srvOut := doInProcess(t, srv, "POST", "/api/projects/1/servers", `{"name":"this-machine","connection":"local","groups":["web"]}`)
	if code != http.StatusCreated {
		t.Fatalf("create server: %d %v", code, srvOut)
	}
	srvID := int64(srvOut["id"].(float64))

	code, taskOut := doInProcess(t, srv, "POST", "/api/projects/1/tasks", showValuesTask)
	if code != http.StatusCreated {
		t.Fatalf("create task: %d %v", code, taskOut)
	}
	tid := int64(taskOut["id"].(float64))

	// Invalid required field value is rejected at schedule creation time.
	code, badSch := doInProcess(t, srv, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", tid),
		fmt.Sprintf(`{"name":"Bad","cron_expr":"@daily","server_ids":[%d],"values":{}}`, srvID))
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for missing required schedule value, got %d %v", code, badSch)
	}

	// Create valid schedule and force next_run_at into the past so Tick launches a real Ansible run.
	code, schOut := doInProcess(t, srv, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", tid),
		fmt.Sprintf(`{"name":"Hourly check","cron_expr":"@hourly","server_ids":[%d],"values":{"message":"scheduled-hello"}}`, srvID))
	if code != http.StatusCreated {
		t.Fatalf("create schedule: %d %v", code, schOut)
	}
	schID := int64(schOut["id"].(float64))

	// Make the hourly start due now, on time (Q4 skips one a period late),
	// so Tick launches a real Ansible run. The clock stands still meanwhile.
	now := time.Now().UTC().Truncate(time.Hour).Add(time.Minute)
	if _, err := st.DB().ExecContext(ctx, `UPDATE task_schedules SET next_run_at = ? WHERE id = ?`, now.Truncate(time.Hour).Format(time.RFC3339), schID); err != nil {
		t.Fatal(err)
	}
	schedSvc.SetClock(func() time.Time { return now })
	if err := schedSvc.Tick(ctx); err != nil {
		t.Fatalf("Tick: %v", err)
	}

	code, listOut := doInProcess(t, srv, "GET", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", tid), "")
	if code != http.StatusOK {
		t.Fatalf("list schedules: %d %v", code, listOut)
	}
	items := listOut["schedules"].([]any)
	if len(items) != 1 {
		t.Fatalf("schedules len = %d, want 1", len(items))
	}
	item := items[0].(map[string]any)
	if item["last_error"] != "" || item["last_run_id"] == nil {
		t.Fatalf("schedule after Tick = %+v", item)
	}
	runID := int64(item["last_run_id"].(float64))
	finished, err := rns.Wait(ctx, runID)
	if err != nil || finished.Status != runs.StatusSucceeded {
		t.Fatalf("scheduled run %d: %+v, %v", runID, finished, err)
	}
}

func TestV110TwoPersonApprovalGateEndToEnd(t *testing.T) {
	ctx := context.Background()
	data := t.TempDir()
	var currentUser atomic.Int64
	currentUser.Store(store.AdminUserID)

	pack := copyRepo(t, filepath.Join("..", "..", "examples", "sample-repo-3"), nil)
	st, err := store.Open(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	credSvc, err := credentials.New(st.DB(), key)
	if err != nil {
		t.Fatal(err)
	}
	rps, err := repos.New(st.DB(), repos.Config{DataDir: data})
	if err != nil {
		t.Fatal(err)
	}
	knownHosts := filepath.Join(data, "known_hosts")
	srvs, err := servers.New(st.DB(), servers.Config{DataDir: data, KnownHostsFile: knownHosts, Files: rps, Credentials: credSvc})
	if err != nil {
		t.Fatal(err)
	}
	defer srvs.Shutdown(ctx)
	inv, err := inventory.New(st.DB(), inventory.Config{Source: rps, Servers: srvs, Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	rns, err := runs.New(st.DB(), runs.Config{DataDir: data, KnownHostsFile: knownHosts, Source: rps, Credentials: credSvc})
	if err != nil {
		t.Fatal(err)
	}
	defer rns.Shutdown(ctx)

	acc := access.New(st.DB(), access.Config{
		Identify: func(*http.Request) (int64, error) { return currentUser.Load(), nil },
	})
	cfg := withPeople(st.DB(), Config{
		Version:     "1.1.0",
		Servers:     srvs,
		Repos:       rps,
		Inventory:   inv,
		Runs:        rns,
		Tasks:       tasks.New(st.DB(), tasks.Config{Scans: rps}),
		Targets:     targets.New(rps),
		Tags:        tags.New(st.DB()),
		Credentials: credSvc,
		Approvals:   approvals.New(st.DB()),
	})
	cfg.Access = acc
	if cfg.Revisions, err = revisions.New(st.DB(), data, rps); err != nil {
		t.Fatal(err)
	}
	srv := New(cfg)

	doInProcess(t, srv, "POST", "/api/projects/1/repositories", connectBody("pack", pack))
	_, envOut := doInProcess(t, srv, "POST", "/api/projects/1/environments", `{"name":"Production","protected":true,"require_approval":true}`)
	prodEnvID := int64(envOut["id"].(float64))
	_, srvOut := doInProcess(t, srv, "POST", "/api/projects/1/servers",
		fmt.Sprintf(`{"name":"prod-1","connection":"local","groups":["web"],"environment_id":%d}`, prodEnvID))
	prodSrvID := int64(srvOut["id"].(float64))
	_, taskOut := doInProcess(t, srv, "POST", "/api/projects/1/tasks", `{
		"repository_id": 1,
		"playbook": "playbooks/show-values.yml",
		"name": "Mutating deploy",
		"changes_servers": true,
		"fields": [{"variable": "message", "label": "Message", "kind": "text", "required": true}]
	}`)
	tid := int64(taskOut["id"].(float64))

	// Create second authorized operator Tono.
	_, uOut := doInProcess(t, srv, "POST", "/api/users", `{"email":"tono@example.test","display_name":"Tono"}`)
	tonoID := int64(uOut["id"].(float64))
	doInProcess(t, srv, "PUT", fmt.Sprintf("/api/projects/1/members/%d", tonoID), `{"role":"operator","may_run_protected":true}`)

	// User 1 starts task run -> queued with 409 approval_required.
	code, gateOut := doInProcess(t, srv, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/runs", tid),
		fmt.Sprintf(`{"values":{"message":"two-person-ok"},"server_ids":[%d],"confirm_protected":true}`, prodSrvID))
	if code != http.StatusConflict {
		t.Fatalf("expected 409 approval_required, got %d: %v", code, gateOut)
	}
	errObj := gateOut["error"].(map[string]any)
	if errObj["code"] != "approval_required" {
		t.Fatalf("code = %v, want approval_required", errObj["code"])
	}
	appID := int64(errObj["details"].(map[string]any)["approval_id"].(float64))

	// User 1 attempting self-approval must be refused with 409 self_approval_forbidden.
	code, selfErr := doInProcess(t, srv, "POST", fmt.Sprintf("/api/projects/1/approvals/%d/approve", appID), `{}`)
	if code != http.StatusConflict || selfErr["error"].(map[string]any)["code"] != "self_approval_forbidden" {
		t.Fatalf("self-approval = %d %v, want 409 self_approval_forbidden", code, selfErr)
	}

	// Second user Tono approves -> launches real Ansible run and returns 202 Accepted.
	currentUser.Store(tonoID)
	// docs/api-execution.md, 8.2: Tono opens the review, then approves with its token.
	_, rv := doInProcess(t, srv, "GET", fmt.Sprintf("/api/projects/1/approvals/%d/review", appID), "")
	code, appRes := doInProcess(t, srv, "POST", fmt.Sprintf("/api/projects/1/approvals/%d/approve", appID),
		fmt.Sprintf(`{"note":"Approved rollout","review_token":%q}`, rv["review_token"]))
	if code != http.StatusAccepted {
		t.Fatalf("Tono approve = %d %v, want 202", code, appRes)
	}
	runID := int64(appRes["run"].(map[string]any)["id"].(float64))
	finished, err := rns.Wait(ctx, runID)
	if err != nil || finished.Status != runs.StatusSucceeded {
		t.Fatalf("approved run %d: %+v, %v", runID, finished, err)
	}
}
