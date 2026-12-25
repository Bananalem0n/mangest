package api

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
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
	"mangest/internal/tasks"
	"mangest/internal/webhooks"
)

// approvalAPI is a project whose one environment, default, is protected
// and requires a second person (docs/api-slice-7.md). This machine is
// server 1 in it, and task 1 runs show-values.yml and changes servers.
//
// The people, by the names the contract's "Who may approve" uses:
// requester (operator, may_run_protected), viewer, operator (no
// may_run_protected), protected (operator with may_run_protected), admin,
// and the owner (user 1).
type approvalAPI struct {
	*taskAPI
	srv    *Server
	sched  *schedules.Service
	apps   *approvals.Service
	revs   *revisions.Store
	creds  *credentials.Service
	task   int64
	server int64
	people map[string]int64
	// cfg is what x.srv was made from, so a test can start mangest again
	// over the same data (restart).
	cfg Config
}

func newApprovalAPI(t *testing.T) *approvalAPI {
	t.Helper()
	ctx := context.Background()
	a := &taskAPI{as: &actingAs{}, data: t.TempDir()}
	a.as.id.Store(store.AdminUserID)
	a.pack = copyRepo(t, filepath.Join("..", "..", "examples", "sample-repo-3"), nil)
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
	rns, err := runs.New(st.DB(), runs.Config{DataDir: a.data, KnownHostsFile: knownHosts, Source: rps, SeeHostKeys: srvs.SeeHostKeys})
	if err != nil {
		t.Fatal(err)
	}
	a.runs = rns
	x := &approvalAPI{taskAPI: a, sched: schedules.New(st.DB()), apps: approvals.New(st.DB()), people: map[string]int64{"owner": store.AdminUserID}}
	cfg := withPeople(st.DB(), Config{Version: "x", Servers: srvs, Repos: rps, Runs: rns, Inventory: inv})
	cfg.Access = access.New(st.DB(), access.Config{Identify: a.as.identify})
	cfg.Tasks = tasks.New(st.DB(), tasks.Config{Scans: rps})
	cfg.Schedules = x.sched
	cfg.Approvals = x.apps
	revs, err := revisions.New(st.DB(), a.data, rps)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Revisions = revs
	x.revs = revs
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	if x.creds, err = credentials.New(st.DB(), key); err != nil {
		t.Fatal(err)
	}
	cfg.Credentials = x.creds
	whs := webhooks.New(st.DB(), webhooks.Config{Credentials: x.creds, PublicURL: "https://mangest.example.test",
		LookupIP: func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
		}})
	t.Cleanup(func() { _ = whs.Shutdown(context.Background()) })
	cfg.Webhooks = whs
	x.cfg = cfg
	x.srv = New(cfg)
	a.ts = httptest.NewServer(x.srv)
	t.Cleanup(a.ts.Close)
	t.Cleanup(func() { a.waitAll(t) })

	a.want(t, "POST", "/api/projects/1/repositories", connectBody("pack", a.pack), http.StatusCreated)
	srv := a.want(t, "POST", "/api/projects/1/servers", `{"name": "this-machine", "connection": "local"}`, http.StatusCreated)
	x.server = id(srv["id"])
	a.want(t, "PATCH", "/api/projects/1/environments/1", `{"protected": true, "require_approval": true}`, http.StatusOK)
	task := a.want(t, "POST", "/api/projects/1/tasks", `{"repository_id": 1, "playbook": "playbooks/show-values.yml", "name": "Show values",
		"changes_servers": true, "fields": [{"variable": "message", "label": "Message", "kind": "text", "required": true}]}`, http.StatusCreated)
	x.task = id(task["id"])

	db := st.DB()
	for _, p := range []struct {
		name, role string
		protected  bool
	}{
		{"requester", "operator", true},
		{"viewer", "viewer", false},
		{"operator", "operator", false},
		{"protected", "operator", true},
		{"admin", "admin", false},
	} {
		uid := addUser(t, db, p.name)
		giveRole(t, db, 1, uid, p.role)
		if _, err := db.Exec(`UPDATE project_members SET may_run_protected = ? WHERE project_id = 1 AND user_id = ?`, p.protected, uid); err != nil {
			t.Fatal(err)
		}
		x.people[p.name] = uid
	}
	return x
}

// actAs makes the next calls as the person named.
func (x *approvalAPI) actAs(t *testing.T, name string) {
	t.Helper()
	uid, ok := x.people[name]
	if !ok {
		t.Fatalf("no person %q", name)
	}
	x.as.id.Store(uid)
}

func (x *approvalAPI) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := x.db.DB().QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// D1: a custom run that is not a dry run and touches a server in a
// require_approval environment is refused, and no request is made.
func TestApprovalCustomRunIsRefused(t *testing.T) {
	x := newApprovalAPI(t)
	x.actAs(t, "requester")
	body := fmt.Sprintf(`{"repository_id": 1, "playbook": "playbooks/show-values.yml", "server_ids": [%d], "arguments": {"message": "bypass"}, "confirm_protected": true}`, x.server)
	e := x.refused(t, "POST", "/api/projects/1/runs", body, http.StatusConflict, "approval_required")
	details, _ := e["details"].(obj)
	if details == nil || details["approval_id"] != nil || jsonText(details["environments"]) != `["default"]` {
		t.Errorf("details = %v, want approval_id null and environments [default]", e["details"])
	}
	if n := x.count(t, `SELECT count(*) FROM runs`); n != 0 {
		t.Errorf("%d runs started, want none", n)
	}
	if n := x.count(t, `SELECT count(*) FROM run_approvals`); n != 0 {
		t.Errorf("%d approval requests made, want none", n)
	}

	// Without confirm_protected the earlier step answers first.
	x.refused(t, "POST", "/api/projects/1/runs", fmt.Sprintf(`{"repository_id": 1, "playbook": "playbooks/show-values.yml", "server_ids": [%d], "arguments": {"message": "x"}}`, x.server),
		http.StatusUnprocessableEntity, "confirmation_needed")

	// A dry run of the same playbook on the same server is refused too
	// (D11; TestR2D11CustomDryRunIsRefused).
	x.refused(t, "POST", "/api/projects/1/runs", fmt.Sprintf(`{"repository_id": 1, "playbook": "playbooks/show-values.yml", "server_ids": [%d], "arguments": {"message": "dry"}, "dry_run": true}`, x.server),
		http.StatusConflict, "approval_required")
}

// Row 21 of docs/api-slice-7.md: require_approval is always in the
// environment object, false included.
func TestEnvironmentAlwaysSaysRequireApproval(t *testing.T) {
	a := newTaskAPI(t, nil)
	envs := a.want(t, "GET", "/api/projects/1/environments", "", http.StatusOK)
	first := envs["environments"].([]any)[0].(obj)
	if v, ok := first["require_approval"]; !ok || v != false {
		t.Errorf("environment = %v, want require_approval false", first)
	}
}

// ask makes the requester ask for a run of the task with message, and
// returns the request's id.
func (x *approvalAPI) ask(t *testing.T, message string) int64 {
	t.Helper()
	x.actAs(t, "requester")
	e := x.refused(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/runs", x.task),
		fmt.Sprintf(`{"values": {"message": %q}, "server_ids": [%d], "confirm_protected": true}`, message, x.server),
		http.StatusConflict, "approval_required")
	return id(e["details"].(obj)["approval_id"])
}

func (x *approvalAPI) approval(t *testing.T, appID int64) obj {
	t.Helper()
	for _, a := range x.want(t, "GET", "/api/projects/1/approvals", "", http.StatusOK)["approvals"].([]any) {
		if id(a.(obj)["id"]) == appID {
			return a.(obj)
		}
	}
	t.Fatalf("no approval %d", appID)
	return nil
}

// The approved run is started by the asker; the approver is on the
// approval and is the actor of task.run_approved.
func TestApprovedRunIsTheAskers(t *testing.T) {
	x := newApprovalAPI(t)
	appID := x.ask(t, "approve me")
	x.actAs(t, "admin")
	out := x.want(t, "POST", fmt.Sprintf("/api/projects/1/approvals/%d/approve", appID), x.reviewedBody(t, appID, "checked the servers"), http.StatusAccepted)
	run, app := out["run"].(obj), out["approval"].(obj)
	if id(run["started_by_user_id"]) != x.people["requester"] || run["started_by"] != "requester" {
		t.Errorf("run started by %v (%v), want the requester %d", run["started_by_user_id"], run["started_by"], x.people["requester"])
	}
	if app["status"] != "approved" || id(app["decided_by"]) != x.people["admin"] || app["note"] != "checked the servers" || id(app["run_id"]) != id(run["id"]) {
		t.Errorf("approval = %v", app)
	}
	if got := x.waitRun(t, id(run["id"])); got["status"] != "succeeded" {
		t.Errorf("approved run ended %v", got["status"])
	}
	if n := x.count(t, `SELECT count(*) FROM audit_events WHERE action = 'task.run_approved' AND actor_user_id = ?`, x.people["admin"]); n != 1 {
		t.Errorf("task.run_approved by the approver: %d events, want 1", n)
	}
	e := x.refused(t, "POST", fmt.Sprintf("/api/projects/1/approvals/%d/approve", appID), `{}`, http.StatusConflict, "approval_not_pending")
	if d, _ := e["details"].(obj); d == nil || d["status"] != "approved" {
		t.Errorf("approval_not_pending details = %v, want status approved", e["details"])
	}
}

// A request pins the task's version; approving after the task changed
// is task_changed with the version now, and nothing starts.
func TestApprovingAChangedTaskIsRefused(t *testing.T) {
	x := newApprovalAPI(t)
	appID := x.ask(t, "approve me")
	app := x.approval(t, appID)
	if app["kind"] != "run" || id(app["task_version"]) != 1 || id(app["current_task_version"]) != 1 || app["dry_run"] != false {
		t.Errorf("approval = %v, want kind run at task version 1", app)
	}
	if x.ask(t, "approve me") != appID {
		t.Error("asking again for the same run made a second request")
	}
	x.actAs(t, "owner")
	task := x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/tasks/%d", x.task), `{"base_version": 1, "summary": "edited while a request waits"}`, http.StatusOK)
	x.actAs(t, "admin")
	e := x.refused(t, "POST", fmt.Sprintf("/api/projects/1/approvals/%d/approve", appID), `{}`, http.StatusConflict, "task_changed")
	if d, _ := e["details"].(obj); d == nil || d["version"] != task["version"] {
		t.Errorf("task_changed details = %v, want version %v", e["details"], task["version"])
	}
	if app := x.approval(t, appID); app["status"] != "pending" || app["current_task_version"] != task["version"] {
		t.Errorf("after refusal: %v, want pending with the new current version", app)
	}
	if n := x.count(t, `SELECT count(*) FROM runs`); n != 0 {
		t.Errorf("%d runs started, want none", n)
	}
}

// D3: an expired request is listed under ?status=expired and cannot be
// approved.
func TestExpiredRequests(t *testing.T) {
	x := newApprovalAPI(t)
	appID := x.ask(t, "too late")
	if _, err := x.db.DB().Exec(`UPDATE run_approvals SET created_at = '2026-01-01T00:00:00Z', expires_at = '2026-01-02T00:00:00Z' WHERE id = ?`, appID); err != nil {
		t.Fatal(err)
	}
	list := x.want(t, "GET", "/api/projects/1/approvals?status=expired", "", http.StatusOK)["approvals"].([]any)
	if len(list) != 1 || id(list[0].(obj)["id"]) != appID || list[0].(obj)["status"] != "expired" {
		t.Errorf("expired requests = %v", list)
	}
	x.actAs(t, "admin")
	e := x.refused(t, "POST", fmt.Sprintf("/api/projects/1/approvals/%d/approve", appID), `{}`, http.StatusConflict, "approval_not_pending")
	if d, _ := e["details"].(obj); d == nil || d["status"] != "expired" {
		t.Errorf("details = %v, want status expired", e["details"])
	}
	x.refused(t, "GET", "/api/projects/1/approvals?status=old", "", http.StatusUnprocessableEntity, "validation_error")
}

// An asker who lost the right to run the task is not run for: the request
// stays pending (requester_forbidden).
func TestApprovingForAnAskerWhoLostTheRight(t *testing.T) {
	x := newApprovalAPI(t)
	appID := x.ask(t, "approve me")
	if _, err := x.db.DB().Exec(`UPDATE project_members SET role = 'viewer' WHERE project_id = 1 AND user_id = ?`, x.people["requester"]); err != nil {
		t.Fatal(err)
	}
	x.actAs(t, "admin")
	x.refused(t, "POST", fmt.Sprintf("/api/projects/1/approvals/%d/approve", appID), `{}`, http.StatusConflict, "requester_forbidden")
	if app := x.approval(t, appID); app["status"] != "pending" {
		t.Errorf("status = %v, want pending", app["status"])
	}
	if n := x.count(t, `SELECT count(*) FROM runs`); n != 0 {
		t.Errorf("%d runs started, want none", n)
	}
}

// Q5: who may approve, reject and withdraw a request, by role.
func TestWhoMayDecideARequest(t *testing.T) {
	x := newApprovalAPI(t)
	for _, c := range []struct {
		who, verb   string
		status      int
		code        string // error code, or the request's status after
		needsOpRole bool
	}{
		{"viewer", "approve", http.StatusForbidden, "forbidden", true},
		{"operator", "approve", http.StatusForbidden, "environment_forbidden", false},
		{"requester", "approve", http.StatusConflict, "self_approval_forbidden", false},
		{"protected", "approve", http.StatusAccepted, "approved", false},
		{"admin", "approve", http.StatusAccepted, "approved", false},
		{"owner", "approve", http.StatusConflict, "self_approval_forbidden", false}, // saved version 1 (D12)
		{"viewer", "reject", http.StatusForbidden, "forbidden", true},
		{"operator", "reject", http.StatusForbidden, "environment_forbidden", false},
		{"protected", "reject", http.StatusOK, "rejected", false},
		{"admin", "reject", http.StatusOK, "rejected", false},
		{"requester", "reject", http.StatusOK, "cancelled", false},
	} {
		t.Run(c.who+" "+c.verb, func(t *testing.T) {
			appID := x.ask(t, c.who+" "+c.verb)
			x.actAs(t, c.who)
			path := fmt.Sprintf("/api/projects/1/approvals/%d/%s", appID, c.verb)
			if c.status >= 400 {
				e := x.refused(t, "POST", path, `{}`, c.status, c.code)
				if d, _ := e["details"].(obj); c.needsOpRole && (d == nil || d["needs"] != "operator") {
					t.Errorf("details = %v, want needs operator", e["details"])
				}
				if app := x.approval(t, appID); app["status"] != "pending" {
					t.Errorf("after refusal: status %v, want pending", app["status"])
				}
				return
			}
			body := `{}`
			if c.verb == "approve" {
				body = x.reviewedBody(t, appID)
			}
			out := x.want(t, "POST", path, body, c.status)
			app := out
			if c.verb == "approve" {
				app = out["approval"].(obj)
				x.waitRun(t, id(out["run"].(obj)["id"]))
			}
			if app["status"] != c.code || id(app["decided_by"]) != x.people[c.who] {
				t.Errorf("approval = %v, want %s by %s", app, c.code, c.who)
			}
		})
	}
}

// due makes schedule sch due now, on time, and lets the scheduler look
// once. The scheduler's clock stands still while it looks, so a start in
// the last second of a minute is not found a period late (Q4).
func (x *approvalAPI) due(t *testing.T, sch int64) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Minute).Add(30 * time.Second)
	if _, err := x.db.DB().Exec(`UPDATE task_schedules SET next_run_at = ? WHERE id = ?`, now.Truncate(time.Minute).Format(time.RFC3339), sch); err != nil {
		t.Fatal(err)
	}
	x.sched.SetClock(func() time.Time { return now })
	defer x.sched.SetClock(time.Now)
	if err := x.sched.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func (x *approvalAPI) schedule(t *testing.T, sch int64) obj {
	t.Helper()
	for _, s := range x.want(t, "GET", "/api/projects/1/schedules", "", http.StatusOK)["schedules"].([]any) {
		if id(s.(obj)["id"]) == sch {
			return s.(obj)
		}
	}
	t.Fatalf("no schedule %d", sch)
	return nil
}

// D2: a schedule into a require_approval environment waits for a
// second person's approval, once; until then no start runs.
func TestScheduleWaitsForApproval(t *testing.T) {
	x := newApprovalAPI(t)
	x.actAs(t, "owner")
	sch := x.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", x.task),
		fmt.Sprintf(`{"name": "Every minute", "cron_expr": "* * * * *", "server_ids": [%d], "values": {"message": "scheduled"}}`, x.server), http.StatusCreated)
	schID := id(sch["id"])
	approval, _ := sch["approval"].(obj)
	if approval == nil || approval["status"] != "pending" || approval["approval_id"] == nil || sch["next_run_at"] != nil {
		t.Fatalf("saved schedule = %v, want approval pending and no next start", sch)
	}
	appID := id(approval["approval_id"])
	app := x.approval(t, appID)
	if app["kind"] != "schedule" || app["status"] != "pending" || app["schedule_id"] == nil || id(app["schedule_id"]) != schID ||
		app["schedule_name"] != "Every minute" || id(app["requested_by"]) != store.AdminUserID || id(app["task_version"]) != 1 {
		t.Errorf("request = %v", app)
	}

	// Even when due, a schedule waiting for approval starts nothing.
	x.due(t, schID)
	if n := x.count(t, `SELECT count(*) FROM runs`); n != 0 {
		t.Fatalf("%d runs started while the approval was pending, want none", n)
	}

	x.refused(t, "POST", fmt.Sprintf("/api/projects/1/approvals/%d/approve", appID), `{}`, http.StatusConflict, "self_approval_forbidden")
	x.actAs(t, "admin")
	out := x.want(t, "POST", fmt.Sprintf("/api/projects/1/approvals/%d/approve", appID), x.reviewedBody(t, appID), http.StatusOK)
	got, saved := out["approval"].(obj), out["schedule"].(obj)
	if got["kind"] != "schedule" || got["status"] != "approved" || id(got["decided_by"]) != x.people["admin"] {
		t.Errorf("approval = %v", got)
	}
	if a, _ := saved["approval"].(obj); a == nil || a["status"] != "approved" || id(a["decided_by"]) != x.people["admin"] || saved["next_run_at"] == nil {
		t.Errorf("schedule after approval = %v, want approved with a next start", saved)
	}
	if n := x.count(t, `SELECT count(*) FROM audit_events WHERE action = 'task.run_approved' AND actor_user_id = ?`, x.people["admin"]); n != 1 {
		t.Errorf("task.run_approved by the approver: %d events, want 1", n)
	}

	// Approved, it starts as the person it runs as.
	x.due(t, schID)
	s := x.schedule(t, schID)
	if s["last_run_id"] == nil || s["last_error"] != "" {
		t.Fatalf("schedule after its start = %v", s)
	}
	run := x.waitRun(t, id(s["last_run_id"]))
	if run["status"] != "succeeded" || id(run["started_by_user_id"]) != store.AdminUserID {
		t.Errorf("scheduled run = %v %v, want succeeded, started by the owner", run["status"], run["started_by_user_id"])
	}

	// Renaming keeps the approval; any other edit asks again.
	x.actAs(t, "owner")
	s = x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/schedules/%d", schID), `{"name": "Every minute, renamed"}`, http.StatusOK)
	if s["approval"].(obj)["status"] != "approved" || s["next_run_at"] == nil {
		t.Errorf("renamed = %v, want still approved", s)
	}
	s = x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/schedules/%d", schID), `{"values": {"message": "changed"}}`, http.StatusOK)
	again := s["approval"].(obj)
	if again["status"] != "pending" || again["approval_id"] == nil || id(again["approval_id"]) == appID || s["next_run_at"] != nil {
		t.Errorf("values changed = %v, want a new pending request", s)
	}
	x.due(t, schID)
	if n := x.count(t, `SELECT count(*) FROM runs`); n != 1 {
		t.Errorf("%d runs, want only the approved one", n)
	}

	// Deleting the schedule withdraws its pending request.
	x.want(t, "DELETE", fmt.Sprintf("/api/projects/1/schedules/%d", schID), "", http.StatusNoContent)
	if app := x.approval(t, id(again["approval_id"])); app["status"] != "cancelled" {
		t.Errorf("request of a deleted schedule = %v, want cancelled", app["status"])
	}
}

// Owner ruling 4C (docs/api-execution.md, 6.2, replacing D2's "waits
// again"): an approved schedule whose task changed keeps running the
// version approved, never the new one, and the new version waits as a
// candidate for a second person. M7: approval still describes the
// revision in force, with a next start.
func TestApprovedScheduleKeepsItsRevisionAfterTheTaskChanged(t *testing.T) {
	x := newApprovalAPI(t)
	sch := x.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", x.task),
		fmt.Sprintf(`{"name": "Nightly", "cron_expr": "@daily", "server_ids": [%d], "values": {"message": "night"}}`, x.server), http.StatusCreated)
	schID, appID := id(sch["id"]), id(sch["approval"].(obj)["approval_id"])
	x.actAs(t, "admin")
	x.want(t, "POST", fmt.Sprintf("/api/projects/1/approvals/%d/approve", appID), x.reviewedBody(t, appID), http.StatusOK)
	x.actAs(t, "owner")
	x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/tasks/%d", x.task), `{"base_version": 1, "summary": "a new version"}`, http.StatusOK)

	x.due(t, schID)
	if n := x.count(t, `SELECT count(*) FROM runs WHERE task_version <> 1 OR task_version IS NULL`); n != 0 {
		t.Fatalf("%d runs of a version no one approved", n)
	}
	if n := x.count(t, `SELECT count(*) FROM runs WHERE task_version = 1 AND approval_id = ? AND handed_at IS NOT NULL`, appID); n != 1 {
		t.Fatalf("%d runs of the approved version under its approval, want 1", n)
	}
	s := x.schedule(t, schID)
	a := s["approval"].(obj)
	if a["status"] != "approved" || id(a["approval_id"]) != appID || id(a["task_version"]) != 1 || s["next_run_at"] == nil || s["newer_content"] != true {
		t.Fatalf("schedule after the task changed = %v, want still approved for version 1, with a next start", s)
	}
	cand, _ := s["revision"].(obj)["candidate"].(obj)
	if cand == nil || cand["status"] != "pending" || id(cand["task_version"]) != 2 {
		t.Fatalf("revision = %v, want a pending candidate for version 2", s["revision"])
	}
	newApp := x.approval(t, id(cand["approval_id"]))
	if id(newApp["requested_by"]) != store.AdminUserID || newApp["kind"] != "schedule" || newApp["role"] != "candidate" {
		t.Errorf("candidate = %v, want a schedule candidate asked by the editor of version 2", newApp)
	}

	// Refused, the candidate goes and is not asked again for the same
	// content; the revision in force keeps running.
	x.actAs(t, "admin")
	x.want(t, "POST", fmt.Sprintf("/api/projects/1/approvals/%d/reject", id(cand["approval_id"])), `{}`, http.StatusOK)
	x.waitAll(t)
	x.due(t, schID)
	if n := x.count(t, `SELECT count(*) FROM runs WHERE task_version = 1`); n != 2 {
		t.Errorf("%d runs of version 1, want 2", n)
	}
	if n := x.count(t, `SELECT count(*) FROM run_approvals WHERE role = 'candidate'`); n != 1 {
		t.Errorf("%d candidates, want the one refused only", n)
	}
	if n := x.count(t, `SELECT count(*) FROM runs WHERE task_version = 2`); n != 0 {
		t.Errorf("%d runs of version 2, which no one approved", n)
	}
}

// The role check comes before the body is read; a note is at most 500
// characters.
func TestDecisionBody(t *testing.T) {
	x := newApprovalAPI(t)
	appID := x.ask(t, "body")
	x.actAs(t, "viewer")
	x.refused(t, "POST", fmt.Sprintf("/api/projects/1/approvals/%d/approve", appID), `{"bogus": 1}`, http.StatusForbidden, "forbidden")
	x.refused(t, "POST", fmt.Sprintf("/api/projects/1/approvals/%d/reject", appID), `{"bogus": 1}`, http.StatusForbidden, "forbidden")
	x.actAs(t, "admin")
	long := fmt.Sprintf(`{"note": %q}`, strings.Repeat("n", 501))
	e := x.refused(t, "POST", fmt.Sprintf("/api/projects/1/approvals/%d/reject", appID), long, http.StatusUnprocessableEntity, "validation_error")
	if e["details"].(obj)["field"] != "note" {
		t.Errorf("details = %v, want field note", e["details"])
	}
	x.refused(t, "POST", "/api/projects/1/approvals/999/approve", `{}`, http.StatusNotFound, "approval_not_found")
	if app := x.approval(t, appID); app["status"] != "pending" {
		t.Errorf("status = %v, want pending", app["status"])
	}
}
