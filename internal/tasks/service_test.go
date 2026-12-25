package tasks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"mangest/internal/audit"
	"mangest/internal/repos"
	"mangest/internal/store"
)

// fakeScans answers a fixed scan for every repository.
type fakeScans struct{ scan repos.Scan }

func (f *fakeScans) Scan(context.Context, int64) (repos.Scan, error) { return f.scan, nil }

const testCommit = "9f2c1e7a4b0d3c5e6f708192a3b4c5d6e7f80910"

func scanWith(playbooks ...string) repos.Scan {
	sc := repos.Scan{Commit: testCommit}
	for _, p := range playbooks {
		sc.Playbooks = append(sc.Playbooks, repos.Playbook{Path: p, Plays: []repos.Play{{Name: p, Hosts: "web"}}})
	}
	return sc
}

type fixture struct {
	db    *sql.DB
	svc   *Service
	scans *fakeScans
	ctx   context.Context
	repo  int64
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	st, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	db := st.DB()
	res, err := db.Exec(`INSERT INTO repositories (project_id, name, url, branch, commit_hash, synced_at, created_by, created_at)
		VALUES (1, 'pack', '/tmp/pack', 'main', ?, '2026-12-07T00:00:00Z', 1, '2026-12-07T00:00:00Z')`, testCommit)
	if err != nil {
		t.Fatal(err)
	}
	repo, _ := res.LastInsertId()
	scans := &fakeScans{scan: scanWith("playbooks/a.yml", "playbooks/b.yml")}
	svc := New(db, Config{Scans: scans, Now: func() time.Time { return time.Date(2026, 12, 7, 2, 15, 4, 0, time.UTC) }})
	ctx := audit.WithActor(context.Background(), audit.Actor{UserID: 1, Name: "admin"})
	return fixture{db: db, svc: svc, scans: scans, ctx: ctx, repo: repo}
}

func num(s string) json.Number { return json.Number(s) }

func (f fixture) create(t *testing.T, name string, fields ...Field) Task {
	t.Helper()
	task, err := f.svc.Create(f.ctx, 1, Input{RepositoryID: f.repo, Definition: Definition{
		Playbook: "playbooks/a.yml", Name: name, ChangesServers: true, TimeoutSeconds: DefaultTimeout, Fields: fields}}, false)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func (f fixture) actions(t *testing.T) []string {
	t.Helper()
	rows, err := f.db.Query(`SELECT action FROM audit_events WHERE subject_type = 'task' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			t.Fatal(err)
		}
		out = append(out, a)
	}
	return out
}

func TestTaskHistoryByRunID(t *testing.T) {
	f := newFixture(t)
	one, two := f.create(t, "First"), f.create(t, "Second")
	// The clock can move backwards. A custom run of the same playbook
	// does not belong to either task.
	for _, run := range []struct {
		task any
		at   string
	}{
		{one.ID, "2026-12-19T03:00:00Z"},
		{two.ID, "2026-12-19T02:00:00Z"},
		{one.ID, "2026-12-19T01:00:00Z"},
		{nil, "2026-12-19T04:00:00Z"},
	} {
		_, err := f.db.Exec(`INSERT INTO runs (repository_id, playbook, arguments_json, dry_run, tags_json,
			skip_tags_json, timeout_seconds, status, message, notes_json, commit_hash, used_last_commit,
			ansible_version, started_by, started_at, project_id, task_id)
			VALUES (?, 'playbooks/a.yml', '{}', 0, '[]', '[]', 60, 'failed', '', '[]', '', 0, '', 'admin', ?, 1, ?)`,
			f.repo, run.at, run.task)
		if err != nil {
			t.Fatal(err)
		}
	}
	list, err := f.svc.List(f.ctx, 1, Filter{})
	if err != nil || len(list) != 2 {
		t.Fatalf("list: %d tasks, err %v", len(list), err)
	}
	for i, want := range []string{"2026-12-19T01:00:00Z", "2026-12-19T02:00:00Z"} {
		if last := list[i].LastRun; last == nil || last.StartedAt != want || last.Status != "failed" {
			t.Errorf("task %d: last run %+v, want failed at %s", list[i].ID, last, want)
		}
	}
}

func TestTaskCreateReadAndRefuse(t *testing.T) {
	f := newFixture(t)
	task := f.create(t, "Fetch a file", Field{Variable: "path", Label: "Path", Kind: KindText, Required: true})
	if task.Slug != "fetch-a-file" || task.Version != 1 || task.Origin != OriginApp || task.PlaybookStatus != PlaybookPresent {
		t.Errorf("new task: %+v", task)
	}
	if strings.Join(task.PlaybookHosts, ",") != "web" || len(task.Fields) != 1 || task.Fields[0].Choices == nil {
		t.Errorf("hosts %v, fields %+v", task.PlaybookHosts, task.Fields)
	}
	if task.CreatedByUserID == nil || *task.CreatedByUserID != 1 {
		t.Errorf("created by %v", task.CreatedByUserID)
	}
	_, err := f.svc.Create(f.ctx, 1, Input{RepositoryID: f.repo, Definition: Definition{Playbook: "playbooks/a.yml", Name: "Fetch a file", TimeoutSeconds: 1}}, false)
	var taken *SlugTakenError
	if !errors.As(err, &taken) || taken.Slug != "fetch-a-file" {
		t.Errorf("same slug: %v", err)
	}
	_, err = f.svc.Create(f.ctx, 1, Input{RepositoryID: f.repo, Definition: Definition{Playbook: "playbooks/nope.yml", Name: "X", TimeoutSeconds: 1}}, false)
	var pnf *PlaybookNotFoundError
	if !errors.As(err, &pnf) {
		t.Errorf("missing playbook: %v", err)
	}
	if _, err = f.svc.Create(f.ctx, 2, Input{RepositoryID: f.repo, Definition: Definition{Playbook: "playbooks/a.yml", Name: "X", TimeoutSeconds: 1}}, false); !errors.Is(err, ErrRepositoryNotFound) {
		t.Errorf("another project's repository: %v", err)
	}
	if _, err := f.svc.Get(f.ctx, 2, task.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("task under another project: %v", err)
	}
}

func TestTaskFieldRules(t *testing.T) {
	cases := []struct {
		name   string
		fields []Field
		want   string
	}{
		{"reserved", []Field{{Variable: "ansible_x", Label: "x", Kind: KindText}}, "fields.0.variable"},
		{"repeated", []Field{{Variable: "a", Label: "a", Kind: KindText}, {Variable: "a", Label: "b", Kind: KindText}}, "fields.1.variable"},
		{"choice without choices", []Field{{Variable: "a", Label: "a", Kind: KindChoice}}, "fields.0.choices"},
		{"default of the wrong kind", []Field{{Variable: "n", Label: "n", Kind: KindNumber, Default: "five"}}, "fields.0.default"},
		{"default not a choice", []Field{{Variable: "c", Label: "c", Kind: KindChoice, Choices: []any{"a", "b"}, Default: "z"}}, "fields.0.default"},
		{"unknown kind", []Field{{Variable: "p", Label: "p", Kind: "password"}}, "fields.0.kind"},
		{"choices on a text", []Field{{Variable: "t", Label: "t", Kind: KindText, Choices: []any{"a"}}}, "fields.0.choices"},
		{"no label", []Field{{Variable: "t", Kind: KindText}}, "fields.0.label"},
	}
	for _, c := range cases {
		_, ferr := Definition{Playbook: "p.yml", Name: "x", TimeoutSeconds: 1, Fields: c.fields}.Check()
		if ferr == nil || ferr.Field != c.want {
			t.Errorf("%s: got %v, want an error on %s", c.name, ferr, c.want)
		}
	}
	good := []Field{{Variable: "n", Label: "n", Kind: KindNumber, Default: num("5")},
		{Variable: "c", Label: "c", Kind: KindChoice, Choices: []any{"a", num("2")}, Default: num("2.0")},
		{Variable: "y", Label: "y", Kind: KindYesNo, Default: false}}
	if _, ferr := (Definition{Playbook: "p.yml", Name: "x", TimeoutSeconds: 1, Fields: good}).Check(); ferr != nil {
		t.Errorf("good form refused: %v", ferr)
	}
}

func TestTaskEditVersionsAndConflict(t *testing.T) {
	f := newFixture(t)
	task := f.create(t, "Ping")
	name := "Ping them all"
	edited, err := f.svc.Edit(f.ctx, 1, task.ID, Change{BaseVersion: 1, Name: &name, Note: "clearer"})
	if err != nil {
		t.Fatal(err)
	}
	if edited.Version != 2 || edited.Name != name || edited.Slug != "ping" {
		t.Errorf("edited: %+v", edited)
	}
	late := "late"
	_, err = f.svc.Edit(f.ctx, 1, task.ID, Change{BaseVersion: 1, Summary: &late})
	var ce *ChangedError
	if !errors.As(err, &ce) || ce.Version != 2 {
		t.Errorf("stale edit: %v", err)
	}
	same, err := f.svc.Edit(f.ctx, 1, task.ID, Change{BaseVersion: 2, Name: &name})
	if err != nil || same.Version != 2 {
		t.Errorf("an edit that changes nothing made a version: %v %d", err, same.Version)
	}
	d, err := f.svc.VersionDetail(f.ctx, 1, task.ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := json.Marshal(d.Changes); string(got) != `{"name":["Ping","Ping them all"]}` || d.Note != "clearer" || d.SavedBy != "admin" {
		t.Errorf("version 2: changes %s note %q by %q", got, d.Note, d.SavedBy)
	}
	v1, err := f.svc.VersionDetail(f.ctx, 1, task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := json.Marshal(v1); !strings.Contains(string(got), `"changes":{}`) {
		t.Errorf("version 1 should have changes {}: %s", got)
	}
	if _, err := f.svc.VersionDetail(f.ctx, 1, task.ID, 9); !errors.Is(err, ErrVersionNotFound) {
		t.Errorf("version 9: %v", err)
	}
}

func TestTaskRestore(t *testing.T) {
	f := newFixture(t)
	task := f.create(t, "Ping")
	timeout := 60
	if _, err := f.svc.Edit(f.ctx, 1, task.ID, Change{BaseVersion: 1, TimeoutSeconds: &timeout}); err != nil {
		t.Fatal(err)
	}
	stale := 1
	var ce *ChangedError
	if _, err := f.svc.Restore(f.ctx, 1, task.ID, 1, &stale); !errors.As(err, &ce) {
		t.Errorf("restore from a stale base: %v", err)
	}
	restored, err := f.svc.Restore(f.ctx, 1, task.ID, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if restored.Version != 3 || restored.TimeoutSeconds != DefaultTimeout {
		t.Errorf("restored: version %d timeout %d", restored.Version, restored.TimeoutSeconds)
	}
	list, err := f.svc.Versions(f.ctx, 1, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 || list[0].Note != "Restored version 1" || list[0].Version != 3 || list[2].Version != 1 {
		t.Errorf("versions: %+v", list)
	}
	v2, _ := f.svc.VersionDetail(f.ctx, 1, task.ID, 2)
	if v2.Definition.TimeoutSeconds != 60 {
		t.Errorf("version 2 was rewritten: %+v", v2.Definition)
	}
}

func TestTaskArchive(t *testing.T) {
	f := newFixture(t)
	task := f.create(t, "Ping")
	if _, err := f.svc.SetArchived(f.ctx, 1, task.ID, true); err != nil {
		t.Fatal(err)
	}
	list, _ := f.svc.List(f.ctx, 1, Filter{})
	all, _ := f.svc.List(f.ctx, 1, Filter{Archived: true})
	if len(list) != 0 || len(all) != 1 || all[0].ArchivedAt == nil {
		t.Errorf("archived task: listed %d, with archived %d", len(list), len(all))
	}
	name := "x"
	if _, err := f.svc.Edit(f.ctx, 1, task.ID, Change{BaseVersion: 1, Name: &name}); !errors.Is(err, ErrArchived) {
		t.Errorf("edit an archived task: %v", err)
	}
	if _, err := f.svc.SetArchived(f.ctx, 1, task.ID, true); err != nil {
		t.Errorf("archive twice: %v", err)
	}
	back, err := f.svc.SetArchived(f.ctx, 1, task.ID, false)
	if err != nil || back.ArchivedAt != nil {
		t.Errorf("unarchive: %v %v", err, back.ArchivedAt)
	}
	if got := strings.Join(f.actions(t), ","); got != "task.created,task.archived,task.unarchived" {
		t.Errorf("events: %s", got)
	}
}

func TestTaskPlaybookStatusAfterSync(t *testing.T) {
	f := newFixture(t)
	task := f.create(t, "Ping")
	if err := f.svc.AfterSync(f.ctx, f.repo, scanWith("playbooks/b.yml")); err != nil {
		t.Fatal(err)
	}
	got, _ := f.svc.Get(f.ctx, 1, task.ID)
	if got.PlaybookStatus != PlaybookMissing || len(got.PlaybookHosts) != 0 {
		t.Errorf("after the playbook went: %s %v", got.PlaybookStatus, got.PlaybookHosts)
	}
	broken := scanWith()
	broken.Unreadable = []repos.Unreadable{{Path: "playbooks/a.yml", Reason: "not YAML"}}
	if err := f.svc.AfterSync(f.ctx, f.repo, broken); err != nil {
		t.Fatal(err)
	}
	if got, _ = f.svc.Get(f.ctx, 1, task.ID); got.PlaybookStatus != PlaybookUnreadable {
		t.Errorf("unreadable playbook: %s", got.PlaybookStatus)
	}
	if err := f.svc.AfterSync(f.ctx, f.repo, scanWith("playbooks/a.yml")); err != nil {
		t.Fatal(err)
	}
	if got, _ = f.svc.Get(f.ctx, 1, task.ID); got.PlaybookStatus != PlaybookPresent {
		t.Errorf("after it came back: %s", got.PlaybookStatus)
	}
}

func TestTaskEvents(t *testing.T) {
	f := newFixture(t)
	task := f.create(t, "Ping")
	name := "Pong"
	if _, err := f.svc.Edit(f.ctx, 1, task.ID, Change{BaseVersion: 1, Name: &name}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Edit(f.ctx, 1, task.ID, Change{BaseVersion: 1, Name: &name}); err == nil {
		t.Fatal("stale edit accepted")
	}
	if _, err := f.svc.Restore(f.ctx, 1, task.ID, 1, nil); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.actions(t), ","); got != "task.created,task.updated,task.restored" {
		t.Errorf("events: %s", got)
	}
	var changes string
	if err := f.db.QueryRow(`SELECT changes_json FROM audit_events WHERE action = 'task.updated'`).Scan(&changes); err != nil {
		t.Fatal(err)
	}
	if changes != `{"name":["Ping","Pong"],"version":[1,2]}` {
		t.Errorf("task.updated changes: %s", changes)
	}
}

func TestArguments(t *testing.T) {
	d := Definition{Fields: []Field{
		{Variable: "path", Label: "Path", Kind: KindText, Required: true},
		{Variable: "lines", Label: "Lines", Kind: KindNumber, Default: num("500")},
		{Variable: "level", Label: "Level", Kind: KindChoice, Choices: []any{"info", "debug"}, Default: "info"},
		{Variable: "all", Label: "All", Kind: KindYesNo},
	}}
	args, ferr := d.Arguments(map[string]any{"path": "/var/log/syslog"})
	if ferr != nil {
		t.Fatal(ferr)
	}
	if got, _ := json.Marshal(args); string(got) != `{"level":"info","lines":500,"path":"/var/log/syslog"}` {
		t.Errorf("arguments: %s", got)
	}
	for _, c := range []struct {
		values map[string]any
		field  string
	}{
		{map[string]any{"path": "x", "other": 1}, "values.other"},
		{map[string]any{"path": "x", "lines": "many"}, "values.lines"},
		{map[string]any{"path": "x", "level": "loud"}, "values.level"},
		{map[string]any{}, "values.path"},
		{map[string]any{"path": ""}, "values.path"},
		{map[string]any{"path": "x", "all": "yes"}, "values.all"},
	} {
		if _, ferr := d.Arguments(c.values); ferr == nil || ferr.Field != c.field {
			t.Errorf("%v: got %v, want an error on %s", c.values, ferr, c.field)
		}
	}
}
