package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mangest/internal/access"
	"mangest/internal/audit"
	"mangest/internal/people"
	"mangest/internal/projects"
	"mangest/internal/store"
)

// withPeople adds the services every call under a project needs, acting as
// user 1, to cfg.
func withPeople(db *sql.DB, cfg Config) Config {
	cfg.Access = access.New(db, access.Config{})
	cfg.Projects = projects.New(db, projects.Config{})
	cfg.People = people.New(db, people.Config{})
	cfg.Audit = audit.New(db)
	return cfg
}

// actingAs is an access.Identify a test can point at another person. A
// request with the header actAsHeader is that person's instead, so two
// people's calls can run at once.
type actingAs struct{ id atomic.Int64 }

const actAsHeader = "X-Test-Act-As"

func (a *actingAs) identify(r *http.Request) (int64, error) {
	if v := r.Header.Get(actAsHeader); v != "" {
		var id int64
		if _, err := fmt.Sscan(v, &id); err == nil {
			return id, nil
		}
	}
	return a.id.Load(), nil
}

// peopleAPI is the API with projects, environments and the trail of
// changes, and no servers, repositories or runs.
type peopleAPI struct {
	ts *httptest.Server
	db *sql.DB
	as *actingAs
}

func newPeopleAPI(t *testing.T) *peopleAPI {
	t.Helper()
	st, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	a := &peopleAPI{db: st.DB(), as: &actingAs{}}
	a.as.id.Store(store.AdminUserID)
	cfg := withPeople(st.DB(), Config{Version: "x"})
	cfg.Access = access.New(st.DB(), access.Config{Identify: a.as.identify})
	a.ts = httptest.NewServer(New(cfg))
	t.Cleanup(a.ts.Close)
	return a
}

// actAs makes every later request act as user id.
func (a *peopleAPI) actAs(id int64) { a.as.id.Store(id) }

func (a *peopleAPI) call(t *testing.T, method, path, body string) response {
	t.Helper()
	return call(t, a.ts, method, path, body)
}

// addUser adds a person who is not an owner, and returns their id.
func addUser(t *testing.T, db *sql.DB, name string) int64 {
	t.Helper()
	res, err := db.Exec(`INSERT INTO users (email, display_name, created_at) VALUES (?, ?, ?)`,
		name+"@example.test", name, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func giveRole(t *testing.T, db *sql.DB, project, user int64, role string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO project_members (project_id, user_id, role, added_by, added_at) VALUES (?, ?, ?, 1, ?)`,
		project, user, role, time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
}

// addGroup adds a shared group with members, gives it role in project, and
// returns its id.
func addGroup(t *testing.T, db *sql.DB, slug string, project int64, role string, members ...int64) int64 {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := db.Exec(`INSERT INTO user_groups (slug, name, created_by, created_at) VALUES (?, ?, 1, ?)`, slug, slug, now)
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range members {
		if _, err := db.Exec(`INSERT INTO user_group_members (group_id, user_id, added_by, added_at) VALUES (?, ?, 1, ?)`, id, m, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO project_groups (project_id, group_id, role, added_by, added_at) VALUES (?, ?, ?, 1, ?)`,
		project, id, role, now); err != nil {
		t.Fatal(err)
	}
	return id
}

type projectJSON struct {
	ID                 int64  `json:"id"`
	Slug               string `json:"slug"`
	Name               string `json:"name"`
	Description        string `json:"description"`
	AdminsManageGroups bool   `json:"admins_manage_groups"`
	Role               string `json:"role"`
	CreatedAt          string `json:"created_at"`
	// The emergency stop (docs/api-emergency-stop.md). Every project these tests
	// read has its stop off, so a pointer keeps projectJSON comparable.
	EmergencyStop *struct {
		EngagedAt     string `json:"engaged_at"`
		EngagedBy     *int64 `json:"engaged_by"`
		EngagedByName string `json:"engaged_by_name"`
		Reason        string `json:"reason"`
		Revision      int64  `json:"revision"`
	} `json:"emergency_stop"`
	EmergencyStopRevision int64 `json:"emergency_stop_revision"`
}

// decodeStrict decodes r's body into v, refusing fields v does not have,
// after checking the status.
func decodeStrict(t *testing.T, r response, status int, v any) {
	t.Helper()
	if r.status != status {
		t.Fatalf("status %d, want %d: %s", r.status, status, r.body)
	}
	dec := json.NewDecoder(strings.NewReader(string(r.body)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		t.Fatalf("decode %s: %v", r.body, err)
	}
}

func decodeProject(t *testing.T, r response, status int) projectJSON {
	t.Helper()
	var p projectJSON
	decodeStrict(t, r, status, &p)
	if !rfc3339UTC.MatchString(p.CreatedAt) {
		t.Errorf("created_at %q", p.CreatedAt)
	}
	return p
}

type environmentJSON struct {
	ID              int64  `json:"id"`
	Name            string `json:"name"`
	Protected       bool   `json:"protected"`
	RequireApproval bool   `json:"require_approval"`
	Position        int64  `json:"position"`
	// docs/api-execution.md, 8.7, 9 and 19 (proposed).
	WhileReviewPending string `json:"while_review_pending"`
	ReviewBy           string `json:"review_by"`
	PolicyVersion      int64  `json:"policy_version"`
}

func (a *peopleAPI) environments(t *testing.T, project int64) []environmentJSON {
	t.Helper()
	var out struct {
		Environments []environmentJSON `json:"environments"`
	}
	decodeStrict(t, a.call(t, "GET", fmt.Sprintf("/api/projects/%d/environments", project), ""), http.StatusOK, &out)
	return out.Environments
}

type eventJSON struct {
	ID          int64                      `json:"id"`
	At          string                     `json:"at"`
	Actor       string                     `json:"actor"`
	ActorUserID *int64                     `json:"actor_user_id"`
	Action      string                     `json:"action"`
	SubjectType string                     `json:"subject_type"`
	SubjectID   int64                      `json:"subject_id"`
	SubjectName string                     `json:"subject_name"`
	Changes     map[string]json.RawMessage `json:"changes"`
}

func events(t *testing.T, ts *httptest.Server, project int64) []eventJSON {
	t.Helper()
	var out struct {
		Events []eventJSON `json:"events"`
	}
	decodeStrict(t, call(t, ts, "GET", fmt.Sprintf("/api/projects/%d/events?limit=500", project), ""), http.StatusOK, &out)
	for _, e := range out.Events {
		if !rfc3339UTC.MatchString(e.At) || e.Changes == nil {
			t.Errorf("event %+v breaks the contract's shape", e)
		}
	}
	return out.Events
}

func actions(list []eventJSON) []string {
	out := make([]string, len(list))
	for i, e := range list {
		out[i] = e.Action
	}
	return out
}

func (a *peopleAPI) newProject(t *testing.T, name string) projectJSON {
	t.Helper()
	body, err := json.Marshal(map[string]string{"name": name})
	if err != nil {
		t.Fatal(err)
	}
	return decodeProject(t, a.call(t, "POST", "/api/projects", string(body)), http.StatusCreated)
}

// Acceptance: a new project has exactly one environment, default, not
// protected, and admins_manage_groups false.
func TestNewProjectHasOneDefaultEnvironment(t *testing.T) {
	a := newPeopleAPI(t)
	r := a.call(t, "POST", "/api/projects", `{"name": "  Field sites  ", "description": "Shops"}`)
	p := decodeProject(t, r, http.StatusCreated)
	if p.ID != 2 || p.Slug != "field-sites" || p.Name != "Field sites" || p.Description != "Shops" ||
		p.AdminsManageGroups || p.Role != "admin" {
		t.Fatalf("project %+v", p)
	}
	if loc := r.header.Get("Location"); loc != "/api/projects/2" {
		t.Errorf("Location %q", loc)
	}
	if got := a.environments(t, p.ID); len(got) != 1 || got[0].Name != "default" || got[0].Protected || got[0].Position != 0 {
		t.Fatalf("environments %+v, want one, default, not protected", got)
	}
	if got := decodeProject(t, a.call(t, "GET", "/api/projects/2", ""), http.StatusOK); got != p {
		t.Errorf("GET %+v, want %+v", got, p)
	}
	ev := events(t, a.ts, p.ID)
	if len(ev) != 1 || ev[0].Action != "project.created" || ev[0].SubjectType != "project" || ev[0].SubjectID != 2 ||
		ev[0].SubjectName != "Field sites" || ev[0].Actor != "admin" || ev[0].ActorUserID == nil || *ev[0].ActorUserID != 1 ||
		len(ev[0].Changes) != 0 {
		t.Errorf("events %+v", ev)
	}

	// Project 1 is as slice 1 left it.
	var list struct {
		Projects []projectJSON `json:"projects"`
	}
	decodeStrict(t, a.call(t, "GET", "/api/projects", ""), http.StatusOK, &list)
	if len(list.Projects) != 2 || list.Projects[0].ID != 1 || list.Projects[0].Slug != "default" || list.Projects[1].ID != 2 {
		t.Errorf("projects %+v", list.Projects)
	}
	if got := a.environments(t, 1); len(got) != 1 || got[0].Name != "default" || got[0].Protected {
		t.Errorf("project 1 environments %+v", got)
	}

	// A slug that is sent is checked, and taken is name_taken.
	wantError(t, a.call(t, "POST", "/api/projects", `{"name": "Other", "slug": "field-sites"}`), http.StatusConflict, "name_taken")
	wantError(t, a.call(t, "POST", "/api/projects", `{"name": "Other", "slug": "Field Sites"}`), http.StatusUnprocessableEntity, "validation_error")
	wantError(t, a.call(t, "POST", "/api/projects", `{"slug": "other"}`), http.StatusUnprocessableEntity, "validation_error")
	wantError(t, a.call(t, "POST", "/api/projects", `{"name": "Other", "owner": 1}`), http.StatusUnprocessableEntity, "validation_error")
	// Only a slug that is left out is made from the name. One that is sent
	// empty, or null, is refused, not replaced.
	for _, body := range []string{`{"name": "Explicit empty", "slug": ""}`, `{"name": "Explicit empty", "slug": null}`} {
		e := wantError(t, a.call(t, "POST", "/api/projects", body), http.StatusUnprocessableEntity, "validation_error")
		if e.Error.Details["field"] != "slug" {
			t.Errorf("%s: details %v", body, e.Error.Details)
		}
	}
	if got := events(t, a.ts, 2); len(got) != 1 {
		t.Errorf("refused creates left events: %v", actions(got))
	}
	decodeStrict(t, a.call(t, "GET", "/api/projects", ""), http.StatusOK, &list)
	if len(list.Projects) != 2 {
		t.Errorf("refused creates left projects %+v", list.Projects)
	}
	if got := a.newProject(t, "Explicit empty"); got.Slug != "explicit-empty" {
		t.Errorf("slug left out: %+v", got)
	}
}

func envBody(t *testing.T, name string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"name": name})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Acceptance: environment names.
func TestEnvironmentNames(t *testing.T) {
	a := newPeopleAPI(t)
	two := a.newProject(t, "Two")
	three := a.newProject(t, "Three")
	path := func(p projectJSON) string { return fmt.Sprintf("/api/projects/%d/environments", p.ID) }

	r := a.call(t, "POST", path(two), envBody(t, "  Client A, live (EU)  "))
	var env environmentJSON
	decodeStrict(t, r, http.StatusCreated, &env)
	if env.Name != "Client A, live (EU)" || env.Protected || env.Position != 1 {
		t.Fatalf("environment %+v", env)
	}
	if loc := r.header.Get("Location"); loc != fmt.Sprintf("/api/projects/2/environments/%d", env.ID) {
		t.Errorf("Location %q", loc)
	}
	before := len(events(t, a.ts, two.ID))

	e := wantError(t, a.call(t, "POST", path(two), envBody(t, "client a, LIVE (eu)")), http.StatusConflict, "name_taken")
	if e.Error.Details["field"] != "name" {
		t.Errorf("details %v", e.Error.Details)
	}
	wantError(t, a.call(t, "POST", path(two), envBody(t, "DEFAULT")), http.StatusConflict, "name_taken")
	// Case is folded for every letter, not only ASCII.
	decodeStrict(t, a.call(t, "POST", path(two), envBody(t, "Ünïcode")), http.StatusCreated, &environmentJSON{})
	before++
	wantError(t, a.call(t, "POST", path(two), envBody(t, "üNÏCODE")), http.StatusConflict, "name_taken")
	// Renaming to a taken name in another case is name_taken too.
	wantError(t, a.call(t, "PATCH", fmt.Sprintf("%s/%d", path(two), env.ID), `{"name": "Default"}`), http.StatusConflict, "name_taken")

	// The same name in another project is allowed.
	decodeStrict(t, a.call(t, "POST", path(three), envBody(t, "Client A, live (EU)")), http.StatusCreated, &environmentJSON{})

	for _, name := range []string{"", "   ", strings.Repeat("é", 61), "a\tb", "line\nbreak", "bell\a", "del\u007f", "c1\u0085"} {
		e := wantError(t, a.call(t, "POST", path(two), envBody(t, name)), http.StatusUnprocessableEntity, "validation_error")
		if e.Error.Details["field"] != "name" {
			t.Errorf("%q: details %v", name, e.Error.Details)
		}
	}
	wantError(t, a.call(t, "POST", path(two), `{"name": null}`), http.StatusUnprocessableEntity, "validation_error")
	wantError(t, a.call(t, "POST", path(two), `{"name": "x", "protected": "yes"}`), http.StatusUnprocessableEntity, "validation_error")
	wantError(t, a.call(t, "PATCH", fmt.Sprintf("%s/%d", path(two), env.ID), envBody(t, strings.Repeat("x", 61))),
		http.StatusUnprocessableEntity, "validation_error")
	if got := len(events(t, a.ts, two.ID)); got != before {
		t.Errorf("refused changes left %d events", got-before)
	}
	// 60 characters is allowed.
	decodeStrict(t, a.call(t, "POST", path(two), envBody(t, strings.Repeat("é", 60))), http.StatusCreated, &environmentJSON{})

	names := []string{}
	for _, e := range a.environments(t, two.ID) {
		names = append(names, e.Name)
	}
	if want := []string{"default", "Client A, live (EU)", "Ünïcode", strings.Repeat("é", 60)}; !slices.Equal(names, want) {
		t.Errorf("environments %q, want %q", names, want)
	}
}

func TestEnvironmentChanges(t *testing.T) {
	a := newPeopleAPI(t)
	p := a.newProject(t, "Two")
	base := fmt.Sprintf("/api/projects/%d/environments", p.ID)
	var prod environmentJSON
	decodeStrict(t, a.call(t, "POST", base, `{"name": "Production", "protected": true}`), http.StatusCreated, &prod)
	if !prod.Protected || prod.Position != 1 {
		t.Fatalf("environment %+v", prod)
	}
	var got environmentJSON
	decodeStrict(t, a.call(t, "PATCH", fmt.Sprintf("%s/%d", base, prod.ID), `{"name": "Live", "protected": false, "position": 0}`),
		http.StatusOK, &got)
	if got.ID != prod.ID || got.Name != "Live" || got.Protected || got.Position != 0 {
		t.Fatalf("changed environment %+v", got)
	}
	// Ordered by position, then id.
	if list := a.environments(t, p.ID); len(list) != 2 || list[0].Name != "default" || list[1].Name != "Live" {
		t.Errorf("environments %+v", list)
	}
	wantError(t, a.call(t, "PATCH", fmt.Sprintf("%s/%d", base, prod.ID), `{"position": -1}`), http.StatusUnprocessableEntity, "validation_error")
	wantError(t, a.call(t, "PATCH", fmt.Sprintf("%s/%d", base, prod.ID), `{"position": 1.5}`), http.StatusUnprocessableEntity, "validation_error")

	// An environment of project 1 is not found under project 2.
	wantError(t, a.call(t, "PATCH", base+"/1", `{"name": "x"}`), http.StatusNotFound, "environment_not_found")
	wantError(t, a.call(t, "DELETE", base+"/1", ""), http.StatusNotFound, "environment_not_found")
	wantError(t, a.call(t, "DELETE", base+"/x", ""), http.StatusNotFound, "environment_not_found")

	r := a.call(t, "DELETE", fmt.Sprintf("%s/%d", base, prod.ID), "")
	if r.status != http.StatusNoContent {
		t.Fatalf("delete: %d %s", r.status, r.body)
	}
	ev := events(t, a.ts, p.ID)
	if want := []string{"environment.deleted", "environment.updated", "environment.created", "project.created"}; !slices.Equal(actions(ev), want) {
		t.Fatalf("events %v, want %v", actions(ev), want)
	}
	wantChanges(t, ev[1], map[string]string{"name": `["Production","Live"]`, "protected": `[true,false]`, "position": `[1,0]`})
	if ev[0].SubjectName != "Live" || ev[0].SubjectID != prod.ID || ev[0].SubjectType != "environment" {
		t.Errorf("event %+v", ev[0])
	}
}

// Any position a PATCH accepts still lets a later POST place an
// environment last, the largest a position can be included.
func TestEnvironmentAfterTheLargestPosition(t *testing.T) {
	a := newPeopleAPI(t)
	p := a.newProject(t, "Two")
	base := fmt.Sprintf("/api/projects/%d/environments", p.ID)
	var top environmentJSON
	decodeStrict(t, a.call(t, "POST", base, envBody(t, "Top")), http.StatusCreated, &top)
	topPath := fmt.Sprintf("%s/%d", base, top.ID)
	decodeStrict(t, a.call(t, "PATCH", topPath, `{"position": 9223372036854775807}`), http.StatusOK, &top)
	if top.Position != math.MaxInt64 {
		t.Fatalf("environment %+v", top)
	}
	// One more does not fit, and is refused as any other bad position.
	wantError(t, a.call(t, "PATCH", topPath, `{"position": 9223372036854775808}`), http.StatusUnprocessableEntity, "validation_error")

	for _, name := range []string{"Next", "After"} {
		var e environmentJSON
		decodeStrict(t, a.call(t, "POST", base, envBody(t, name)), http.StatusCreated, &e)
		if e.Position != math.MaxInt64 {
			t.Errorf("%s placed at %d", name, e.Position)
		}
	}
	names := []string{}
	for _, e := range a.environments(t, p.ID) {
		names = append(names, e.Name)
	}
	if want := []string{"default", "Top", "Next", "After"}; !slices.Equal(names, want) {
		t.Errorf("environments %q, want %q", names, want)
	}

	// Below the largest, a new one goes one past the highest again.
	decodeStrict(t, a.call(t, "PATCH", topPath, `{"position": 7}`), http.StatusOK, &top)
	for _, e := range a.environments(t, p.ID) {
		if e.Name != "default" && e.Name != "Top" {
			r := a.call(t, "DELETE", fmt.Sprintf("%s/%d", base, e.ID), "")
			if r.status != http.StatusNoContent {
				t.Fatalf("delete %s: %d %s", e.Name, r.status, r.body)
			}
		}
	}
	var last environmentJSON
	decodeStrict(t, a.call(t, "POST", base, envBody(t, "Last")), http.StatusCreated, &last)
	if last.Position != 8 {
		t.Errorf("environment %+v, want position 8", last)
	}
}

func wantChanges(t *testing.T, e eventJSON, want map[string]string) {
	t.Helper()
	got := map[string]string{}
	for k, v := range e.Changes {
		got[k] = string(v)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s changes %v, want %v", e.Action, got, want)
	}
}

// Acceptance: the changes of a renamed project; a change that fails leaves
// no event.
func TestProjectRenameEvent(t *testing.T) {
	a := newPeopleAPI(t)
	p := a.newProject(t, "Field sites")
	path := fmt.Sprintf("/api/projects/%d", p.ID)
	got := decodeProject(t, a.call(t, "PATCH", path, `{"name": "Shops"}`), http.StatusOK)
	if got.Name != "Shops" || got.Slug != "field-sites" {
		t.Fatalf("project %+v", got)
	}
	ev := events(t, a.ts, p.ID)
	if len(ev) != 2 || ev[0].Action != "project.updated" || ev[0].SubjectName != "Shops" {
		t.Fatalf("events %+v", ev)
	}
	wantChanges(t, ev[0], map[string]string{"name": `["Field sites","Shops"]`})
	if ev[0].ID <= ev[1].ID {
		t.Errorf("events not newest first: %+v", ev)
	}

	// Failures change nothing and leave no event.
	wantError(t, a.call(t, "PATCH", path, `{"name": ""}`), http.StatusUnprocessableEntity, "validation_error")
	wantError(t, a.call(t, "PATCH", path, `{"name": "Ok", "description": 5}`), http.StatusUnprocessableEntity, "validation_error")
	wantError(t, a.call(t, "PATCH", path, `{"name": "Ok", "slug": "ok"}`), http.StatusUnprocessableEntity, "validation_error")
	wantError(t, a.call(t, "PATCH", path, `{"name": "Ok",`), http.StatusBadRequest, "invalid_json")
	// A change that changes nothing records nothing.
	decodeProject(t, a.call(t, "PATCH", path, `{"name": "Shops"}`), http.StatusOK)
	if got := decodeProject(t, a.call(t, "GET", path, ""), http.StatusOK); got.Name != "Shops" || got.Description != "" {
		t.Errorf("project %+v", got)
	}
	if got := events(t, a.ts, p.ID); len(got) != 2 {
		t.Errorf("events %v, want 2", actions(got))
	}

	// limit.
	var one struct {
		Events []eventJSON `json:"events"`
	}
	decodeStrict(t, a.call(t, "GET", path+"/events?limit=1", ""), http.StatusOK, &one)
	if len(one.Events) != 1 || one.Events[0].Action != "project.updated" {
		t.Errorf("limit=1: %+v", one.Events)
	}
	for _, q := range []string{"0", "501", "x", ""} {
		wantError(t, a.call(t, "GET", path+"/events?limit="+q, ""), http.StatusUnprocessableEntity, "validation_error")
	}
	// Events of one project are not in another's list.
	for _, e := range events(t, a.ts, 1) {
		t.Errorf("project 1 has event %+v", e)
	}
}

// Acceptance: admins_manage_groups is false on a new project; an owner can
// change it; a project admin who sends it is forbidden, needs owner, and
// nothing else in that request is changed.
func TestAdminsManageGroups(t *testing.T) {
	a := newPeopleAPI(t)
	p := a.newProject(t, "Field sites")
	path := fmt.Sprintf("/api/projects/%d", p.ID)
	if p.AdminsManageGroups {
		t.Fatal("a new project has admins_manage_groups true")
	}
	got := decodeProject(t, a.call(t, "PATCH", path, `{"admins_manage_groups": true}`), http.StatusOK)
	if !got.AdminsManageGroups {
		t.Fatalf("project %+v", got)
	}
	wantChanges(t, events(t, a.ts, p.ID)[0], map[string]string{"admins_manage_groups": `[false,true]`})

	admin := addUser(t, a.db, "pat")
	giveRole(t, a.db, p.ID, admin, "admin")
	a.actAs(admin)
	before := len(events(t, a.ts, p.ID))
	for _, body := range []string{
		`{"name": "Renamed", "description": "new", "admins_manage_groups": false}`,
		`{"admins_manage_groups": true}`,
		`{"name": "Renamed", "admins_manage_groups": null}`,
	} {
		e := wantError(t, a.call(t, "PATCH", path, body), http.StatusForbidden, "forbidden")
		if e.Error.Details["needs"] != "owner" {
			t.Errorf("%s: details %v", body, e.Error.Details)
		}
	}
	got = decodeProject(t, a.call(t, "GET", path, ""), http.StatusOK)
	if got.Name != "Field sites" || got.Description != "" || !got.AdminsManageGroups || got.Role != "admin" {
		t.Errorf("project after refused changes %+v", got)
	}
	if n := len(events(t, a.ts, p.ID)); n != before {
		t.Errorf("refused changes left %d events", n-before)
	}
	// The admin may change the rest.
	if got := decodeProject(t, a.call(t, "PATCH", path, `{"name": "Renamed"}`), http.StatusOK); got.Name != "Renamed" {
		t.Errorf("project %+v", got)
	}
	ev := events(t, a.ts, p.ID)[0]
	if ev.Actor != "pat" || ev.ActorUserID == nil || *ev.ActorUserID != admin {
		t.Errorf("event actor %q %v", ev.Actor, ev.ActorUserID)
	}

	// Only an owner may create a project.
	e := wantError(t, a.call(t, "POST", "/api/projects", `{"name": "Mine"}`), http.StatusForbidden, "forbidden")
	if e.Error.Details["needs"] != "owner" {
		t.Errorf("details %v", e.Error.Details)
	}
}

// call names one call under a project, and the role it needs.
type projectCall struct {
	method, path, body string
	needs              string
}

// projectCalls is every call under project, on its own path and, for
// project 1, on the slice-1 paths too.
func projectCalls(project int64) []projectCall {
	p := fmt.Sprintf("/api/projects/%d", project)
	list := []projectCall{
		{"GET", p, "", "viewer"},
		{"PATCH", p, `{"name": "x"}`, "admin"},
		{"GET", p + "/environments", "", "viewer"},
		{"POST", p + "/environments", `{"name": "x"}`, "admin"},
		{"PATCH", p + "/environments/1", `{"name": "x"}`, "admin"},
		{"DELETE", p + "/environments/1", "", "admin"},
		{"GET", p + "/events", "", "viewer"},
		{"GET", p + "/inventory-sources", "", "viewer"},
		{"POST", p + "/inventory-sources", `{"repository_id": 1, "path": "x.ini", "environment_id": 1}`, "admin"},
		{"GET", p + "/inventory-sources/1", "", "viewer"},
		{"PATCH", p + "/inventory-sources/1", `{"uses_sudo": true}`, "admin"},
		{"POST", p + "/inventory-sources/1/read", "", "operator"},
		{"DELETE", p + "/inventory-sources/1", "", "admin"},
	}
	for _, base := range []string{p, "/api"} {
		if base == "/api" && project != 1 {
			continue
		}
		list = append(list,
			projectCall{"GET", base + "/servers", "", "viewer"},
			projectCall{"POST", base + "/servers", `{"name": "x", "connection": "local"}`, "admin"},
			projectCall{"GET", base + "/servers/1", "", "viewer"},
			projectCall{"POST", base + "/servers/1/test", "", "operator"},
			projectCall{"DELETE", base + "/servers/1", "", "admin"},
			projectCall{"GET", base + "/repositories", "", "viewer"},
			projectCall{"POST", base + "/repositories", `{"name": "x", "url": "/nowhere"}`, "admin"},
			projectCall{"GET", base + "/repositories/1", "", "viewer"},
			projectCall{"POST", base + "/repositories/1/sync", "", "operator"},
			projectCall{"GET", base + "/repositories/1/scan", "", "viewer"},
			projectCall{"DELETE", base + "/repositories/1", "", "admin"},
			projectCall{"GET", base + "/runs", "", "viewer"},
			projectCall{"POST", base + "/runs", `{"repository_id": 1, "playbook": "p.yml", "server_ids": [1]}`, "operator"},
			projectCall{"GET", base + "/runs/1", "", "viewer"},
			projectCall{"POST", base + "/runs/1/cancel", "", "viewer"}, // the person who started a run may cancel it (docs/api-slice-3.md, "Cancel")
			projectCall{"GET", base + "/runs/1/output?format=text", "", "viewer"},
			projectCall{"GET", base + "/runs/1/artifacts", "", "viewer"},
			projectCall{"GET", base + "/runs/1/artifacts/report.txt", "", "viewer"},
		)
	}
	return list
}

var roleRank = map[string]int{"viewer": 1, "operator": 2, "admin": 3}

// Acceptance: acting as a person with no role, every call under a project
// answers project_not_found; a viewer's changing call and an operator's
// call that needs admin answer forbidden with details.needs.
func TestRolesUnderAProject(t *testing.T) {
	a := newPeopleAPI(t)
	two := a.newProject(t, "Two")
	nobody := addUser(t, a.db, "nobody")
	viewer := addUser(t, a.db, "viewer")
	operator := addUser(t, a.db, "operator")
	giveRole(t, a.db, 1, viewer, "viewer")
	giveRole(t, a.db, two.ID, viewer, "viewer")
	giveRole(t, a.db, 1, operator, "operator")
	giveRole(t, a.db, two.ID, operator, "operator")
	// A role in another project gives none here.
	giveRole(t, a.db, two.ID, nobody, "admin")

	for _, project := range []int64{1, two.ID} {
		for _, c := range projectCalls(project) {
			if project == two.ID {
				// nobody is an admin of project 2.
				break
			}
			a.actAs(nobody)
			wantError(t, a.call(t, c.method, c.path, c.body), http.StatusNotFound, "project_not_found")
		}
		for _, who := range []struct {
			id   int64
			role string
		}{{viewer, "viewer"}, {operator, "operator"}} {
			a.actAs(who.id)
			for _, c := range projectCalls(project) {
				if roleRank[who.role] >= roleRank[c.needs] {
					continue
				}
				e := wantError(t, a.call(t, c.method, c.path, c.body), http.StatusForbidden, "forbidden")
				if e.Error.Details["needs"] != c.needs {
					t.Errorf("%s %s as %s: details %v, want needs %s", c.method, c.path, who.role, e.Error.Details, c.needs)
				}
			}
			if got := decodeProject(t, a.call(t, "GET", fmt.Sprintf("/api/projects/%d", project), ""), http.StatusOK); got.Role != who.role {
				t.Errorf("role %q, want %q", got.Role, who.role)
			}
		}
	}
	// A project that does not exist, and an id that is not one.
	a.actAs(1)
	for _, path := range []string{"/api/projects/99", "/api/projects/99/servers", "/api/projects/x/runs", "/api/projects/0/events",
		"/api/projects/99/runs/1/artifacts/report.txt"} {
		wantError(t, a.call(t, "GET", path, ""), http.StatusNotFound, "project_not_found")
	}
	if got := len(events(t, a.ts, 1)); got != 0 {
		t.Errorf("refused calls left %d events in project 1", got)
	}
}

type meJSON struct {
	User struct {
		ID          int64  `json:"id"`
		Email       string `json:"email"`
		DisplayName string `json:"display_name"`
		IsOwner     bool   `json:"is_owner"`
		Disabled    bool   `json:"disabled"`
		CreatedAt   string `json:"created_at"`
	} `json:"user"`
	Projects []struct {
		ID   int64  `json:"id"`
		Slug string `json:"slug"`
		Name string `json:"name"`
		Role string `json:"role"`
	} `json:"projects"`
}

func (a *peopleAPI) me(t *testing.T) meJSON {
	t.Helper()
	var me meJSON
	decodeStrict(t, a.call(t, "GET", "/api/me", ""), http.StatusOK, &me)
	return me
}

// Acceptance: own viewer plus a group's operator is an operator; a
// disabled person has no role.
func TestRoleResolution(t *testing.T) {
	a := newPeopleAPI(t)
	two := a.newProject(t, "Two")

	me := a.me(t)
	if me.User.ID != 1 || me.User.Email != "admin@localhost" || me.User.DisplayName != "admin" || !me.User.IsOwner ||
		me.User.Disabled || !rfc3339UTC.MatchString(me.User.CreatedAt) {
		t.Errorf("me %+v", me.User)
	}
	if len(me.Projects) != 2 || me.Projects[0].ID != 1 || me.Projects[0].Slug != "default" || me.Projects[0].Role != "admin" ||
		me.Projects[1].ID != two.ID || me.Projects[1].Role != "admin" {
		t.Errorf("me projects %+v", me.Projects)
	}

	mixed := addUser(t, a.db, "mixed")
	giveRole(t, a.db, two.ID, mixed, "viewer")
	addGroup(t, a.db, "ops", two.ID, "operator", mixed)
	a.actAs(mixed)
	if got := decodeProject(t, a.call(t, "GET", "/api/projects/2", ""), http.StatusOK); got.Role != "operator" {
		t.Errorf("role %q, want operator", got.Role)
	}
	me = a.me(t)
	if len(me.Projects) != 1 || me.Projects[0].ID != two.ID || me.Projects[0].Role != "operator" || me.User.IsOwner {
		t.Errorf("me %+v", me)
	}
	// The operator role, from the group, does not reach an admin's call.
	if r := a.call(t, "POST", "/api/projects/2/environments", `{"name": "x"}`); r.status != http.StatusForbidden {
		t.Errorf("operator created an environment: %d %s", r.status, r.body)
	}

	disabled := addUser(t, a.db, "gone")
	giveRole(t, a.db, two.ID, disabled, "admin")
	addGroup(t, a.db, "gone-group", two.ID, "admin", disabled)
	if _, err := a.db.Exec(`UPDATE users SET disabled_at = ? WHERE id = ?`, time.Now().UTC().Format(time.RFC3339), disabled); err != nil {
		t.Fatal(err)
	}
	a.actAs(disabled)
	wantError(t, a.call(t, "GET", "/api/projects/2", ""), http.StatusNotFound, "project_not_found")
	me = a.me(t)
	if !me.User.Disabled || len(me.Projects) != 0 {
		t.Errorf("me %+v", me)
	}
	var list struct {
		Projects []projectJSON `json:"projects"`
	}
	decodeStrict(t, a.call(t, "GET", "/api/projects", ""), http.StatusOK, &list)
	if list.Projects == nil || len(list.Projects) != 0 {
		t.Errorf("projects %s", a.call(t, "GET", "/api/projects", "").body)
	}
}
