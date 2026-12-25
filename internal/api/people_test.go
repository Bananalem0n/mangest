package api

import (
	"database/sql"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// insertGroup adds a group with no people, shared when project is 0, and
// returns its id.
func insertGroup(t *testing.T, db *sql.DB, slug string, project int64) int64 {
	t.Helper()
	var owner any
	if project != 0 {
		owner = project
	}
	res, err := db.Exec(`INSERT INTO user_groups (slug, name, created_by, created_at, project_id) VALUES (?, ?, 1, ?, ?)`,
		slug, slug, time.Now().UTC().Format(time.RFC3339), owner)
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

type userJSON struct {
	ID          int64  `json:"id"`
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
	IsOwner     bool   `json:"is_owner"`
	Disabled    bool   `json:"disabled"`
	CreatedAt   string `json:"created_at"`
}

type groupJSON struct {
	ID          int64      `json:"id"`
	ProjectID   *int64     `json:"project_id"`
	Slug        string     `json:"slug"`
	Name        string     `json:"name"`
	Description string     `json:"description"`
	MemberCount int        `json:"member_count"`
	Members     []userJSON `json:"members"`
	Projects    []struct {
		ID   int64  `json:"id"`
		Slug string `json:"slug"`
		Name string `json:"name"`
		Role string `json:"role"`
	} `json:"projects"`
	CreatedAt string `json:"created_at"`
}

type accessJSON struct {
	People []struct {
		User            userJSON `json:"user"`
		Role            string   `json:"role"`
		OwnRole         *string  `json:"own_role"`
		MayRunProtected bool     `json:"may_run_protected"`
		Groups          []struct {
			ID              int64  `json:"id"`
			Name            string `json:"name"`
			Role            string `json:"role"`
			MayRunProtected bool   `json:"may_run_protected"`
		} `json:"groups"`
	} `json:"people"`
	Groups []struct {
		ID              int64  `json:"id"`
		ProjectID       *int64 `json:"project_id"`
		Slug            string `json:"slug"`
		Name            string `json:"name"`
		Description     string `json:"description"`
		MemberCount     int    `json:"member_count"`
		Role            string `json:"role"`
		MayRunProtected bool   `json:"may_run_protected"`
	} `json:"groups"`
}

func decodeGroup(t *testing.T, r response, status int) groupJSON {
	t.Helper()
	var g groupJSON
	decodeStrict(t, r, status, &g)
	if !rfc3339UTC.MatchString(g.CreatedAt) || g.Members == nil || g.Projects == nil {
		t.Errorf("group %s", r.body)
	}
	return g
}

func (a *peopleAPI) access(t *testing.T, project int64) accessJSON {
	t.Helper()
	var out accessJSON
	decodeStrict(t, a.call(t, "GET", fmt.Sprintf("/api/projects/%d/access", project), ""), http.StatusOK, &out)
	return out
}

func (a *peopleAPI) groups(t *testing.T, query string) []groupJSON {
	t.Helper()
	var out struct {
		Groups []groupJSON `json:"groups"`
	}
	decodeStrict(t, a.call(t, "GET", "/api/groups"+query, ""), http.StatusOK, &out)
	for _, g := range out.Groups {
		if g.Members != nil || g.Projects != nil {
			t.Errorf("the list of groups holds members or projects: %+v", g)
		}
	}
	return out.Groups
}

// roleIn is the role the acting person has in project, or "" for none.
func (a *peopleAPI) roleIn(t *testing.T, project int64) string {
	t.Helper()
	r := a.call(t, "GET", fmt.Sprintf("/api/projects/%d", project), "")
	if r.status == http.StatusNotFound {
		return ""
	}
	return decodeProject(t, r, http.StatusOK).Role
}

func wantForbidden(t *testing.T, r response, needs string) {
	t.Helper()
	if e := wantError(t, r, http.StatusForbidden, "forbidden"); e.Error.Details["needs"] != needs {
		t.Errorf("details %v, want needs %s", e.Error.Details, needs)
	}
}

func groupPath(id int64) string { return fmt.Sprintf("/api/groups/%d", id) }

func memberPath(group, user int64) string {
	return fmt.Sprintf("/api/groups/%d/members/%d", group, user)
}

// Acceptance: an email is stored in lower case, and the same email in
// another case is name_taken. No call takes or returns a password.
func TestUsers(t *testing.T) {
	a := newPeopleAPI(t)
	var u userJSON
	decodeStrict(t, a.call(t, "POST", "/api/users", `{"email": "Sari.Dewi@Example.TEST", "display_name": " Sari Dewi "}`), http.StatusCreated, &u)
	if u.ID != 2 || u.Email != "sari.dewi@example.test" || u.DisplayName != "Sari Dewi" || u.IsOwner || u.Disabled || !rfc3339UTC.MatchString(u.CreatedAt) {
		t.Errorf("user %+v", u)
	}
	e := wantError(t, a.call(t, "POST", "/api/users", `{"email": "SARI.dewi@example.test", "display_name": "Other"}`), http.StatusConflict, "name_taken")
	if e.Error.Details["field"] != "email" {
		t.Errorf("details %v", e.Error.Details)
	}
	for _, body := range []string{
		`{"display_name": "x"}`,
		`{"email": "no-at", "display_name": "x"}`,
		`{"email": "a@b@c", "display_name": "x"}`,
		`{"email": "@b", "display_name": "x"}`,
		`{"email": "a b@c", "display_name": "x"}`,
		`{"email": "` + strings.Repeat("a", 250) + `@b.cd", "display_name": "x"}`,
		`{"email": "x@y"}`,
		`{"email": "x@y", "display_name": "` + strings.Repeat("n", 81) + `"}`,
		`{"email": "x@y", "display_name": "x", "password": "secret"}`,
		`{"email": "x@y", "display_name": "x", "is_owner": "yes"}`,
	} {
		wantError(t, a.call(t, "POST", "/api/users", body), http.StatusUnprocessableEntity, "validation_error")
	}

	var owner userJSON
	decodeStrict(t, a.call(t, "POST", "/api/users", `{"email": "boss@example.test", "display_name": "Boss", "is_owner": true}`), http.StatusCreated, &owner)
	if !owner.IsOwner {
		t.Errorf("user %+v", owner)
	}
	decodeStrict(t, a.call(t, "PATCH", fmt.Sprintf("/api/users/%d", u.ID), `{"display_name": "Sari", "disabled": true}`), http.StatusOK, &u)
	if u.DisplayName != "Sari" || !u.Disabled || u.Email != "sari.dewi@example.test" {
		t.Errorf("user %+v", u)
	}
	wantError(t, a.call(t, "PATCH", fmt.Sprintf("/api/users/%d", u.ID), `{"email": "new@example.test"}`), http.StatusUnprocessableEntity, "validation_error")
	wantError(t, a.call(t, "PATCH", "/api/users/99", `{"disabled": true}`), http.StatusNotFound, "user_not_found")
	wantError(t, a.call(t, "PATCH", "/api/users/x", `{}`), http.StatusNotFound, "user_not_found")

	var list struct {
		Users []userJSON `json:"users"`
	}
	decodeStrict(t, a.call(t, "GET", "/api/users", ""), http.StatusOK, &list)
	if len(list.Users) != 3 || list.Users[0].ID != 1 || list.Users[1].ID != u.ID || list.Users[2].ID != owner.ID || !list.Users[1].Disabled {
		t.Errorf("users %+v", list.Users)
	}
	// Changes to users belong to no project.
	if ev := events(t, a.ts, 1); len(ev) != 0 {
		t.Errorf("project 1 has events %+v", ev)
	}
	var n int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM audit_events WHERE project_id IS NULL AND subject_type = 'user'`).Scan(&n); err != nil || n != 3 {
		t.Errorf("%d user events, %v; want 3", n, err)
	}
}

// Acceptance: disabling the only owner, or removing their owner mark, is
// last_owner.
func TestLastOwner(t *testing.T) {
	a := newPeopleAPI(t)
	for _, body := range []string{`{"is_owner": false}`, `{"disabled": true}`, `{"is_owner": false, "disabled": false}`} {
		wantError(t, a.call(t, "PATCH", "/api/users/1", body), http.StatusConflict, "last_owner")
	}
	// A disabled owner is no owner who can act.
	var gone userJSON
	decodeStrict(t, a.call(t, "POST", "/api/users", `{"email": "gone@example.test", "display_name": "Gone", "is_owner": true}`), http.StatusCreated, &gone)
	decodeStrict(t, a.call(t, "PATCH", fmt.Sprintf("/api/users/%d", gone.ID), `{"disabled": true}`), http.StatusOK, &gone)
	wantError(t, a.call(t, "PATCH", "/api/users/1", `{"is_owner": false}`), http.StatusConflict, "last_owner")

	var next userJSON
	decodeStrict(t, a.call(t, "POST", "/api/users", `{"email": "next@example.test", "display_name": "Next", "is_owner": true}`), http.StatusCreated, &next)
	var me userJSON
	decodeStrict(t, a.call(t, "PATCH", "/api/users/1", `{"is_owner": false}`), http.StatusOK, &me)
	if me.IsOwner {
		t.Errorf("user %+v", me)
	}
	a.actAs(next.ID)
	wantError(t, a.call(t, "PATCH", fmt.Sprintf("/api/users/%d", next.ID), `{"disabled": true}`), http.StatusConflict, "last_owner")
	if u := a.me(t).User; !u.IsOwner || u.Disabled {
		t.Errorf("me %+v", u)
	}
}

// Acceptance: a project admin who is not the owner may give a group a role
// in their project, and gets forbidden (needs owner) on creating a shared
// group, adding a person to one, creating a user and creating a project.
func TestProjectAdminIsNoOwner(t *testing.T) {
	a := newPeopleAPI(t)
	admin := addUser(t, a.db, "pat")
	sari := addUser(t, a.db, "sari")
	giveRole(t, a.db, 1, admin, "admin")
	shared := decodeGroup(t, a.call(t, "POST", "/api/groups", `{"name": "Field technicians"}`), http.StatusCreated)
	if shared.ProjectID != nil || shared.Slug != "field-technicians" || shared.MemberCount != 0 {
		t.Errorf("group %+v", shared)
	}

	a.actAs(admin)
	var acc accessJSON
	decodeStrict(t, a.call(t, "PUT", fmt.Sprintf("/api/projects/1/groups/%d", shared.ID), `{"role": "viewer"}`), http.StatusOK, &acc)
	if len(acc.Groups) != 1 || acc.Groups[0].ID != shared.ID || acc.Groups[0].Role != "viewer" || acc.Groups[0].ProjectID != nil {
		t.Errorf("access %+v", acc)
	}
	ev := events(t, a.ts, 1)[0]
	if ev.Action != "group.added" || ev.SubjectType != "group" || ev.SubjectID != shared.ID || ev.SubjectName != "Field technicians" || ev.Actor != "pat" {
		t.Errorf("event %+v", ev)
	}
	wantChanges(t, ev, map[string]string{"role": `[null,"viewer"]`})

	wantForbidden(t, a.call(t, "POST", "/api/groups", `{"name": "Mine"}`), "owner")
	wantForbidden(t, a.call(t, "POST", "/api/groups", `{"name": "Mine", "project_id": null}`), "owner")
	wantForbidden(t, a.call(t, "PUT", memberPath(shared.ID, sari), ""), "owner")
	wantForbidden(t, a.call(t, "DELETE", memberPath(shared.ID, sari), ""), "owner")
	wantForbidden(t, a.call(t, "PATCH", groupPath(shared.ID), `{"name": "x"}`), "owner")
	wantForbidden(t, a.call(t, "DELETE", groupPath(shared.ID), ""), "owner")
	wantForbidden(t, a.call(t, "POST", "/api/users", `{"email": "x@example.test", "display_name": "x"}`), "owner")
	wantForbidden(t, a.call(t, "PATCH", fmt.Sprintf("/api/users/%d", sari), `{"display_name": "x"}`), "owner")
	wantForbidden(t, a.call(t, "POST", "/api/projects", `{"name": "Mine"}`), "owner")
	// The admin may read users and groups, to choose whom to give a role.
	if r := a.call(t, "GET", "/api/users", ""); r.status != http.StatusOK {
		t.Errorf("users: %d %s", r.status, r.body)
	}
	if g := decodeGroup(t, a.call(t, "GET", groupPath(shared.ID), ""), http.StatusOK); len(g.Projects) != 1 || g.Projects[0].Role != "viewer" {
		t.Errorf("group %+v", g)
	}
}

// Acceptance: delegation off, on, and off again, for an admin who is not
// the owner.
func TestDelegatedGroups(t *testing.T) {
	a := newPeopleAPI(t)
	field := a.newProject(t, "Field")
	other := a.newProject(t, "Other")
	admin := addUser(t, a.db, "pat")
	sari := addUser(t, a.db, "sari")
	giveRole(t, a.db, field.ID, admin, "admin")
	giveRole(t, a.db, other.ID, admin, "operator")
	ownBody := fmt.Sprintf(`{"name": "Night shift", "project_id": %d}`, field.ID)
	kept := decodeGroup(t, a.call(t, "POST", "/api/groups", fmt.Sprintf(`{"name": "Day shift", "project_id": %d}`, field.ID)), http.StatusCreated)
	if kept.ProjectID == nil || *kept.ProjectID != field.ID {
		t.Errorf("group %+v", kept)
	}
	shared := decodeGroup(t, a.call(t, "POST", "/api/groups", `{"name": "Everyone"}`), http.StatusCreated)
	otherGroup := decodeGroup(t, a.call(t, "POST", "/api/groups", fmt.Sprintf(`{"name": "Other crew", "project_id": %d}`, other.ID)), http.StatusCreated)
	decodeProject(t, a.call(t, "PATCH", fmt.Sprintf("/api/projects/%d", other.ID), `{"admins_manage_groups": true}`), http.StatusOK)

	// Off.
	a.actAs(admin)
	wantForbidden(t, a.call(t, "POST", "/api/groups", ownBody), "owner")
	wantForbidden(t, a.call(t, "PATCH", groupPath(kept.ID), `{"name": "x"}`), "owner")
	wantForbidden(t, a.call(t, "DELETE", groupPath(kept.ID), ""), "owner")
	wantForbidden(t, a.call(t, "PUT", memberPath(kept.ID, sari), ""), "owner")
	wantForbidden(t, a.call(t, "DELETE", memberPath(kept.ID, sari), ""), "owner")

	// On.
	a.actAs(1)
	decodeProject(t, a.call(t, "PATCH", fmt.Sprintf("/api/projects/%d", field.ID), `{"admins_manage_groups": true}`), http.StatusOK)
	a.actAs(admin)
	mine := decodeGroup(t, a.call(t, "POST", "/api/groups", ownBody), http.StatusCreated)
	if mine.ProjectID == nil || *mine.ProjectID != field.ID || mine.Slug != "night-shift" {
		t.Errorf("group %+v", mine)
	}
	if g := decodeGroup(t, a.call(t, "PATCH", groupPath(mine.ID), `{"name": "Late shift", "description": "after 22:00"}`), http.StatusOK); g.Name != "Late shift" || g.Slug != "night-shift" || g.Description != "after 22:00" {
		t.Errorf("group %+v", g)
	}
	for range 2 {
		if r := a.call(t, "PUT", memberPath(mine.ID, sari), ""); r.status != http.StatusNoContent {
			t.Fatalf("add: %d %s", r.status, r.body)
		}
	}
	if g := decodeGroup(t, a.call(t, "GET", groupPath(mine.ID), ""), http.StatusOK); g.MemberCount != 1 || len(g.Members) != 1 || g.Members[0].ID != sari {
		t.Errorf("group %+v", g)
	}
	for range 2 {
		if r := a.call(t, "DELETE", memberPath(mine.ID, sari), ""); r.status != http.StatusNoContent {
			t.Fatalf("remove: %d %s", r.status, r.body)
		}
	}
	wantError(t, a.call(t, "PUT", memberPath(mine.ID, 99), ""), http.StatusNotFound, "user_not_found")
	// Its own group, given a role in its own project, by its admin.
	decodeStrict(t, a.call(t, "PUT", fmt.Sprintf("/api/projects/%d/groups/%d", field.ID, kept.ID), `{"role": "operator"}`), http.StatusOK, new(accessJSON))
	if r := a.call(t, "PUT", memberPath(kept.ID, sari), ""); r.status != http.StatusNoContent {
		t.Fatalf("add: %d %s", r.status, r.body)
	}
	if r := a.call(t, "DELETE", groupPath(mine.ID), ""); r.status != http.StatusNoContent {
		t.Fatalf("delete: %d %s", r.status, r.body)
	}
	wantError(t, a.call(t, "GET", groupPath(mine.ID), ""), http.StatusNotFound, "group_not_found")
	var actions []string
	for _, e := range events(t, a.ts, field.ID) {
		if e.SubjectType == "group" && e.SubjectID == mine.ID {
			actions = append(actions, e.Action)
		}
	}
	if want := []string{"group.deleted", "group.person_removed", "group.person_added", "group.updated", "group.created"}; !slices.Equal(actions, want) {
		t.Errorf("events %v, want %v", actions, want)
	}
	// Still not a shared group, and not a group of a project where the
	// admin is only an operator.
	wantForbidden(t, a.call(t, "POST", "/api/groups", `{"name": "Mine"}`), "owner")
	wantForbidden(t, a.call(t, "PATCH", groupPath(shared.ID), `{"name": "x"}`), "owner")
	wantForbidden(t, a.call(t, "PUT", memberPath(shared.ID, sari), ""), "owner")
	wantForbidden(t, a.call(t, "POST", "/api/groups", fmt.Sprintf(`{"name": "x", "project_id": %d}`, other.ID)), "admin")
	wantForbidden(t, a.call(t, "PATCH", groupPath(otherGroup.ID), `{"name": "x"}`), "admin")
	wantForbidden(t, a.call(t, "PUT", memberPath(otherGroup.ID, sari), ""), "admin")
	wantForbidden(t, a.call(t, "DELETE", groupPath(otherGroup.ID), ""), "admin")
	// A project that does not exist, or where the admin has no role.
	wantError(t, a.call(t, "POST", "/api/groups", `{"name": "x", "project_id": 99}`), http.StatusNotFound, "project_not_found")

	accessPath := fmt.Sprintf("/api/projects/%d/access", field.ID)
	before := a.call(t, "GET", accessPath, "")
	// Off again: the groups and their roles stay, and only an owner keeps them.
	a.actAs(1)
	decodeProject(t, a.call(t, "PATCH", fmt.Sprintf("/api/projects/%d", field.ID), `{"admins_manage_groups": false}`), http.StatusOK)
	a.actAs(admin)
	if after := a.call(t, "GET", accessPath, ""); after.status != http.StatusOK || string(after.body) != string(before.body) {
		t.Errorf("access before %s, after %s", before.body, after.body)
	}
	if acc := a.access(t, field.ID); len(acc.Groups) != 1 || acc.Groups[0].ID != kept.ID || acc.Groups[0].Role != "operator" {
		t.Errorf("access %+v", acc)
	}
	if g := decodeGroup(t, a.call(t, "GET", groupPath(kept.ID), ""), http.StatusOK); g.MemberCount != 1 {
		t.Errorf("group %+v", g)
	}
	wantForbidden(t, a.call(t, "PATCH", groupPath(kept.ID), `{"name": "x"}`), "owner")
	wantForbidden(t, a.call(t, "DELETE", groupPath(kept.ID), ""), "owner")
	wantForbidden(t, a.call(t, "DELETE", memberPath(kept.ID, sari), ""), "owner")
	wantForbidden(t, a.call(t, "POST", "/api/groups", ownBody), "owner")
	// Giving a group a role is the project's, and needs admin only.
	if r := a.call(t, "DELETE", fmt.Sprintf("/api/projects/%d/groups/%d", field.ID, kept.ID), ""); r.status != http.StatusNoContent {
		t.Errorf("remove the group's role: %d %s", r.status, r.body)
	}
}

// Acceptance: a project's own group given a role in another project is
// group_not_found, for an owner too. project_id in a PATCH of a group is a
// validation_error.
func TestOwnGroupStaysInItsProject(t *testing.T) {
	a := newPeopleAPI(t)
	one := a.newProject(t, "One")
	two := a.newProject(t, "Two")
	own := decodeGroup(t, a.call(t, "POST", "/api/groups", fmt.Sprintf(`{"name": "Crew", "project_id": %d}`, one.ID)), http.StatusCreated)
	wantError(t, a.call(t, "PUT", fmt.Sprintf("/api/projects/%d/groups/%d", two.ID, own.ID), `{"role": "viewer"}`), http.StatusNotFound, "group_not_found")
	wantError(t, a.call(t, "DELETE", fmt.Sprintf("/api/projects/%d/groups/%d", two.ID, own.ID), ""), http.StatusNotFound, "group_not_found")
	wantError(t, a.call(t, "PUT", fmt.Sprintf("/api/projects/%d/groups/99", two.ID), `{"role": "viewer"}`), http.StatusNotFound, "group_not_found")
	if acc := a.access(t, two.ID); len(acc.Groups) != 0 {
		t.Errorf("access %+v", acc)
	}
	for _, body := range []string{
		fmt.Sprintf(`{"project_id": %d}`, two.ID),
		fmt.Sprintf(`{"name": "x", "project_id": %d}`, one.ID),
		`{"project_id": null}`,
	} {
		wantError(t, a.call(t, "PATCH", groupPath(own.ID), body), http.StatusUnprocessableEntity, "validation_error")
	}
	if g := decodeGroup(t, a.call(t, "GET", groupPath(own.ID), ""), http.StatusOK); g.Name != "Crew" || *g.ProjectID != one.ID {
		t.Errorf("group %+v", g)
	}
	// Names: required, at most 80 characters, and a slug no other group has.
	for _, body := range []string{`{}`, `{"name": "  "}`, `{"name": "--"}`, `{"name": "` + strings.Repeat("x", 81) + `"}`, `{"name": "a\tb"}`} {
		wantError(t, a.call(t, "POST", "/api/groups", body), http.StatusUnprocessableEntity, "validation_error")
	}
	e := wantError(t, a.call(t, "POST", "/api/groups", `{"name": "CREW"}`), http.StatusConflict, "name_taken")
	if e.Error.Details["field"] != "name" {
		t.Errorf("details %v", e.Error.Details)
	}
	wantError(t, a.call(t, "PUT", fmt.Sprintf("/api/projects/%d/groups/%d", one.ID, own.ID), `{"role": "owner"}`), http.StatusUnprocessableEntity, "validation_error")
	wantError(t, a.call(t, "PUT", fmt.Sprintf("/api/projects/%d/groups/%d", one.ID, own.ID), `{}`), http.StatusUnprocessableEntity, "validation_error")
}

// Acceptance: GET /api/groups does not list an own group of a project the
// person has no role in.
func TestGroupListHidesOtherProjectsGroups(t *testing.T) {
	a := newPeopleAPI(t)
	mine := a.newProject(t, "Mine")
	theirs := a.newProject(t, "Theirs")
	shared := decodeGroup(t, a.call(t, "POST", "/api/groups", `{"name": "Everyone"}`), http.StatusCreated)
	own := decodeGroup(t, a.call(t, "POST", "/api/groups", fmt.Sprintf(`{"name": "Mine crew", "project_id": %d}`, mine.ID)), http.StatusCreated)
	hidden := decodeGroup(t, a.call(t, "POST", "/api/groups", fmt.Sprintf(`{"name": "Their crew", "project_id": %d}`, theirs.ID)), http.StatusCreated)
	// The shared group has a role in Theirs, which the admin cannot see.
	decodeStrict(t, a.call(t, "PUT", fmt.Sprintf("/api/projects/%d/groups/%d", theirs.ID, shared.ID), `{"role": "viewer"}`), http.StatusOK, new(accessJSON))
	if got := a.groups(t, ""); len(got) != 3 {
		t.Errorf("the owner sees %+v", got)
	}

	admin := addUser(t, a.db, "pat")
	giveRole(t, a.db, mine.ID, admin, "admin")
	a.actAs(admin)
	var ids []int64
	for _, g := range a.groups(t, "") {
		ids = append(ids, g.ID)
	}
	if !slices.Equal(ids, []int64{shared.ID, own.ID}) {
		t.Errorf("groups %v, want %v", ids, []int64{shared.ID, own.ID})
	}
	if got := a.groups(t, fmt.Sprintf("?project_id=%d", mine.ID)); len(got) != 1 || got[0].ID != own.ID {
		t.Errorf("groups of the project %+v", got)
	}
	wantError(t, a.call(t, "GET", groupPath(hidden.ID), ""), http.StatusNotFound, "group_not_found")
	wantError(t, a.call(t, "PATCH", groupPath(hidden.ID), `{"name": "x"}`), http.StatusNotFound, "group_not_found")
	wantError(t, a.call(t, "GET", fmt.Sprintf("/api/groups?project_id=%d", theirs.ID), ""), http.StatusNotFound, "project_not_found")
	wantError(t, a.call(t, "GET", "/api/groups?project_id=x", ""), http.StatusUnprocessableEntity, "validation_error")
	if g := decodeGroup(t, a.call(t, "GET", groupPath(shared.ID), ""), http.StatusOK); len(g.Projects) != 0 {
		t.Errorf("the group's projects show one the admin has no role in: %+v", g.Projects)
	}
}

// Acceptance: a person in two groups with roles viewer and admin is an
// admin. Taking the admin group out leaves them a viewer at once.
func TestGroupRolesCombine(t *testing.T) {
	a := newPeopleAPI(t)
	p := a.newProject(t, "Field")
	sari := addUser(t, a.db, "sari")
	viewers := decodeGroup(t, a.call(t, "POST", "/api/groups", `{"name": "Viewers"}`), http.StatusCreated)
	admins := decodeGroup(t, a.call(t, "POST", "/api/groups", fmt.Sprintf(`{"name": "Admins", "project_id": %d}`, p.ID)), http.StatusCreated)
	for _, g := range []int64{viewers.ID, admins.ID} {
		if r := a.call(t, "PUT", memberPath(g, sari), "{}"); r.status != http.StatusNoContent {
			t.Fatalf("add: %d %s", r.status, r.body)
		}
	}
	decodeStrict(t, a.call(t, "PUT", fmt.Sprintf("/api/projects/%d/groups/%d", p.ID, viewers.ID), `{"role": "viewer"}`), http.StatusOK, new(accessJSON))
	acc := a.access(t, p.ID)
	decodeStrict(t, a.call(t, "PUT", fmt.Sprintf("/api/projects/%d/groups/%d", p.ID, admins.ID), `{"role": "admin"}`), http.StatusOK, &acc)
	if len(acc.People) != 2 || acc.People[0].User.ID != 1 || acc.People[0].Role != "admin" || acc.People[0].OwnRole != nil || len(acc.People[0].Groups) != 0 {
		t.Fatalf("access %+v", acc)
	}
	s := acc.People[1]
	if s.User.ID != sari || s.Role != "admin" || s.OwnRole != nil || len(s.Groups) != 2 ||
		s.Groups[0].ID != viewers.ID || s.Groups[0].Role != "viewer" || s.Groups[1].ID != admins.ID || s.Groups[1].Role != "admin" {
		t.Errorf("sari %+v", s)
	}
	a.actAs(sari)
	if role := a.roleIn(t, p.ID); role != "admin" {
		t.Errorf("role %q, want admin", role)
	}
	a.actAs(1)
	if r := a.call(t, "DELETE", memberPath(admins.ID, sari), ""); r.status != http.StatusNoContent {
		t.Fatalf("remove: %d %s", r.status, r.body)
	}
	a.actAs(sari)
	if role := a.roleIn(t, p.ID); role != "viewer" {
		t.Errorf("role %q, want viewer", role)
	}

	// A role by name counts too, and the highest wins.
	a.actAs(1)
	decodeStrict(t, a.call(t, "PUT", fmt.Sprintf("/api/projects/%d/members/%d", p.ID, sari), `{"role": "operator"}`), http.StatusOK, &acc)
	if s := acc.People[1]; s.Role != "operator" || s.OwnRole == nil || *s.OwnRole != "operator" || len(s.Groups) != 1 {
		t.Errorf("sari %+v", s)
	}
	decodeStrict(t, a.call(t, "PUT", fmt.Sprintf("/api/projects/%d/members/%d", p.ID, sari), `{"role": "viewer"}`), http.StatusOK, &acc)
	for range 2 {
		if r := a.call(t, "DELETE", fmt.Sprintf("/api/projects/%d/members/%d", p.ID, sari), ""); r.status != http.StatusNoContent {
			t.Fatalf("remove: %d %s", r.status, r.body)
		}
	}
	wantError(t, a.call(t, "PUT", fmt.Sprintf("/api/projects/%d/members/99", p.ID), `{"role": "viewer"}`), http.StatusNotFound, "user_not_found")
	var got []string
	for _, e := range events(t, a.ts, p.ID) {
		if e.SubjectType == "member" {
			if e.SubjectID != sari || e.SubjectName != "sari" {
				t.Errorf("event %+v", e)
			}
			got = append(got, e.Action+" "+string(e.Changes["role"]))
		}
	}
	if want := []string{`member.removed ["viewer",null]`, `member.changed ["operator","viewer"]`, `member.added [null,"operator"]`}; !slices.Equal(got, want) {
		t.Errorf("events %q, want %q", got, want)
	}
}

// Acceptance: deleting a group removes its role in every project.
func TestDeleteGroupRemovesItsRoles(t *testing.T) {
	a := newPeopleAPI(t)
	one := a.newProject(t, "One")
	two := a.newProject(t, "Two")
	sari := addUser(t, a.db, "sari")
	g := decodeGroup(t, a.call(t, "POST", "/api/groups", `{"name": "Crew", "description": "all of them"}`), http.StatusCreated)
	if r := a.call(t, "PUT", memberPath(g.ID, sari), ""); r.status != http.StatusNoContent {
		t.Fatalf("add: %d %s", r.status, r.body)
	}
	for _, p := range []int64{one.ID, two.ID} {
		decodeStrict(t, a.call(t, "PUT", fmt.Sprintf("/api/projects/%d/groups/%d", p, g.ID), `{"role": "operator"}`), http.StatusOK, new(accessJSON))
	}
	if got := decodeGroup(t, a.call(t, "GET", groupPath(g.ID), ""), http.StatusOK); len(got.Projects) != 2 || got.Projects[1].Role != "operator" || got.Description != "all of them" {
		t.Errorf("group %+v", got)
	}
	if r := a.call(t, "DELETE", groupPath(g.ID), ""); r.status != http.StatusNoContent {
		t.Fatalf("delete: %d %s", r.status, r.body)
	}
	wantError(t, a.call(t, "DELETE", groupPath(g.ID), ""), http.StatusNotFound, "group_not_found")
	for _, p := range []int64{one.ID, two.ID} {
		if acc := a.access(t, p); len(acc.Groups) != 0 || len(acc.People) != 1 {
			t.Errorf("project %d access %+v", p, acc)
		}
	}
	var n int
	if err := a.db.QueryRow(`SELECT (SELECT COUNT(*) FROM project_groups) + (SELECT COUNT(*) FROM user_group_members)`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d rows left, %v", n, err)
	}
	a.actAs(sari)
	if role := a.roleIn(t, one.ID); role != "" {
		t.Errorf("role %q after the group went", role)
	}
}

// dumpTables is every row of the tables, sorted, to compare before and
// after a call that must change nothing. Some tables have no rowid, so the
// rows are sorted here rather than by the query.
func dumpTables(t *testing.T, db *sql.DB, tables ...string) string {
	t.Helper()
	var lines []string
	for _, table := range tables {
		rows, err := db.Query(`SELECT * FROM ` + table)
		if err != nil {
			t.Fatal(err)
		}
		cols, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			lines = append(lines, fmt.Sprintf("%s %q", table, fmt.Sprint(vals...)))
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

// docs/api.md, Conventions: unknown fields in a request body are a
// validation_error. The DELETE calls of people and groups take no body: a
// body they cannot take changes nothing and records no event, and none or
// {} goes on as without one.
func TestPeopleDeletesTakeNoBody(t *testing.T) {
	a := newPeopleAPI(t)
	p := a.newProject(t, "Field")
	sari := addUser(t, a.db, "sari")
	g := decodeGroup(t, a.call(t, "POST", "/api/groups", fmt.Sprintf(`{"name": "Crew", "project_id": %d}`, p.ID)), http.StatusCreated)
	if r := a.call(t, "PUT", memberPath(g.ID, sari), ""); r.status != http.StatusNoContent {
		t.Fatalf("add: %d %s", r.status, r.body)
	}
	decodeStrict(t, a.call(t, "PUT", fmt.Sprintf("/api/projects/%d/groups/%d", p.ID, g.ID), `{"role": "operator"}`), http.StatusOK, new(accessJSON))
	decodeStrict(t, a.call(t, "PUT", fmt.Sprintf("/api/projects/%d/members/%d", p.ID, sari), `{"role": "viewer"}`), http.StatusOK, new(accessJSON))

	deletes := []struct {
		path   string
		action string
		// again is the answer to the same DELETE once it has been done:
		// 204 where the contract says doing it twice is no error.
		again int
		code  string
	}{
		{memberPath(g.ID, sari), "group.person_removed", http.StatusNoContent, ""},
		{fmt.Sprintf("/api/projects/%d/members/%d", p.ID, sari), "member.removed", http.StatusNoContent, ""},
		{fmt.Sprintf("/api/projects/%d/groups/%d", p.ID, g.ID), "group.removed", http.StatusNoContent, ""},
		{groupPath(g.ID), "group.deleted", http.StatusNotFound, "group_not_found"},
	}
	tables := []string{"users", "user_groups", "user_group_members", "project_members", "project_groups", "audit_events"}
	before := dumpTables(t, a.db, tables...)
	for _, d := range deletes {
		for _, c := range []struct{ body, field string }{
			{`{"unexpected_field": true}`, "unexpected_field"},
			{`{"role": "viewer"}`, "role"},
			{`{"b": 1, "a": 2}`, "a"},
			{`[]`, ""},
			{`null`, ""},
			{`"x"`, ""},
			{`{"a": 1`, ""},
		} {
			e := wantError(t, a.call(t, "DELETE", d.path, c.body), http.StatusUnprocessableEntity, "validation_error")
			if e.Error.Details["field"] != c.field {
				t.Errorf("DELETE %s %s: details %v, want field %q", d.path, c.body, e.Error.Details, c.field)
			}
		}
	}
	if after := dumpTables(t, a.db, tables...); after != before {
		t.Fatalf("a refused DELETE changed the database:\nbefore\n%s\nafter\n%s", before, after)
	}
	if role := a.access(t, p.ID); len(role.People) != 2 || len(role.Groups) != 1 {
		t.Fatalf("access after refused DELETEs %+v", role)
	}

	for i, d := range deletes {
		first, second := "", "{}"
		if i%2 == 1 {
			first, second = " {} ", ""
		}
		if r := a.call(t, "DELETE", d.path, first); r.status != http.StatusNoContent || len(r.body) != 0 {
			t.Fatalf("DELETE %s %q: %d %s", d.path, first, r.status, r.body)
		}
		r := a.call(t, "DELETE", d.path, second)
		if d.code != "" {
			wantError(t, r, d.again, d.code)
		} else if r.status != d.again {
			t.Errorf("DELETE %s again: %d %s, want %d", d.path, r.status, r.body, d.again)
		}
	}
	var got []string
	for _, e := range events(t, a.ts, p.ID) {
		got = append(got, e.Action)
	}
	slices.Reverse(got)
	want := []string{"project.created", "group.created", "group.person_added", "group.added", "member.added"}
	for _, d := range deletes {
		want = append(want, d.action)
	}
	if !slices.Equal(got, want) {
		t.Errorf("events %q, want %q", got, want)
	}
	if acc := a.access(t, p.ID); len(acc.People) != 1 || len(acc.Groups) != 0 {
		t.Errorf("access after the DELETEs %+v", acc)
	}
}
