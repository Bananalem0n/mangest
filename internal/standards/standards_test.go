package standards

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"mangest/internal/store"
)

var now = time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)

type fixture struct {
	t   *testing.T
	db  *sql.DB
	svc *Service
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	st, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	f := &fixture{t: t, db: st.DB()}
	f.exec(`INSERT INTO repositories (project_id, name, url, branch, commit_hash, synced_at, created_by, created_at)
		VALUES (1, 'pack', '/tmp/pack', 'main', 'abc', '2026-12-07T00:00:00Z', 1, '2026-12-07T00:00:00Z')`)
	f.svc = New(f.db, Config{Now: func() time.Time { return now }})
	return f
}

func (f *fixture) exec(q string, args ...any) int64 {
	f.t.Helper()
	res, err := f.db.Exec(q, args...)
	if err != nil {
		f.t.Fatalf("%s: %v", q, err)
	}
	id, _ := res.LastInsertId()
	return id
}

func (f *fixture) env(name string, protected bool) int64 {
	return f.exec(`INSERT INTO environments (project_id, name, protected, position) VALUES (1, ?, ?, 5)`, name, protected)
}

func (f *fixture) server(name string, env int64, groups ...string) int64 {
	id := f.exec(`INSERT INTO servers (project_id, environment_id, name, connection, test_json, created_at)
		VALUES (1, ?, ?, 'local', '{}', '2026-12-07T00:00:00Z')`, env, name)
	for _, g := range groups {
		f.exec(`INSERT INTO server_groups (server_id, name) VALUES (?, ?)`, id, g)
	}
	return id
}

// standard makes a task at version, marked as a standard and pinned to
// group in env.
func (f *fixture) standard(name string, version int, env int64, group string) int64 {
	id := f.task(name, version)
	f.exec(`INSERT INTO task_standards (task_id, marked_by, marked_at) VALUES (?, 1, '2026-12-07T00:00:00Z')`, id)
	f.exec(`INSERT INTO task_pins (task_id, position, environment_id, group_name) VALUES (?, 0, ?, ?)`, id, env, group)
	return id
}

func (f *fixture) task(name string, version int) int64 {
	return f.exec(`INSERT INTO tasks (project_id, repository_id, playbook, slug, name, version, created_by, created_at, updated_by, updated_at)
		VALUES (1, 1, 'playbooks/a.yml', lower(replace(?, ' ', '-')), ?, ?, 1, '2026-12-07T00:00:00Z', 1, '2026-12-07T00:00:00Z')`, name, name, version)
}

type result struct {
	server           int64
	status           string // "" for NULL
	changed, skipped int
}

type run struct {
	task     any // int64, or nil for a custom run
	version  int
	dry      bool
	status   string
	reason   string
	finished time.Time
}

func (f *fixture) run(r run, results ...result) int64 {
	f.t.Helper()
	var reason, finished any
	if r.reason != "" {
		reason = r.reason
	}
	if r.status != "running" {
		finished = r.finished.Format(time.RFC3339)
	}
	id := f.exec(`INSERT INTO runs (repository_id, playbook, arguments_json, dry_run, tags_json, skip_tags_json, timeout_seconds,
		status, reason, message, notes_json, commit_hash, used_last_commit, ansible_version, started_by, started_at, finished_at,
		project_id, task_id, task_version)
		VALUES (1, 'playbooks/a.yml', '{}', ?, '[]', '[]', 60, ?, ?, '', '[]', 'abc', 0, '2.21', 'admin', ?, ?, 1, ?, ?)`,
		r.dry, r.status, reason, r.finished.Add(-time.Minute).Format(time.RFC3339), finished, r.task, r.version)
	for i, x := range results {
		var status any
		if x.status != "" {
			status = x.status
		}
		f.exec(`INSERT INTO run_servers (run_id, position, server_id, server_name, status, changed, skipped)
			VALUES (?, ?, ?, (SELECT name FROM servers WHERE id = ?), ?, ?, ?)`, id, i, x.server, x.server, status, x.changed, x.skipped)
	}
	return id
}

func (f *fixture) grid() Grid {
	f.t.Helper()
	g, err := f.svc.Grid(context.Background(), 1)
	if err != nil {
		f.t.Fatal(err)
	}
	return g
}

func cellOf(t *testing.T, g Grid, task, server int64) Cell {
	t.Helper()
	for _, c := range g.Cells {
		if c.TaskID == task && c.ServerID == server {
			return c
		}
	}
	t.Fatalf("no cell for task %d, server %d in %+v", task, server, g.Cells)
	return Cell{}
}

func hasCell(g Grid, task, server int64) bool {
	for _, c := range g.Cells {
		if c.TaskID == task && c.ServerID == server {
			return true
		}
	}
	return false
}

var hourAgo = now.Add(-time.Hour)

// docs/api-slice-8.md, "State": each state from a fixture of runs.
func TestEachState(t *testing.T) {
	f := newFixture(t)
	names := []string{"dry-ok", "real-changed", "dry-changed", "failed", "unreachable", "never", "cancelled", "broken", "stopped", "real-ok"}
	ids := map[string]int64{}
	for _, n := range names {
		ids[n] = f.server(n, 1, "web")
	}
	std := f.standard("Clock in sync", 1, 1, "web")
	ok := run{task: std, version: 1, dry: true, status: "succeeded", finished: hourAgo}
	f.run(ok, result{server: ids["dry-ok"], status: "ok", skipped: 1})
	f.run(run{task: std, version: 1, status: "succeeded", finished: hourAgo}, result{server: ids["real-changed"], status: "changed", changed: 4, skipped: 2})
	f.run(run{task: std, version: 1, status: "succeeded", finished: hourAgo}, result{server: ids["real-ok"], status: "ok"})
	diff := f.run(ok, result{server: ids["dry-changed"], status: "changed", changed: 3, skipped: 2})
	f.run(run{task: std, version: 1, dry: true, status: "failed", reason: "server_failed", finished: hourAgo},
		result{server: ids["failed"], status: "failed"}, result{server: ids["unreachable"], status: "unreachable"})
	// A run that did not finish never says meets, whatever its result.
	f.run(run{task: std, version: 1, dry: true, status: "cancelled", reason: "cancelled", finished: hourAgo},
		result{server: ids["cancelled"], status: "ok"}, result{server: ids["stopped"], status: "stopped"})
	f.run(run{task: std, version: 1, dry: true, status: "failed", reason: "ansible_error", finished: hourAgo},
		result{server: ids["broken"], status: "not_targeted"})

	g := f.grid()
	want := map[string]string{
		"dry-ok": "meets", "real-changed": "meets", "real-ok": "meets", "dry-changed": "differs", "failed": "failed",
		"unreachable": "unreachable", "never": "not_checked", "cancelled": "failed", "broken": "failed", "stopped": "failed",
	}
	for n, w := range want {
		if got := cellOf(t, g, std, ids[n]).State; got != w {
			t.Errorf("%s: state %s, want %s", n, got, w)
		}
	}
	d := cellOf(t, g, std, ids["dry-changed"])
	if d.Changes != 3 || d.UntestedSteps != 2 || d.RunID == nil || *d.RunID != diff || d.DryRun == nil || !*d.DryRun ||
		d.CheckedAt == nil || !d.CheckedAt.Equal(hourAgo) || d.Stale {
		t.Errorf("differs cell: %+v", d)
	}
	if c := cellOf(t, g, std, ids["dry-ok"]); c.UntestedSteps != 1 {
		t.Errorf("a dry run's skipped steps: untested_steps %d, want 1", c.UntestedSteps)
	}
	if c := cellOf(t, g, std, ids["real-changed"]); c.UntestedSteps != 0 || c.Changes != 4 || *c.DryRun {
		t.Errorf("a real run: %+v, want no untested steps, 4 changes", c)
	}
	if c := cellOf(t, g, std, ids["never"]); c.RunID != nil || c.CheckedAt != nil || c.DryRun != nil || c.Stale || c.Changes != 0 {
		t.Errorf("not checked: %+v", c)
	}

	st := g.Standards[0]
	if st.TaskID != std || st.Name != "Clock in sync" || st.Version != 1 || len(st.ServerIDs) != len(names) || len(st.Pins) != 1 || st.Pins[0].GroupName != "web" {
		t.Errorf("standard: %+v", st)
	}
	if st.Totals != (Totals{Meets: 3, Differs: 1, Failed: 4, Unreachable: 1, NotChecked: 1}) {
		t.Errorf("totals %+v", st.Totals)
	}
	if g.StaleAfterDays != 7 {
		t.Errorf("stale_after_days %d", g.StaleAfterDays)
	}
}

// The latest finished run that targeted the server wins.
func TestLatestRunWins(t *testing.T) {
	f := newFixture(t)
	web := f.server("web-1", 1, "web")
	other := f.server("web-2", 1, "web")
	std := f.standard("Updates", 1, 1, "web")
	f.run(run{task: std, version: 1, dry: true, status: "succeeded", finished: now.Add(-3 * time.Hour)}, result{server: web, status: "changed", changed: 2})
	fixed := f.run(run{task: std, version: 1, status: "succeeded", finished: now.Add(-2 * time.Hour)}, result{server: web, status: "changed", changed: 2})
	// Still running: not finished, so it does not count.
	f.run(run{task: std, version: 1, dry: true, status: "running"}, result{server: web})
	// Ran, but the playbook's hosts left web-1 out: it did not check web-1.
	f.run(run{task: std, version: 1, dry: true, status: "succeeded", finished: hourAgo},
		result{server: web, status: "not_targeted"}, result{server: other, status: "ok"})
	// A custom run of the same playbook is not a run of the task.
	f.run(run{task: nil, version: 0, dry: true, status: "succeeded", finished: hourAgo}, result{server: web, status: "changed", changed: 9})
	// Another task's run on the same server.
	plain := f.task("Something else", 1)
	f.run(run{task: plain, version: 1, dry: true, status: "succeeded", finished: hourAgo}, result{server: web, status: "failed"})

	g := f.grid()
	c := cellOf(t, g, std, web)
	if c.State != "meets" || c.RunID == nil || *c.RunID != fixed {
		t.Errorf("web-1: %+v, want meets from run %d", c, fixed)
	}
	if len(g.Standards) != 1 {
		t.Errorf("a task that is not a standard is in the answer: %+v", g.Standards)
	}

	// A newer failed check replaces the meets.
	f.run(run{task: std, version: 1, dry: true, status: "failed", reason: "server_failed", finished: now.Add(-time.Minute)}, result{server: web, status: "failed"})
	if c := cellOf(t, f.grid(), std, web); c.State != "failed" {
		t.Errorf("after a failed check: %s, want failed", c.State)
	}
	// A playbook that does not target any chosen server checks nothing either.
	f.run(run{task: std, version: 1, dry: true, status: "failed", reason: "no_servers_targeted", finished: now}, result{server: web, status: "not_targeted"})
	if c := cellOf(t, f.grid(), std, web); c.State != "failed" {
		t.Errorf("after a run that targeted no server: %s, want the failed check before it", c.State)
	}
}

// Stale by version and by age; a stale cell keeps its state.
func TestStale(t *testing.T) {
	f := newFixture(t)
	oldVersion := f.server("old-version", 1, "web")
	old := f.server("eight-days", 1, "web")
	recent := f.server("six-days", 1, "web")
	std := f.standard("Agent", 2, 1, "web")
	f.run(run{task: std, version: 1, dry: true, status: "succeeded", finished: hourAgo}, result{server: oldVersion, status: "ok"})
	f.run(run{task: std, version: 2, dry: true, status: "succeeded", finished: now.Add(-8 * 24 * time.Hour)}, result{server: old, status: "ok"})
	f.run(run{task: std, version: 2, dry: true, status: "succeeded", finished: now.Add(-6 * 24 * time.Hour)}, result{server: recent, status: "changed", changed: 1})

	g := f.grid()
	for _, c := range []struct {
		server int64
		state  string
		stale  bool
	}{{oldVersion, "meets", true}, {old, "meets", true}, {recent, "differs", false}} {
		got := cellOf(t, g, std, c.server)
		if got.State != c.state || got.Stale != c.stale {
			t.Errorf("server %d: %s stale %v, want %s stale %v", c.server, got.State, got.Stale, c.state, c.stale)
		}
	}
	if g.Standards[0].Totals.Stale != 2 || g.Standards[0].Totals.Meets != 2 {
		t.Errorf("totals %+v", g.Standards[0].Totals)
	}
}

// A server that leaves the pins, or the inventory, leaves the grid; a
// server no standard selects is not in it.
func TestServerLeavingThePins(t *testing.T) {
	f := newFixture(t)
	staging := f.env("staging", false)
	web := f.server("web-1", 1, "web")
	db := f.server("db-1", 1, "db")
	gone := f.server("gone-1", 1, "web")
	stage := f.server("web-s", staging, "web")
	std := f.standard("Updates", 1, 1, "web")
	f.run(run{task: std, version: 1, dry: true, status: "succeeded", finished: hourAgo}, result{server: web, status: "ok"}, result{server: gone, status: "ok"})

	g := f.grid()
	if !hasCell(g, std, web) || !hasCell(g, std, gone) || hasCell(g, std, db) || hasCell(g, std, stage) || len(g.Servers) != 2 {
		t.Fatalf("before: cells %+v, servers %+v", g.Cells, g.Servers)
	}
	f.exec(`DELETE FROM server_groups WHERE server_id = ?`, web)
	f.exec(`UPDATE servers SET in_inventory = 0 WHERE id = ?`, gone)
	g = f.grid()
	if len(g.Cells) != 0 || len(g.Servers) != 0 || len(g.Standards) != 1 || len(g.Standards[0].ServerIDs) != 0 {
		t.Errorf("after leaving: %+v", g)
	}
}

// Servers come with their environment and totals of their own; archived
// standards and other projects are left out.
func TestServersAndTotals(t *testing.T) {
	f := newFixture(t)
	prod := f.env("production", true)
	web := f.server("web-1", prod, "web", "all")
	api := f.server("api-1", prod, "all")
	a := f.standard("Agent", 1, prod, "all")
	b := f.standard("Clock", 1, prod, "web")
	archived := f.standard("Archived", 1, prod, "all")
	f.exec(`UPDATE tasks SET archived_at = '2026-12-10T00:00:00Z' WHERE id = ?`, archived)
	f.run(run{task: a, version: 1, dry: true, status: "succeeded", finished: hourAgo}, result{server: web, status: "changed", changed: 1}, result{server: api, status: "ok"})

	g := f.grid()
	if len(g.Standards) != 2 || g.Standards[0].Name != "Agent" || g.Standards[1].Name != "Clock" {
		t.Fatalf("standards %+v", g.Standards)
	}
	if len(g.Servers) != 2 || g.Servers[0].Name != "api-1" || g.Servers[1].Name != "web-1" {
		t.Fatalf("servers %+v", g.Servers)
	}
	s := g.Servers[1]
	if s.Environment.ID != prod || s.Environment.Name != "production" || !s.Environment.Protected {
		t.Errorf("environment %+v", s.Environment)
	}
	if s.Totals != (Totals{Differs: 1, NotChecked: 1}) || g.Servers[0].Totals != (Totals{Meets: 1}) {
		t.Errorf("server totals %+v, %+v", s.Totals, g.Servers[0].Totals)
	}
	// Cells in the order of standards, then servers.
	var order []string
	for _, c := range g.Cells {
		order = append(order, fmt.Sprintf("%d/%d", c.TaskID, c.ServerID))
	}
	if got, want := fmt.Sprint(order), fmt.Sprint([]string{fmt.Sprintf("%d/%d", a, api), fmt.Sprintf("%d/%d", a, web), fmt.Sprintf("%d/%d", b, web)}); got != want {
		t.Errorf("cells in order %s, want %s", got, want)
	}

	if g, err := f.svc.Grid(context.Background(), 2); err != nil || len(g.Standards) != 0 || g.Cells == nil || g.Servers == nil || g.Standards == nil {
		t.Errorf("another project: %+v, %v", g, err)
	}
}

// counting counts the queries the grid makes.
type counting struct {
	db *sql.DB
	n  int
}

func (c *counting) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	c.n++
	return c.db.QueryContext(ctx, q, args...)
}

func (c *counting) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	c.n++
	return c.db.QueryRowContext(ctx, q, args...)
}

// 50 servers and 6 standards: the same few queries as one of each, and
// every cell right.
func TestFiftyServersSixStandards(t *testing.T) {
	f := newFixture(t)
	var srvs []int64
	for i := range 50 {
		srvs = append(srvs, f.server(fmt.Sprintf("web-%02d", i), 1, "web"))
	}
	var stds []int64
	for i := range 6 {
		std := f.standard(fmt.Sprintf("Standard %d", i), 1, 1, "web")
		stds = append(stds, std)
		// Two runs each: an old check that differs, then one where every
		// third server still differs.
		var first, second []result
		for j, s := range srvs {
			first = append(first, result{server: s, status: "changed", changed: 1})
			if j%3 == 0 {
				second = append(second, result{server: s, status: "changed", changed: 2})
			} else {
				second = append(second, result{server: s, status: "ok"})
			}
		}
		f.run(run{task: std, version: 1, dry: true, status: "succeeded", finished: now.Add(-2 * time.Hour)}, first...)
		f.run(run{task: std, version: 1, dry: true, status: "succeeded", finished: hourAgo}, second...)
	}

	c := &counting{db: f.db}
	f.svc.q = c
	start := time.Now()
	g := f.grid()
	took := time.Since(start)
	if c.n > 3 {
		t.Errorf("%d queries for 50 servers and 6 standards, want at most 3", c.n)
	}
	if len(g.Cells) != 300 || len(g.Servers) != 50 || len(g.Standards) != 6 {
		t.Fatalf("%d cells, %d servers, %d standards", len(g.Cells), len(g.Servers), len(g.Standards))
	}
	for _, st := range g.Standards {
		if st.Totals != (Totals{Meets: 33, Differs: 17}) {
			t.Errorf("%s totals %+v", st.Name, st.Totals)
		}
	}
	if g.Servers[0].Totals != (Totals{Differs: 6}) || g.Servers[1].Totals != (Totals{Meets: 6}) {
		t.Errorf("server totals %+v, %+v", g.Servers[0].Totals, g.Servers[1].Totals)
	}
	if took > 2*time.Second {
		t.Errorf("the grid took %s", took)
	}

	one := newFixture(t)
	one.server("solo", 1, "web")
	one.standard("Only", 1, 1, "web")
	c1 := &counting{db: one.db}
	one.svc.q = c1
	one.grid()
	if c1.n != c.n {
		t.Errorf("%d queries for one cell, %d for 300: the count grows with the grid", c1.n, c.n)
	}
}
