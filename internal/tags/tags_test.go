package tags_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"mangest/internal/audit"
	"mangest/internal/store"
	"mangest/internal/tags"
)

func open(t *testing.T) *sql.DB {
	t.Helper()
	st, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st.DB()
}

func repo(t *testing.T, db *sql.DB, name string) int64 {
	t.Helper()
	res, err := db.Exec(`INSERT INTO repositories (project_id, name, url, branch, commit_hash, synced_at, created_by, created_at)
		VALUES (1, ?, '/tmp/x', 'main', 'abc', '2026-12-08T00:00:00Z', 1, '2026-12-08T00:00:00Z')`, name)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func field(err error) string {
	var ie *tags.InvalidError
	if errors.As(err, &ie) {
		return ie.Field
	}
	return ""
}

// Every rule of a list of tags refuses with the field it is about.
func TestCheck(t *testing.T) {
	got, err := tags.Check([]tags.Tag{{"tier", "1"}, {"team", "web"}, {"canary", ""}, {"a/b.c_d-e", "x y"}})
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Key != "a/b.c_d-e" || got[3].Key != "tier" {
		t.Errorf("not sorted by key: %+v", got)
	}
	many := make([]tags.Tag, 21)
	for i := range many {
		many[i] = tags.Tag{Key: "k" + strings.Repeat("x", i)}
	}
	for _, c := range []struct {
		name  string
		in    []tags.Tag
		field string
	}{
		{"empty key", []tags.Tag{{"", "x"}}, "tags.0.key"},
		{"upper case", []tags.Tag{{"ok", ""}, {"Team", "web"}}, "tags.1.key"},
		{"space in key", []tags.Tag{{"my team", ""}}, "tags.0.key"},
		{"starts with a dash", []tags.Tag{{"-x", ""}}, "tags.0.key"},
		{"kept for mangest", []tags.Tag{{"mangest", ""}}, "tags.0.key"},
		{"kept for mangest, with more", []tags.Tag{{"mangest.io/x", ""}}, "tags.0.key"},
		{"key too long", []tags.Tag{{strings.Repeat("k", 65), ""}}, "tags.0.key"},
		{"key twice", []tags.Tag{{"team", "web"}, {"team", "ops"}}, "tags.1.key"},
		{"value too long", []tags.Tag{{"k", strings.Repeat("v", 129)}}, "tags.0.value"},
		{"value with a space at the end", []tags.Tag{{"k", "web "}}, "tags.0.value"},
		{"value with a line break", []tags.Tag{{"k", "a\nb"}}, "tags.0.value"},
		{"21 tags", many, "tags"},
	} {
		if _, err := tags.Check(c.in); field(err) != c.field {
			t.Errorf("%s: got %v, want a refusal of %s", c.name, err, c.field)
		}
	}
	if _, err := tags.Check([]tags.Tag{{strings.Repeat("k", 64), strings.Repeat("é", 128)}}); err != nil {
		t.Errorf("64-character key and 128-character value: %v", err)
	}
}

func TestParseFilter(t *testing.T) {
	if f, err := tags.ParseFilter("team:web"); err != nil || f != (tags.Filter{Key: "team", Value: "web", HasValue: true}) {
		t.Errorf("team:web: %+v %v", f, err)
	}
	if f, err := tags.ParseFilter("canary"); err != nil || f.HasValue {
		t.Errorf("canary: %+v %v", f, err)
	}
	if f, err := tags.ParseFilter("canary:"); err != nil || !f.HasValue || f.Value != "" {
		t.Errorf("canary: (empty value): %+v %v", f, err)
	}
	if _, err := tags.ParseFilter("Team:web"); field(err) != "tag" {
		t.Errorf("Team:web: %v", err)
	}
}

// Set replaces, records one event per real change, and is matched by a filter.
func TestSetListMatch(t *testing.T) {
	db := open(t)
	svc := tags.New(db)
	ctx := audit.WithActor(context.Background(), audit.Actor{UserID: 1, Name: "admin"})
	web := tags.Ref{Kind: tags.KindServer, ID: 7}
	if _, err := svc.Set(ctx, 1, web, "web-1", []tags.Tag{{"team", "web"}, {"tier", "1"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Set(ctx, 1, tags.Ref{Kind: tags.KindServer, ID: 8}, "db-1", []tags.Tag{{"team", "data"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Set(ctx, 1, web, "web-1", []tags.Tag{{"tier", "1"}, {"team", "web"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Set(ctx, 1, web, "web-1", []tags.Tag{{"team", "web"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Set(ctx, 1, web, "web-1", []tags.Tag{{"team", "Bad "}}); field(err) != "tags.0.value" {
		t.Fatalf("a refused list: %v", err)
	}
	got, err := svc.Of(ctx, 1, web)
	if err != nil || len(got) != 1 || got[0] != (tags.Tag{"team", "web"}) {
		t.Fatalf("after replacing: %+v %v", got, err)
	}
	all, err := svc.List(ctx, 1, tags.KindServer)
	if err != nil || len(all) != 2 || all[0].ID != 7 || all[1].Value != "data" {
		t.Fatalf("list: %+v %v", all, err)
	}
	if other, _ := svc.List(ctx, 2, ""); len(other) != 0 {
		t.Errorf("another project sees %+v", other)
	}
	m, err := svc.Matching(ctx, 1, tags.KindServer, tags.Filter{Key: "team"})
	if err != nil || len(m) != 2 {
		t.Errorf("team, any value: %v %v", m, err)
	}
	m, _ = svc.Matching(ctx, 1, tags.KindServer, tags.Filter{Key: "team", Value: "web", HasValue: true})
	if len(m) != 1 || !m[web] {
		t.Errorf("team:web: %v", m)
	}
	var events int
	var last string
	if err := db.QueryRow(`SELECT count(*), max(changes_json) FROM audit_events WHERE action = 'tags.changed' AND subject_id = 7`).Scan(&events, &last); err != nil {
		t.Fatal(err)
	}
	// Added, then reordered (no change, no event), then one taken off.
	if events != 2 || !strings.Contains(last, `"team: web, tier: 1"`) {
		t.Errorf("events: %d, %s", events, last)
	}
}

// Deleting a server or a repository takes its tags, and a repository its
// playbooks' notes and tags.
func TestDeletingTakesTags(t *testing.T) {
	db := open(t)
	svc := tags.New(db)
	ctx := context.Background()
	r := repo(t, db, "pack")
	if _, err := db.Exec(`INSERT INTO servers (project_id, environment_id, name, connection, test_json, created_at) VALUES (1, 1, 'web-1', 'local', '{}', '2026-12-08T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	var srv int64
	if err := db.QueryRow(`SELECT id FROM servers WHERE name = 'web-1'`).Scan(&srv); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Set(ctx, 1, tags.Ref{Kind: tags.KindServer, ID: srv}, "web-1", []tags.Tag{{"team", "web"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Set(ctx, 1, tags.Ref{Kind: tags.KindRepository, ID: r}, "pack", []tags.Tag{{"shared", "yes"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetNote(ctx, 1, r, "playbooks/a.yml", "Use it on Mondays.", []tags.Tag{{"risk", "low"}}, 1); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DELETE FROM servers WHERE id = ?`, `DELETE FROM repositories WHERE id = ?`} {
		id := srv
		if strings.Contains(q, "repositories") {
			id = r
		}
		if _, err := db.Exec(q, id); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM tags) + (SELECT count(*) FROM playbook_notes)`).Scan(&n); err != nil || n != 0 {
		t.Errorf("left behind: %d %v", n, err)
	}
}

// A note holds a description and tags; empty, it is gone; the trail names
// the playbook.
func TestNotes(t *testing.T) {
	db := open(t)
	svc := tags.New(db)
	ctx := audit.WithActor(context.Background(), audit.Actor{UserID: 1, Name: "admin"})
	r := repo(t, db, "ops")
	n, err := svc.SetNote(ctx, 1, r, "playbooks/reboot.yml", "Ask Lucia first.\nOne at a time.", []tags.Tag{{"risk", "high"}}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if n.Description != "Ask Lucia first.\nOne at a time." || len(n.Tags) != 1 || n.UpdatedBy != "admin" || n.UpdatedAt == nil {
		t.Errorf("note: %+v", n)
	}
	if _, err := svc.SetNote(ctx, 1, r, "playbooks/a.yml", "", []tags.Tag{{"status", "draft"}}, 1); err != nil {
		t.Fatal(err)
	}
	list, err := svc.Notes(ctx, 1, r)
	if err != nil || len(list) != 2 || list[0].Playbook != "playbooks/a.yml" || list[0].Description != "" || list[0].UpdatedAt != nil {
		t.Fatalf("notes: %+v %v", list, err)
	}
	if other, _ := svc.Notes(ctx, 2, r); len(other) != 0 {
		t.Errorf("another project reads %+v", other)
	}
	if _, err := svc.SetNote(ctx, 1, r, "playbooks/reboot.yml", "", nil, 1); err != nil {
		t.Fatal(err)
	}
	if list, _ = svc.Notes(ctx, 1, r); len(list) != 1 {
		t.Errorf("an emptied note is still listed: %+v", list)
	}
	if _, err := svc.SetNote(ctx, 1, r, "playbooks/a.yml", strings.Repeat("x", 2001), nil, 1); field(err) != "description" {
		t.Errorf("2001 characters: %v", err)
	}
	if _, err := svc.SetNote(ctx, 1, r, "playbooks/a.yml", "tab\there", nil, 1); field(err) != "description" {
		t.Errorf("a tab: %v", err)
	}
	var events int
	if err := db.QueryRow(`SELECT count(*) FROM audit_events WHERE action = 'playbook_note.changed' AND subject_name = 'playbooks/reboot.yml'`).Scan(&events); err != nil || events != 2 {
		t.Errorf("events: %d %v", events, err)
	}
}
