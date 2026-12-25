package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// Acceptance: favorites are a person's own ordered list of the
// tasks they can see. They hide archived tasks and come back with them,
// follow the person's access, refuse what cannot be seen, start nothing,
// and go with a deleted task.
func TestFavorites(t *testing.T) {
	a := newTaskAPI(t, nil)
	db := a.db.DB()
	one := id(a.want(t, "POST", "/api/projects/1/tasks", showValuesTask, http.StatusCreated)["id"])
	two := id(a.want(t, "POST", "/api/projects/1/tasks",
		`{"repository_id": 1, "playbook": "playbooks/show-values.yml", "slug": "other", "name": "Other"}`, http.StatusCreated)["id"])
	viewer, other := addUser(t, db, "viewer"), addUser(t, db, "other")
	giveRole(t, db, 1, viewer, "viewer")
	giveRole(t, db, 1, other, "viewer")
	const path = "/api/projects/1/favorites"
	var runsBefore int
	if err := db.QueryRow(`SELECT count(*) FROM runs`).Scan(&runsBefore); err != nil {
		t.Fatal(err)
	}
	list := func(want string) {
		t.Helper()
		if got := jsonText(a.want(t, "GET", path, "", http.StatusOK)); got != want {
			t.Errorf("favorites %s, want %s", got, want)
		}
	}
	fav := func(task int64, name string, changes bool, pos int) string {
		return fmt.Sprintf(`{"changes_servers":%v,"name":%q,"position":%d,"task_id":%d}`, changes, name, pos, task)
	}
	both := `{"favorites":[` + fav(two, "Other", true, 0) + "," + fav(one, "Show values", false, 1) + `]}`

	// A viewer keeps favorites, in the order sent.
	a.as.id.Store(viewer)
	list(`{"favorites":[]}`)
	if got := jsonText(a.want(t, "PUT", path, fmt.Sprintf(`{"task_ids": [%d, %d]}`, two, one), http.StatusOK)); got != both {
		t.Errorf("PUT answered %s, want %s", got, both)
	}
	list(both)

	// Nobody else sees them, an owner included.
	a.as.id.Store(other)
	list(`{"favorites":[]}`)
	a.want(t, "PUT", path, fmt.Sprintf(`{"task_ids": [%d]}`, one), http.StatusOK)
	a.as.id.Store(1)
	list(`{"favorites":[]}`)
	a.as.id.Store(viewer)
	list(both)

	// Refusals change nothing.
	many := strings.TrimSuffix(strings.Repeat(fmt.Sprintf("%d,", one), 51), ",")
	for _, c := range []struct {
		body   string
		status int
		code   string
	}{
		{fmt.Sprintf(`{"task_ids": [%d, %d]}`, one, one), http.StatusUnprocessableEntity, "validation_error"},
		{`{"task_ids": [` + many + `]}`, http.StatusUnprocessableEntity, "validation_error"},
		{`{}`, http.StatusUnprocessableEntity, "validation_error"},
		{`{"task_ids": [], "run": true}`, http.StatusUnprocessableEntity, "validation_error"},
		{fmt.Sprintf(`{"task_ids": [%d, 999]}`, one), http.StatusNotFound, "task_not_found"},
		{`{"task_ids": [0]}`, http.StatusNotFound, "task_not_found"},
	} {
		a.refused(t, "PUT", path, c.body, c.status, c.code)
	}
	list(both)

	// An archived task is hidden, refused, kept, and back when unarchived.
	a.as.id.Store(1)
	a.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/archive", two), "", http.StatusOK)
	a.as.id.Store(viewer)
	list(`{"favorites":[` + fav(one, "Show values", false, 1) + `]}`)
	a.refused(t, "PUT", path, fmt.Sprintf(`{"task_ids": [%d, %d]}`, one, two), http.StatusNotFound, "task_not_found")
	a.want(t, "PUT", path, fmt.Sprintf(`{"task_ids": [%d]}`, one), http.StatusOK)
	a.as.id.Store(1)
	a.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/unarchive", two), "", http.StatusOK)
	a.as.id.Store(viewer)
	list(`{"favorites":[` + fav(one, "Show values", false, 0) + "," + fav(two, "Other", true, 1) + `]}`)

	// Losing the project hides them; access back through a group shows them.
	if _, err := db.Exec(`DELETE FROM project_members WHERE project_id = 1 AND user_id = ?`, viewer); err != nil {
		t.Fatal(err)
	}
	a.refused(t, "GET", path, "", http.StatusNotFound, "project_not_found")
	addGroup(t, db, "readers", 1, "viewer", viewer)
	list(`{"favorites":[` + fav(one, "Show values", false, 0) + "," + fav(two, "Other", true, 1) + `]}`)

	var runsAfter int
	if err := db.QueryRow(`SELECT count(*) FROM runs`).Scan(&runsAfter); err != nil {
		t.Fatal(err)
	}
	if runsAfter != runsBefore {
		t.Errorf("favorites started %d runs", runsAfter-runsBefore)
	}

	// A deleted task takes its favorites with it.
	if _, err := db.Exec(`DELETE FROM tasks WHERE id = ?`, one); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := db.QueryRow(`SELECT count(*) FROM task_favorites WHERE task_id = ?`, one).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Errorf("%d favorites outlived their task", left)
	}
	list(`{"favorites":[` + fav(two, "Other", true, 1) + `]}`)
}

// Acceptance: a person's manual order of their favorites is kept.
// A reorder names exactly their visible favorites, so it can neither add
// nor drop one; an archived favorite keeps its slot and is not named; one
// person's order never touches another's.
func TestFavoritesOrder(t *testing.T) {
	a := newTaskAPI(t, nil)
	db := a.db.DB()
	newTask := func(slug string) int64 {
		return id(a.want(t, "POST", "/api/projects/1/tasks", fmt.Sprintf(
			`{"repository_id": 1, "playbook": "playbooks/show-values.yml", "slug": %q, "name": %q}`, slug, slug), http.StatusCreated)["id"])
	}
	one, two, three, other := newTask("one"), newTask("two"), newTask("three"), newTask("other")
	viewer, second := addUser(t, db, "viewer"), addUser(t, db, "second")
	giveRole(t, db, 1, viewer, "viewer")
	giveRole(t, db, 1, second, "viewer")
	const path, order = "/api/projects/1/favorites", "/api/projects/1/favorites/order"
	ids := func() string {
		t.Helper()
		var got []string
		for _, f := range a.want(t, "GET", path, "", http.StatusOK)["favorites"].([]any) {
			got = append(got, fmt.Sprint(id(f.(map[string]any)["task_id"])))
		}
		return strings.Join(got, ",")
	}
	body := func(ids ...int64) string {
		s := make([]string, len(ids))
		for i, v := range ids {
			s[i] = fmt.Sprint(v)
		}
		return `{"task_ids": [` + strings.Join(s, ",") + `]}`
	}
	str := func(ids ...int64) string {
		s := make([]string, len(ids))
		for i, v := range ids {
			s[i] = fmt.Sprint(v)
		}
		return strings.Join(s, ",")
	}

	a.as.id.Store(second)
	a.want(t, "PUT", path, body(one, two), http.StatusOK)

	// A new favorite goes to the end; a reorder is kept and answered.
	a.as.id.Store(viewer)
	a.want(t, "PUT", path, body(one, two), http.StatusOK)
	a.want(t, "PUT", path, body(one, two, three), http.StatusOK)
	if got := ids(); got != str(one, two, three) {
		t.Fatalf("favorites %s, want the new one last", got)
	}
	reply := a.want(t, "PUT", order, body(three, one, two), http.StatusOK)
	if got := len(reply["favorites"].([]any)); got != 3 {
		t.Errorf("reorder answered %d favorites, want 3", got)
	}
	if got := ids(); got != str(three, one, two) {
		t.Errorf("favorites %s after reorder, want %s", got, str(three, one, two))
	}

	// Refusals change nothing: missing, extra, foreign, twice, empty.
	for _, c := range []struct {
		body   string
		status int
		code   string
	}{
		{`{}`, http.StatusUnprocessableEntity, "validation_error"},
		{body(three, three, one), http.StatusUnprocessableEntity, "validation_error"},
		{`{"task_ids": [], "x": 1}`, http.StatusUnprocessableEntity, "validation_error"},
		{body(three, one), http.StatusConflict, "favorites_changed"},
		{body(three, one, two, other), http.StatusConflict, "favorites_changed"},
		{body(three, one, other), http.StatusConflict, "favorites_changed"},
		{body(three, one, 999), http.StatusConflict, "favorites_changed"},
		{body(), http.StatusConflict, "favorites_changed"},
	} {
		a.refused(t, "PUT", order, c.body, c.status, c.code)
	}
	if got := ids(); got != str(three, one, two) {
		t.Errorf("favorites %s after refusals, want %s", got, str(three, one, two))
	}

	// An archived favorite is hidden, not named, and keeps its slot.
	a.as.id.Store(1)
	a.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/archive", one), "", http.StatusOK)
	a.as.id.Store(viewer)
	a.refused(t, "PUT", order, body(two, one, three), http.StatusConflict, "favorites_changed")
	a.want(t, "PUT", order, body(two, three), http.StatusOK)
	if got := ids(); got != str(two, three) {
		t.Errorf("favorites %s with one archived, want %s", got, str(two, three))
	}
	a.as.id.Store(1)
	a.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/unarchive", one), "", http.StatusOK)
	a.as.id.Store(viewer)
	if got := ids(); got != str(two, one, three) {
		t.Errorf("favorites %s after unarchive, want %s (one back in its slot)", got, str(two, one, three))
	}

	// Another person's order is untouched; nobody else's ids are accepted.
	a.as.id.Store(second)
	if got := ids(); got != str(one, two) {
		t.Errorf("second's favorites %s, want %s", got, str(one, two))
	}
	a.refused(t, "PUT", order, body(two, one, three), http.StatusConflict, "favorites_changed")

	// Ordering grants nothing: a person without a role cannot reorder.
	outsider := addUser(t, db, "outsider")
	a.as.id.Store(outsider)
	a.refused(t, "PUT", order, body(), http.StatusNotFound, "project_not_found")
}
