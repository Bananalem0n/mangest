package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"mangest/internal/access"
	"mangest/internal/approvals"
	"mangest/internal/auth"
	"mangest/internal/credentials"
	"mangest/internal/inventory"
	"mangest/internal/repos"
	"mangest/internal/revisions"
	"mangest/internal/runs"
	"mangest/internal/schedules"
	"mangest/internal/secrets"
	"mangest/internal/servers"
	"mangest/internal/standards"
	"mangest/internal/store"
	"mangest/internal/tags"
	"mangest/internal/tasks"
	"mangest/internal/webhooks"
)

// routeCall is one request the role table makes, and the role the
// contract's table "Who may call what" (docs/api-slice-2.md) gives it.
type routeCall struct {
	method, path, body string
	// needs is "" for a call anyone may make; viewer, operator or admin
	// for a call under project 1; owner; "admin anywhere" for a call an
	// owner or an admin of any project may make; "group keeper" for a
	// change to project 1's own group, which allows its admins to keep
	// groups.
	needs string
	// hidden is the code a person with no role in project 1 gets instead
	// of forbidden, for needs viewer to admin and group keeper.
	hidden string
	// allowed is the answer the contract gives once the role lets the
	// call through. The fixture's records under projects do not exist and
	// most bodies fail validation, so this is mostly the record's own
	// not-found or a validation_error.
	allowed reply
}

// reply is a response's status and error code, "" for a success.
type reply struct {
	status int
	code   string
}

var (
	reply200     = reply{http.StatusOK, ""}
	reply204     = reply{http.StatusNoContent, ""}
	replyInvalid = reply{http.StatusUnprocessableEntity, "validation_error"}
)

func replyMissing(code string) reply { return reply{http.StatusNotFound, code} }

const (
	needsOwner         = "owner"
	needsAdminAnywhere = "admin anywhere"
	needsGroupKeeper   = "group keeper"
	// needsResults is a run's results (docs/api-workspace.md, "Run
	// results"): any role reaches the route, and the run decides. The ids
	// here do not exist, so not found comes first, as for a viewer call;
	// TestRunResultsMatrix walks the rule on real runs.
	needsResults = "run results"
)

// routeFixture is what the calls of routeCalls point at: groups that exist,
// and ids that do not, so that a call the role allows answers a not-found
// or a validation_error and changes nothing the next call needs.
type routeFixture struct {
	shared, sharedToDelete, own, ownToDelete int64
	// db is the API's database, for a test that adds records of its own.
	db *sql.DB
}

// routeCalls is every call of both contracts, each at least once, with the
// answer each gives once the role lets it through. The records under
// projects are ids that do not exist; the bodies fail validation. An
// allowed call so answers without running Ansible or git.
func routeCalls(f routeFixture) []routeCall {
	const missing = 999
	project := func(method, rest, body, needs string, allowed reply) routeCall {
		return routeCall{method, "/api/projects/1" + rest, body, needs, "project_not_found", allowed}
	}
	group := func(method string, id int64, rest, body, needs string, allowed reply) routeCall {
		c := routeCall{method, fmt.Sprintf("/api/groups/%d%s", id, rest), body, needs, "", allowed}
		if needs == needsGroupKeeper {
			c.hidden = "group_not_found"
		}
		return c
	}
	m := fmt.Sprintf("/%d", missing)
	noEnvironment := replyMissing("environment_not_found")
	noSource := replyMissing("inventory_source_not_found")
	noUser := replyMissing("user_not_found")
	noGroup := replyMissing("group_not_found")
	noTask := replyMissing("task_not_found")
	calls := []routeCall{
		{"GET", "/api/health", "", "", "", reply200},
		{"GET", "/api/auth/status", "", "", "", reply200},
		{"POST", "/api/auth/setup", `{}`, "", "", replyInvalid},
		{"POST", "/api/auth/login", `{}`, "", "", replyInvalid},
		{"POST", "/api/auth/logout", "", "", "", reply204},
		{"POST", "/api/auth/password", `{}`, "", "", replyInvalid},
		{"GET", "/api/me", "", "", "", reply200},
		{"GET", "/api/projects", "", "", "", reply200},
		{"POST", "/api/projects", `{}`, needsOwner, "", replyInvalid},
		project("GET", "", "", "viewer", reply200),
		project("PATCH", "", `{"name": ""}`, "admin", replyInvalid),
		project("GET", "/iam/execution-policy", "", "admin", reply200),
		project("PUT", "/iam/execution-policy", `{}`, "admin", replyInvalid),
		project("GET", "/environments", "", "viewer", reply200),
		project("POST", "/environments", `{}`, "admin", replyInvalid),
		project("PATCH", "/environments"+m, `{"name": "x"}`, "admin", noEnvironment),
		project("DELETE", "/environments"+m, "", "admin", noEnvironment),
		project("GET", "/events", "", "viewer", reply200),
		project("POST", "/emergency-stop", `{"reason": 1}`, "operator", replyInvalid),
		project("POST", "/emergency-stop/release", `{}`, "admin", replyInvalid),
		project("GET", "/access", "", "viewer", reply200),
		project("PUT", "/members"+m, `{"role": "viewer"}`, "admin", noUser),
		project("DELETE", "/members"+m, "", "admin", noUser),
		project("PUT", "/groups"+m, `{"role": "viewer"}`, "admin", noGroup),
		project("DELETE", "/groups"+m, "", "admin", noGroup),
		project("GET", "/inventory-sources", "", "viewer", reply200),
		project("POST", "/inventory-sources", `{}`, "admin", replyInvalid),
		project("GET", "/inventory-sources"+m, "", "viewer", noSource),
		project("PATCH", "/inventory-sources"+m, `{"uses_sudo": true}`, "admin", noSource),
		project("POST", "/inventory-sources"+m+"/read", "", "operator", noSource),
		project("DELETE", "/inventory-sources"+m, "", "admin", noSource),
		project("GET", "/tasks", "", "viewer", reply200),
		project("POST", "/tasks", `{}`, "admin", replyInvalid),
		project("GET", "/tasks"+m, "", "viewer", noTask),
		project("PATCH", "/tasks"+m, `{"base_version": 1}`, "admin", noTask),
		project("POST", "/tasks"+m+"/archive", "", "admin", noTask),
		project("POST", "/tasks"+m+"/unarchive", "", "admin", noTask),
		project("GET", "/tasks"+m+"/versions", "", "viewer", noTask),
		project("GET", "/tasks"+m+"/versions/1", "", "viewer", noTask),
		project("POST", "/tasks"+m+"/versions/1/restore", "", "admin", noTask),
		project("POST", "/tasks"+m+"/runs", `{"server_ids": [1]}`, "viewer", noTask),
		project("GET", "/tasks"+m+"/recent-runs", "", "viewer", noTask),
		project("PUT", "/tasks"+m+"/access", `{"run_access": "groups", "group_ids": []}`, "admin", noTask),
		project("PUT", "/tasks"+m+"/pins", `{"pins": []}`, "admin", noTask),
		project("PUT", "/tasks"+m+"/standard", `{"standard": true}`, "admin", noTask),
		project("GET", "/standards", "", "viewer", reply200),
		project("GET", "/standards"+m+"/servers"+m+"/controls", "", "viewer", noTask),
		project("POST", "/tasks"+m+"/control-exceptions", `{}`, "admin", noTask),
		project("POST", "/tasks"+m+"/control-exceptions"+m+"/revoke", "", "admin", noTask),
		project("GET", "/tasks"+m+"/control-exceptions", "", "viewer", noTask),
		project("PUT", "/tasks"+m+"/control-references/c1", `{"references": []}`, "admin", noTask),
		project("GET", "/favorites", "", "viewer", reply200),
		project("PUT", "/favorites", `{}`, "viewer", replyInvalid),
		project("PUT", "/favorites/order", `{}`, "viewer", replyInvalid),
		project("GET", "/tasks"+m+"/presets", "", "viewer", noTask),
		project("POST", "/tasks"+m+"/presets", `{}`, "viewer", noTask),
		project("PUT", "/tasks"+m+"/presets/1", `{}`, "viewer", noTask),
		project("DELETE", "/tasks"+m+"/presets/1", "", "viewer", noTask),
		project("POST", "/servers"+m+"/facts", "", "operator", replyMissing("server_not_found")),
		project("GET", "/tasks"+m+"/file", "", "viewer", noTask),
		project("POST", "/tasks"+m+"/copy", "", "admin", noTask),
		project("GET", "/tasks"+m+"/targets", "", "viewer", noTask),
		project("PUT", "/tasks"+m+"/tags", `{"tags": []}`, "admin", noTask),
		project("GET", "/tags", "", "viewer", reply200),
		project("PUT", "/servers"+m+"/tags", `{"tags": []}`, "admin", replyMissing("server_not_found")),
		project("PUT", "/repositories"+m+"/tags", `{"tags": []}`, "admin", replyMissing("repository_not_found")),
		project("GET", "/repositories"+m+"/playbook-notes", "", "viewer", replyMissing("repository_not_found")),
		project("PUT", "/repositories"+m+"/playbook-notes", `{}`, "admin", replyMissing("repository_not_found")),
		project("GET", "/repositories"+m+"/playbook-draft?playbook=p.yml", "", "viewer", replyMissing("repository_not_found")),
		project("GET", "/credentials", "", "viewer", reply200),
		project("POST", "/credentials", `{}`, "admin", replyInvalid),
		project("GET", "/credentials"+m, "", "viewer", replyMissing("credential_not_found")),
		project("PATCH", "/credentials"+m, `{}`, "admin", replyMissing("credential_not_found")),
		project("DELETE", "/credentials"+m, "", "admin", replyMissing("credential_not_found")),
		project("GET", "/schedules", "", "viewer", reply200),
		project("GET", "/tasks"+m+"/schedules", "", "viewer", noTask),
		project("POST", "/tasks"+m+"/schedules", `{}`, "admin", noTask),
		project("PATCH", "/schedules"+m, `{}`, "admin", replyMissing("schedule_not_found")),
		project("DELETE", "/schedules"+m, "", "admin", replyMissing("schedule_not_found")),
		project("POST", "/schedules"+m+"/request-review", "", "admin", replyMissing("schedule_not_found")),
		project("GET", "/webhooks", "", "viewer", reply200),
		project("POST", "/webhooks", `{}`, "admin", replyInvalid),
		project("PATCH", "/webhooks"+m, `{}`, "admin", replyMissing("webhook_not_found")),
		project("DELETE", "/webhooks"+m, "", "admin", replyMissing("webhook_not_found")),
		project("POST", "/webhooks"+m+"/test", `{}`, "admin", replyMissing("webhook_not_found")),
		project("GET", "/approvals", "", "viewer", reply200),
		project("POST", "/approvals"+m+"/approve", `{}`, "viewer", replyMissing("approval_not_found")),
		project("POST", "/approvals"+m+"/reject", `{}`, "viewer", replyMissing("approval_not_found")),
		project("GET", "/approvals"+m+"/review", "", "viewer", replyMissing("approval_not_found")),
		project("POST", "/approvals"+m+"/revoke", `{"note": "n"}`, "admin", replyMissing("approval_not_found")),
		project("GET", "/review-queue", "", "operator", reply200),

		{"GET", "/api/users", "", needsAdminAnywhere, "", reply200},
		{"POST", "/api/users", `{}`, needsOwner, "", replyInvalid},
		{"PATCH", "/api/users" + m, `{}`, needsOwner, "", noUser},
		{"POST", "/api/users" + m + "/password", `{"password":"new-password-1"}`, needsOwner, "", noUser},
		{"GET", "/api/groups", "", needsAdminAnywhere, "", reply200},
		{"POST", "/api/groups", `{"name": ""}`, needsOwner, "", replyInvalid},
		{"POST", "/api/groups", `{"name": "", "project_id": 1}`, needsGroupKeeper, "project_not_found", replyInvalid},
		group("GET", f.shared, "", "", needsAdminAnywhere, reply200),
		group("GET", f.own, "", "", needsAdminAnywhere, reply200),
		group("PATCH", f.shared, "", `{"name": ""}`, needsOwner, replyInvalid),
		group("PATCH", f.own, "", `{"name": ""}`, needsGroupKeeper, replyInvalid),
		group("PUT", f.shared, "/members"+m, "", needsOwner, noUser),
		group("PUT", f.own, "/members"+m, "", needsGroupKeeper, noUser),
		group("DELETE", f.shared, "/members"+m, "", needsOwner, noUser),
		group("DELETE", f.own, "/members"+m, "", needsGroupKeeper, noUser),
		group("DELETE", f.sharedToDelete, "", "", needsOwner, reply204),
		group("DELETE", f.ownToDelete, "", "", needsGroupKeeper, reply204),
	}
	// The slice-1 paths mean project 1 and need what the project's do.
	noServer := replyMissing("server_not_found")
	noRepository := replyMissing("repository_not_found")
	noRun := replyMissing("run_not_found")
	for _, base := range []string{"/api/projects/1", "/api"} {
		for _, c := range []routeCall{
			{"GET", "/servers", "", "viewer", "", reply200},
			{"POST", "/servers", `{}`, "admin", "", replyInvalid},
			{"GET", "/servers" + m, "", "viewer", "", noServer},
			{"PATCH", "/servers" + m, `{"environment_id": 1}`, "admin", "", noServer},
			{"POST", "/servers" + m + "/test", "", "operator", "", noServer},
			{"POST", "/servers" + m + "/host-key-probe", "", "admin", "", noServer},
			{"POST", "/servers" + m + "/trust-host-key", "", "admin", "", noServer},
			{"DELETE", "/servers" + m, "", "admin", "", noServer},
			{"GET", "/repositories", "", "viewer", "", reply200},
			{"POST", "/repositories", `{}`, "admin", "", replyInvalid},
			{"GET", "/repositories" + m, "", "viewer", "", noRepository},
			{"POST", "/repositories" + m + "/sync", "", "operator", "", noRepository},
			{"GET", "/repositories" + m + "/scan", "", "viewer", "", noRepository},
			{"GET", "/repositories" + m + "/inventory?path=hosts.ini", "", "viewer", "", noRepository},
			{"DELETE", "/repositories" + m, "", "admin", "", noRepository},
			{"PATCH", "/repositories" + m, `{"task_files": true}`, "admin", "", noRepository},
			{"POST", "/repositories" + m + "/host-key-probe", "", "admin", "", noRepository},
			{"POST", "/repositories" + m + "/trust-host-key", "", "admin", "", noRepository},
			{"POST", "/repositories/host-key-probe", `{}`, "admin", "", replyInvalid},
			{"POST", "/repositories/trust-host-key", `{}`, "admin", "", replyInvalid},
			{"GET", "/runs", "", "viewer", "", reply200},
			{"POST", "/runs", `{}`, "operator", "", replyInvalid},
			{"GET", "/runs" + m, "", "viewer", "", noRun},
			{"POST", "/runs" + m + "/cancel", "", "viewer", "", noRun},
			{"GET", "/runs" + m + "/output", "", needsResults, "", noRun},
			{"GET", "/runs" + m + "/artifacts", "", needsResults, "", noRun},
			{"GET", "/runs" + m + "/artifacts/report.txt", "", needsResults, "", noRun},
			{"GET", "/runs" + m + "/evidence", "", "viewer", "", noRun},
		} {
			c.path = base + c.path
			c.hidden = "project_not_found"
			calls = append(calls, c)
		}
	}
	return calls
}

// persona is who a request of the role table acts as.
type persona struct {
	name  string
	role  access.Role // in project 1
	owner bool
}

var personas = []persona{
	{"viewer", access.Viewer, false},
	{"operator", access.Operator, false},
	{"project admin", access.Admin, false},
	{"owner", access.Admin, true},
	{"no role", access.None, false},
}

// verdict is what the contract's table says p gets for c: the status and
// error code, "" for a success, and for a refusal its details.needs.
type verdict struct {
	status int
	code   string
	needs  string
}

func contractSays(c routeCall, p persona) verdict {
	ok := verdict{status: c.allowed.status, code: c.allowed.code}
	refuse := func(needs string) verdict {
		return verdict{status: http.StatusForbidden, code: "forbidden", needs: needs}
	}
	hidden := verdict{status: http.StatusNotFound, code: c.hidden}
	switch c.needs {
	case "":
		return ok
	case needsOwner:
		if p.owner {
			return ok
		}
		return refuse(needsOwner)
	case needsAdminAnywhere:
		if p.owner || p.role == access.Admin {
			return ok
		}
		return refuse("admin")
	case needsGroupKeeper:
		switch {
		case p.owner:
			return ok
		case p.role == access.None:
			return hidden
		case p.role < access.Admin:
			return refuse("admin")
		}
		return ok
	case needsResults:
		c.needs = "viewer"
	}
	need, known := access.ParseRole(c.needs)
	if !known {
		panic("routeCall needs " + c.needs)
	}
	switch {
	case p.owner:
		return ok
	case p.role == access.None:
		return hidden
	case p.role < need:
		return refuse(c.needs)
	}
	return ok
}

// newRouteAPI is the whole API, every service included, with project 1
// allowing its admins to keep groups, a person for each persona and the
// groups of routeFixture.
func newRouteAPI(t *testing.T) (*Server, *httptest.Server, *actingAs, map[string]int64, routeFixture) {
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
	as := &actingAs{}
	cfg := withPeople(st.DB(), Config{Version: "x", Servers: srvs, Repos: rps, Runs: rns, Inventory: inv})
	cfg.Access = access.New(st.DB(), access.Config{Identify: as.identify})
	cfg.Auth = auth.New(st.DB(), auth.Config{Iterations: 1000})
	cfg.Tasks = tasks.New(st.DB(), tasks.Config{Scans: rps})
	cfg.Tags = tags.New(st.DB())
	cfg.Schedules = schedules.New(st.DB())
	cfg.Standards = standards.New(st.DB(), standards.Config{})
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Credentials, err = credentials.New(st.DB(), key)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Webhooks = webhooks.New(st.DB(), webhooks.Config{Credentials: cfg.Credentials})
	cfg.Approvals = approvals.New(st.DB())
	if cfg.Revisions, err = revisions.New(st.DB(), data, rps); err != nil {
		t.Fatal(err)
	}
	api := New(cfg)
	ts := httptest.NewServer(api)
	t.Cleanup(ts.Close)

	db := st.DB()
	ids := map[string]int64{"owner": store.AdminUserID}
	for _, p := range personas {
		if p.owner {
			continue
		}
		ids[p.name] = addUser(t, db, fmt.Sprintf("person%d", len(ids)))
		if p.role != access.None {
			giveRole(t, db, 1, ids[p.name], p.role.String())
		}
	}
	if _, err := db.Exec(`UPDATE projects SET admins_manage_groups = 1 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	f := routeFixture{
		shared:         insertGroup(t, db, "shared", 0),
		sharedToDelete: insertGroup(t, db, "shared-to-delete", 0),
		own:            insertGroup(t, db, "own", 1),
		ownToDelete:    insertGroup(t, db, "own-to-delete", 1),
		db:             db,
	}
	return api, ts, as, ids, f
}

// Acceptance: a table test walks every route the program has, acting as a
// viewer, an operator, a project admin, an owner and a person with no
// role, and compares the answer with the contract's table. A route that is
// not in the table fails the test.
func TestEveryRouteAsEveryRole(t *testing.T) {
	api, _, _, _, f := newRouteAPI(t)
	calls := routeCalls(f)

	// Every route registered must be reached by a call of the table, and
	// every call must reach a route.
	reached := map[string]bool{}
	for _, c := range calls {
		req := httptest.NewRequest(c.method, c.path, nil)
		_, pattern := api.mux.Handler(req)
		if !slices.Contains(api.routes, pattern) {
			t.Errorf("%s %s reaches %q, which is not a registered route", c.method, c.path, pattern)
		}
		reached[pattern] = true
	}
	for _, pattern := range api.routes {
		if !reached[pattern] {
			t.Errorf("route %q is not in the role table: add it, with the role the contract gives it", pattern)
		}
	}

	for _, p := range personas {
		t.Run(p.name, func(t *testing.T) {
			// A fresh API for each persona, so that one's allowed delete is
			// not another's group_not_found.
			_, ts, as, ids, f := newRouteAPI(t)
			as.id.Store(ids[p.name])
			for _, c := range routeCalls(f) {
				checkVerdict(t, c, contractSays(c, p), call(t, ts, c.method, c.path, c.body))
			}
		})
	}
}

func checkVerdict(t *testing.T, c routeCall, want verdict, got response) {
	t.Helper()
	var e errorJSON
	if got.status >= 400 {
		if err := json.Unmarshal(got.body, &e); err != nil {
			t.Errorf("%s %s: %d, body is not an error: %s", c.method, c.path, got.status, got.body)
			return
		}
	}
	if got.status != want.status || e.Error.Code != want.code {
		t.Errorf("%s %s: %d %q, want %d %q: %s", c.method, c.path, got.status, e.Error.Code, want.status, want.code, got.body)
		return
	}
	if want.needs != "" && e.Error.Details["needs"] != want.needs {
		t.Errorf("%s %s: details %v, want needs %s", c.method, c.path, e.Error.Details, want.needs)
	}
}
