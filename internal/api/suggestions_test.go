package api

import (
	"fmt"
	"net/http"
	"testing"
	"time"
)

// docs/api-suggestions.md: GET /favorites?suggestions=true adds up to three
// tasks the person started most often by hand, successfully and for real,
// in the last 30 days, and may still run. Everything else is left out.
func TestFavoriteSuggestions(t *testing.T) {
	a := newTaskAPI(t, nil)
	db := a.db.DB()
	now := time.Now().UTC()
	ago := func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }
	exec := func(q string, args ...any) int64 {
		t.Helper()
		res, err := db.Exec(q, args...)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	task := func(slug, access string) int64 {
		return exec(`INSERT INTO tasks (project_id, repository_id, playbook, slug, name, run_access, created_by, created_at, updated_by, updated_at)
			VALUES (1, 1, 'playbooks/show-values.yml', ?, ?, ?, 1, ?, 1, ?)`, slug, "Task "+slug, access, ago(0), ago(0))
	}
	op, other := addUser(t, db, "op"), addUser(t, db, "other")
	giveRole(t, db, 1, op, "operator")
	giveRole(t, db, 1, other, "operator")

	// run records n runs of task (nil: a custom run). trigger "" records no
	// evidence, as for a run from before evidence existed.
	type opt struct {
		project int64
		by      int64
		status  string
		dry     int
		trigger string
		age     time.Duration
	}
	run := func(task any, n int, o opt) {
		t.Helper()
		if o.project == 0 {
			o.project = 1
		}
		if o.by == 0 {
			o.by = op
		}
		if o.status == "" {
			o.status = "succeeded"
		}
		if o.trigger == "" {
			o.trigger = "person"
		}
		if o.age == 0 {
			o.age = time.Hour
		}
		for i := 0; i < n; i++ {
			at := ago(o.age + time.Duration(i)*time.Minute)
			rid := exec(`INSERT INTO runs (project_id, repository_id, playbook, arguments_json, dry_run, tags_json, skip_tags_json,
				timeout_seconds, status, message, notes_json, commit_hash, used_last_commit, ansible_version,
				started_by, started_at, finished_at, task_id, started_by_user_id)
				VALUES (?, 1, 'playbooks/show-values.yml', '{}', ?, '[]', '[]', 1800, ?, '', '[]', 'abc', 0, '', 'x', ?, ?, ?, ?)`,
				o.project, o.dry, o.status, at, at, task, o.by)
			switch o.trigger {
			case "none":
			case "schedule":
				exec(`INSERT INTO run_evidence (run_id, trigger, schedule_id, manifest_json, created_at) VALUES (?, 'schedule', 9, '{}', ?)`, rid, at)
			default:
				exec(`INSERT INTO run_evidence (run_id, trigger, manifest_json, created_at) VALUES (?, ?, '{}', ?)`, rid, o.trigger, at)
			}
		}
	}

	ta, tb, tc, td := task("a", "operators"), task("b", "operators"), task("c", "operators"), task("d", "operators")
	run(ta, 3, opt{})
	run(tb, 2, opt{age: 2 * time.Hour}) // b and c tie on count and last start: b, the lower id, third; c fourth
	run(tc, 2, opt{age: 2 * time.Hour})
	run(td, 2, opt{age: 90 * time.Minute}) // same count, started later: before b
	run(td, 5, opt{project: 2})            // another project's runs never count

	excluded := map[string]opt{
		"failed":    {status: "failed"},
		"cancelled": {status: "cancelled"},
		"dry":       {dry: 1},
		"schedule":  {trigger: "schedule"},
		"approval":  {trigger: "approval"},
		"legacy":    {trigger: "none"},
		"old":       {age: 31 * 24 * time.Hour},
		"other":     {by: other},
	}
	ids := map[string]int64{}
	for slug, o := range excluded {
		ids[slug] = task(slug, "operators")
		run(ids[slug], 5, o)
	}
	run(nil, 5, opt{}) // custom runs
	archived := task("archived", "operators")
	run(archived, 5, opt{})
	exec(`UPDATE tasks SET archived_at = ? WHERE id = ?`, ago(0), archived)
	fav := task("fav", "operators")
	run(fav, 5, opt{})
	kept := task("kept", "groups") // kept for a group op is not in
	run(kept, 5, opt{})

	const path = "/api/projects/1/favorites"
	sug := func(ids ...int64) string {
		s := ""
		for i, id := range ids {
			if i > 0 {
				s += ","
			}
			var name string
			if err := db.QueryRow(`SELECT name FROM tasks WHERE id = ?`, id).Scan(&name); err != nil {
				t.Fatal(err)
			}
			s += fmt.Sprintf(`{"id":%d,"name":%q}`, id, name)
		}
		return "[" + s + "]"
	}
	a.as.id.Store(op)
	favBody := a.want(t, "PUT", path, fmt.Sprintf(`{"task_ids": [%d]}`, fav), http.StatusOK)
	favList := jsonText(favBody["favorites"])

	// Default GET and PUT answer exactly as before: no suggested field.
	if got := a.want(t, "GET", path, "", http.StatusOK); len(got) != 1 || got["favorites"] == nil {
		t.Errorf("default GET: %s", jsonText(got))
	}
	if got := a.want(t, "PUT", path+"?suggestions=true", fmt.Sprintf(`{"task_ids": [%d]}`, fav), http.StatusOK); len(got) != 1 {
		t.Errorf("PUT gained a field: %s", jsonText(got))
	}
	if got := a.want(t, "GET", path+"?suggestions=false", "", http.StatusOK); len(got) != 1 {
		t.Errorf("suggestions=false: %s", jsonText(got))
	}
	a.refused(t, "GET", path+"?suggestions=yes", "", http.StatusUnprocessableEntity, "validation_error")

	suggested := func(want string) {
		t.Helper()
		got := a.want(t, "GET", path+"?suggestions=true", "", http.StatusOK)
		if s := jsonText(got["suggested"]); s != want {
			t.Errorf("suggested %s, want %s", s, want)
		}
		if f := jsonText(got["favorites"]); f != favList {
			t.Errorf("favorites %s, want %s", f, favList)
		}
	}
	suggested(sug(ta, td, tb))

	// Another person has their own (none here); the owner too.
	a.as.id.Store(other)
	got := a.want(t, "GET", path+"?suggestions=true", "", http.StatusOK)
	if s := jsonText(got["suggested"]); s != sug(ids["other"]) {
		t.Errorf("other's suggestions %s", s)
	}

	// Rights are checked now: demoted to viewer, op may run none of them,
	// until one task is handed to a group op is in.
	a.as.id.Store(op)
	exec(`UPDATE project_members SET role = 'viewer' WHERE project_id = 1 AND user_id = ?`, op)
	suggested("[]")
	g := addGroup(t, db, "handed", 1, "viewer", op)
	exec(`INSERT INTO task_groups (project_id, task_id, group_id, added_by, added_at) VALUES (1, ?, ?, 1, ?)`, td, g, ago(0))
	suggested(sug(td))

	// A failure to work suggestions out suggests nothing and keeps favorites.
	exec(`DROP TABLE run_evidence`)
	suggested("[]")
}
