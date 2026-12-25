package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// sampleTime is the time on every sample row, as in the schema check.
const sampleTime = "2026-12-06T02:15:04Z"

// migrationsUpTo is the embedded migrations numbered up to last, with
// extra files added or put in place of one of them.
func migrationsUpTo(t *testing.T, last int, extra fstest.MapFS) fstest.MapFS {
	t.Helper()
	files, err := loadMigrations(embedded)
	if err != nil {
		t.Fatal(err)
	}
	out := fstest.MapFS{}
	for _, m := range files {
		if m.version <= last {
			out[m.name] = &fstest.MapFile{Data: []byte(m.sql)}
		}
	}
	for name, f := range extra {
		out[name] = f
	}
	return out
}

// embeddedName is the file name of the embedded migration with number v.
func embeddedName(t *testing.T, v int) string {
	t.Helper()
	files, err := loadMigrations(embedded)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range files {
		if m.version == v {
			return m.name
		}
	}
	t.Fatalf("no embedded migration %d", v)
	return ""
}

func mustExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func sampleTest(t *testing.T, status string, checks ...[2]string) string {
	t.Helper()
	type check struct {
		Name    string `json:"name"`
		Status  string `json:"status"`
		Message string `json:"message"`
		Detail  string `json:"detail"`
	}
	cs := []check{}
	for _, c := range checks {
		cs = append(cs, check{Name: c[0], Status: c[1]})
	}
	b, err := json.Marshal(map[string]any{"status": status, "tested_at": sampleTime, "checks": cs})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// slice1Sample makes a database in dir from migrations 0001 to 0005 and
// puts in it the rows docs/data-model/check.py
// puts in its slice-1 database.
func slice1Sample(t *testing.T, dir string) {
	t.Helper()
	s, err := open(context.Background(), dir, migrationsUpTo(t, 5, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	db := s.DB()
	ins := `INSERT INTO servers (name, connection, address, ssh_user, ssh_port, ssh_key_path, groups_json, uses_sudo, created_at, test_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	p, f, k := "passed", "failed", "skipped"
	mustExec(t, db, ins, "web-1", "ssh", "192.0.2.10", "deploy", 22, "/k", `["web","prod"]`, 1, sampleTime,
		sampleTest(t, p, [2]string{"login", p}, [2]string{"python", p}, [2]string{"sudo", p}))
	mustExec(t, db, ins, "db-1", "ssh", "192.0.2.20", "deploy", 22, "/k", `["db"]`, 1, sampleTime,
		sampleTest(t, f, [2]string{"login", f}, [2]string{"python", k}, [2]string{"sudo", k}))
	mustExec(t, db, ins, "edge-2", "ssh", "192.0.2.61", "deploy", 22, "/k", `[]`, 1, sampleTime,
		sampleTest(t, f, [2]string{"login", p}, [2]string{"python", p}, [2]string{"sudo", f}))
	mustExec(t, db, ins, "old-1", "ssh", "192.0.2.70", "deploy", 22, "/k", `[]`, 0, sampleTime,
		sampleTest(t, f, [2]string{"login", p}, [2]string{"python", f}))
	mustExec(t, db, ins, "gone", "local", "", "", 0, "", `[]`, 0, sampleTime,
		sampleTest(t, p, [2]string{"login", p}, [2]string{"python", p}))
	// Id 5 was given out and must never come back.
	mustExec(t, db, `DELETE FROM servers WHERE name = 'gone'`)
	mustExec(t, db, `INSERT INTO repositories (name, url, branch, commit_hash, synced_at, created_at)
		VALUES ('samples', '/tmp/x', 'main', 'abc', ?, ?)`, sampleTime, sampleTime)
	mustExec(t, db, `INSERT INTO runs (repository_id, playbook, arguments_json, dry_run, tags_json, skip_tags_json,
		timeout_seconds, status, reason, message, notes_json, commit_hash, used_last_commit, ansible_version, started_by, started_at)
		VALUES (1, 'playbooks/ping.yml', '{}', 0, '[]', '[]', 1800, 'succeeded', NULL, 'ok', '[]', 'abc', 0, '2.21', 'admin', ?)`, sampleTime)
	mustExec(t, db, `INSERT INTO run_servers (run_id, position, server_id, server_name, status, ok)
		VALUES (1, 0, 1, 'web-1', 'ok', 2)`)
}

// py prints rows the way the Python check prints them, so the expected
// lines below can be compared with that script's output by eye.
func py(rows [][]any) string {
	parts := make([]string, len(rows))
	for i, r := range rows {
		parts[i] = pyTuple(r)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func pyTuple(r []any) string {
	vals := make([]string, len(r))
	for i, v := range r {
		vals[i] = pyValue(v)
	}
	if len(vals) == 1 {
		return "(" + vals[0] + ",)"
	}
	return "(" + strings.Join(vals, ", ") + ")"
}

func pyValue(v any) string {
	switch v := v.(type) {
	case nil:
		return "None"
	case string:
		return "'" + v + "'"
	case []byte:
		return "'" + string(v) + "'"
	default:
		return fmt.Sprint(v)
	}
}

func queryRows(t *testing.T, db *sql.DB, query string, args ...any) [][]any {
	t.Helper()
	rows, err := db.Query(query, args...)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	out := [][]any{}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		out = append(out, vals)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// refusal names the rule that refused a statement the way SQLite's message
// starts, or is "allowed".
func refusal(t *testing.T, db *sql.DB, query string, args ...any) string {
	t.Helper()
	_, err := db.Exec(query, args...)
	if err == nil {
		return "allowed"
	}
	var se *sqlite.Error
	if errors.As(err, &se) {
		switch se.Code() {
		case sqlite3.SQLITE_CONSTRAINT_UNIQUE, sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY:
			return "UNIQUE constraint failed"
		case sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY:
			return "FOREIGN KEY constraint failed"
		case sqlite3.SQLITE_CONSTRAINT_CHECK:
			return "CHECK constraint failed"
		}
	}
	t.Fatalf("%s: %v", query, err)
	return ""
}

// TestSlice2SchemaOnSlice1Database repeats
// docs/data-model/check.py with the SQLite
// build mangest ships, applying 0006 to 0011 through the migration runner,
// and expects that script's lines, apart from those about tasks, which come
// with migration 0012.
func TestSlice2SchemaOnSlice1Database(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	slice1Sample(t, dir)

	// Each migration is applied alone, by a later Open, as an upgrade of a
	// data folder would apply it.
	for v := 6; v <= 11; v++ {
		s, err := open(ctx, dir, migrationsUpTo(t, v, nil))
		if err != nil {
			t.Fatalf("migration %d: %v", v, err)
		}
		if got := s.Applied(); len(got) != 1 || got[0] != v {
			t.Errorf("applied %v, want [%d]", got, v)
		}
		if got := queryRows(t, s.DB(), `PRAGMA foreign_key_check`); len(got) != 0 {
			t.Errorf("after migration %d: foreign_key_check %v", v, got)
		}
		s.Close()
	}

	s, err := open(ctx, dir, migrationsUpTo(t, 11, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	db := s.DB()
	q := func(query string, args ...any) string { t.Helper(); return py(queryRows(t, db, query, args...)) }
	one := func(query string, args ...any) string {
		t.Helper()
		rows := queryRows(t, db, query, args...)
		if len(rows) != 1 {
			t.Fatalf("%s: %d rows, want 1", query, len(rows))
		}
		if len(rows[0]) == 1 {
			return pyValue(rows[0][0])
		}
		return pyTuple(rows[0])
	}
	refuses := func(query string, args ...any) string { t.Helper(); return refusal(t, db, query, args...) }

	type line struct{ name, got, want string }
	var lines []line
	add := func(name, got, want string) { lines = append(lines, line{name, got, want}) }

	var tables []string
	for _, r := range queryRows(t, db, `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`) {
		tables = append(tables, "'"+r[0].(string)+"'")
	}
	// The script's 18 tables less tasks, task_fields and task_groups, and
	// with mangest's own schema_migrations.
	add("tables", "["+strings.Join(tables, ", ")+"]",
		"['audit_events', 'environments', 'inventory_sources', 'project_groups', 'project_members', 'projects', "+
			"'repositories', 'run_servers', 'runs', 'schema_migrations', 'server_groups', 'servers', 'sessions', "+
			"'user_group_members', 'user_groups', 'users']")
	add("foreign_key_check", q(`PRAGMA foreign_key_check`), "[]")
	add("integrity_check", one(`PRAGMA integrity_check`), "'ok'")
	add("servers kept", q(`SELECT id, name, project_id, environment_id, origin, status FROM servers ORDER BY id`),
		"[(1, 'web-1', 1, 1, 'manual', 'ready'), (2, 'db-1', 1, 1, 'manual', 'unreachable'), "+
			"(3, 'edge-2', 1, 1, 'manual', 'sudo_failed'), (4, 'old-1', 1, 1, 'manual', 'failed')]")
	add("groups moved", q(`SELECT server_id, name FROM server_groups ORDER BY 1, 2`), "[(1, 'prod'), (1, 'web'), (2, 'db')]")
	add("run kept", q(`SELECT id, project_id, started_by, started_by_user_id FROM runs`)+
		q(`SELECT run_id, server_name, status, environment FROM run_servers`),
		"[(1, 1, 'admin', 1)][(1, 'web-1', 'ok', '')]")
	mustExec(t, db, `INSERT INTO servers (project_id, environment_id, name, connection, test_json, created_at)
		VALUES (1, 1, 'new-one', 'local', '{}', ?)`, sampleTime)
	add("deleted id 5 is not reused", one(`SELECT id FROM servers WHERE name = 'new-one'`), "6")
	mustExec(t, db, `INSERT INTO repositories (project_id, name, url, branch, commit_hash, synced_at, created_by, created_at)
		VALUES (1, 'ops', '/tmp/y', 'main', 'def', ?, 1, ?)`, sampleTime, sampleTime)
	add("new repository id", one(`SELECT id, writable, sync_status FROM repositories WHERE name = 'ops'`), "(2, 0, 'synced')")

	// The wall: a second project with its own environment and repository.
	mustExec(t, db, `INSERT INTO projects (id, slug, name, created_by, created_at) VALUES (2, 'field', 'Field sites', 1, ?)`, sampleTime)
	mustExec(t, db, `INSERT INTO environments (id, project_id, name, protected) VALUES (10, 2, 'production', 1)`)
	mustExec(t, db, `INSERT INTO repositories (id, project_id, name, url, branch, commit_hash, synced_at, created_by, created_at)
		VALUES (20, 2, 'samples', '/tmp/z', 'main', 'aaa', ?, 1, ?)`, sampleTime, sampleTime)
	add("same repository name in two projects", one(`SELECT count(*) FROM repositories WHERE name = 'samples'`), "2")
	server := `INSERT INTO servers (project_id, environment_id, name, connection, test_json, created_at) VALUES (?, ?, ?, 'local', '{}', ?)`
	add("same server name in two projects", refuses(server, 2, 10, "web-1", sampleTime), "allowed")
	add("same server name twice in one project", refuses(server, 1, 1, "web-1", sampleTime), "UNIQUE constraint failed")
	add("server in project 1 with project 2's environment", refuses(server, 1, 10, "x1", sampleTime), "FOREIGN KEY constraint failed")
	source := `INSERT INTO inventory_sources (project_id, repository_id, path, environment_id, created_by, created_at) VALUES (1, ?, ?, 1, 1, ?)`
	add("inventory file in project 1 on project 2's repository", refuses(source, 20, "hosts.ini", sampleTime), "FOREIGN KEY constraint failed")
	mustExec(t, db, `INSERT INTO inventory_sources (id, project_id, repository_id, path, environment_id, created_by, created_at)
		VALUES (5, 1, 1, 'inventories/prod.ini', 1, 1, ?)`, sampleTime)
	add("same inventory file followed twice", refuses(source, 1, "inventories/prod.ini", sampleTime), "UNIQUE constraint failed")
	add("inventory server without a source", refuses(`INSERT INTO servers (project_id, environment_id, name, origin, connection, test_json, created_at)
		VALUES (1, 1, 'x2', 'inventory', 'local', '{}', ?)`, sampleTime), "CHECK constraint failed")
	add("inventory server with project 2's project id", refuses(`INSERT INTO servers
		(project_id, environment_id, name, origin, inventory_source_id, connection, test_json, created_at)
		VALUES (2, 10, 'x3', 'inventory', 5, 'local', '{}', ?)`, sampleTime), "FOREIGN KEY constraint failed")
	mustExec(t, db, `INSERT INTO servers (project_id, environment_id, name, origin, inventory_source_id, connection, address, test_json, created_at)
		VALUES (1, 1, 'web-5', 'inventory', 5, 'ssh', '192.0.2.14', '{}', ?)`, sampleTime)
	add("inventory server", one(`SELECT name, origin, in_inventory, status FROM servers WHERE name = 'web-5'`), "('web-5', 'inventory', 1, 'not_tested')")

	// Groups: a set of people handed a project with a role. The script's
	// task hand-overs, and whether a person may run a task, wait for 0012.
	for _, u := range []struct {
		id   int
		name string
	}{{2, "sari"}, {3, "budi"}, {4, "tono"}} {
		mustExec(t, db, `INSERT INTO users (id, email, display_name, created_at) VALUES (?, ?, ?, ?)`, u.id, u.name+"@example.test", u.name, sampleTime)
	}
	mustExec(t, db, `INSERT INTO user_groups (id, slug, name, created_by, created_at)
		VALUES (1, 'field-techs', 'Field technicians', 1, ?), (2, 'dba', 'Database team', 1, ?)`, sampleTime, sampleTime)
	mustExec(t, db, `INSERT INTO user_group_members (group_id, user_id, added_by, added_at) VALUES (1, 2, 1, ?), (2, 4, 1, ?)`, sampleTime, sampleTime)
	mustExec(t, db, `INSERT INTO project_members (project_id, user_id, role, added_by, added_at)
		VALUES (1, 3, 'viewer', 1, ?), (1, 4, 'operator', 1, ?)`, sampleTime, sampleTime)
	mustExec(t, db, `INSERT INTO project_groups (project_id, group_id, role, added_by, added_at) VALUES (1, 1, 'viewer', 1, ?)`, sampleTime)
	role := func(user int) string {
		t.Helper()
		var n sql.NullInt64
		err := db.QueryRow(`SELECT max(n) FROM (
			SELECT CASE role WHEN 'admin' THEN 3 WHEN 'operator' THEN 2 ELSE 1 END n FROM project_members WHERE project_id = :p AND user_id = :u
			UNION ALL SELECT CASE pg.role WHEN 'admin' THEN 3 WHEN 'operator' THEN 2 ELSE 1 END FROM project_groups pg
				JOIN user_group_members m ON m.group_id = pg.group_id WHERE pg.project_id = :p AND m.user_id = :u)`,
			sql.Named("p", 1), sql.Named("u", user)).Scan(&n)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(n.Int64)
	}
	add("sari (viewer through her group): role", role(2), "1")
	add("budi (viewer, in no group): role", role(3), "1")
	add("tono (operator): role", role(4), "2")
	add("group role 'root'", refuses(`INSERT INTO project_groups (project_id, group_id, role, added_by, added_at) VALUES (1, 2, 'root', 1, ?)`, sampleTime),
		"CHECK constraint failed")
	mustExec(t, db, `DELETE FROM project_groups WHERE project_id = 1 AND group_id = 1`)
	add("group taken out of the project: sari's role", role(2), "0")
	mustExec(t, db, `INSERT INTO project_groups (project_id, group_id, role, added_by, added_at) VALUES (1, 1, 'operator', 1, ?)`, sampleTime)
	mustExec(t, db, `DELETE FROM user_groups WHERE id = 1`)
	add("group deleted: members, project roles", "("+one(`SELECT count(*) FROM user_group_members WHERE group_id = 1`)+", "+
		one(`SELECT count(*) FROM project_groups WHERE group_id = 1`)+")", "(0, 0)")
	add("role 'root'", refuses(`INSERT INTO project_members (project_id, user_id, role, added_by, added_at) VALUES (2, 1, 'root', 1, ?)`, sampleTime),
		"CHECK constraint failed")
	add("server status 'python_missing' (folded into failed)", refuses(`UPDATE servers SET status = 'python_missing' WHERE id = 1`), "CHECK constraint failed")
	add("server status 'attention'", refuses(`UPDATE servers SET status = 'attention' WHERE id = 1`), "CHECK constraint failed")
	add("run server status 'stopped'", refuses(`UPDATE run_servers SET status = 'stopped' WHERE run_id = 1`), "allowed")
	mustExec(t, db, `DELETE FROM servers WHERE name = 'web-1'`)
	add("groups go with a deleted server", one(`SELECT count(*) FROM server_groups WHERE server_id = 1`), "0")
	add("past run keeps the deleted server", one(`SELECT server_id, server_name FROM run_servers WHERE run_id = 1`), "(1, 'web-1')")
	// Environments are named freely; a project's admins may be allowed to
	// keep groups of their own.
	add("environment with a free name", refuses(`INSERT INTO environments (project_id, name, protected, position) VALUES (1, 'Client A, live (EU)', 1, 5)`), "allowed")
	add("same environment name in another case", refuses(`INSERT INTO environments (project_id, name) VALUES (1, 'client a, LIVE (eu)')`), "UNIQUE constraint failed")
	add("same environment name in another project", refuses(`INSERT INTO environments (project_id, name) VALUES (2, 'Client A, live (EU)')`), "allowed")
	add("delegation is off unless the owner turns it on", q(`SELECT admins_manage_groups FROM projects ORDER BY id`), "[(0,), (0,)]")
	add("delegation value 2", refuses(`UPDATE projects SET admins_manage_groups = 2 WHERE id = 1`), "CHECK constraint failed")
	mustExec(t, db, `INSERT INTO user_groups (slug, name, created_by, created_at, project_id) VALUES ('night-shift', 'Night shift', 1, ?, 2)`, sampleTime)
	add("shared groups, and groups of project 2", "("+one(`SELECT count(*) FROM user_groups WHERE project_id IS NULL`)+", "+
		q(`SELECT slug FROM user_groups WHERE project_id = 2`)+")", "(1, [('night-shift',)])")
	add("group of a project that does not exist", refuses(`INSERT INTO user_groups (slug, name, created_by, created_at, project_id)
		VALUES ('x', 'x', 1, ?, 999)`, sampleTime), "FOREIGN KEY constraint failed")
	add("foreign_key_check after", q(`PRAGMA foreign_key_check`), "[]")

	for _, l := range lines {
		t.Logf("%s: %s", l.name, l.got)
		if l.got != l.want {
			t.Errorf("%s: got %s, want %s", l.name, l.got, l.want)
		}
	}
}

// TestRebuiltTablesKeepTheirIDCounters: an id given out before the change,
// to a row deleted since, is not given out again by any rebuilt table, and
// no counter is left under a rebuilt table's temporary name.
func TestRebuiltTablesKeepTheirIDCounters(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := open(ctx, dir, migrationsUpTo(t, 5, nil))
	if err != nil {
		t.Fatal(err)
	}
	db := s.DB()
	for _, name := range []string{"a", "b", "c"} {
		mustExec(t, db, `INSERT INTO servers (name, connection, created_at, test_json) VALUES (?, 'local', ?, 'null')`, name, sampleTime)
		mustExec(t, db, `INSERT INTO repositories (name, url, branch, commit_hash, synced_at, created_at) VALUES (?, '/r', 'main', 'abc', ?, ?)`,
			name, sampleTime, sampleTime)
		mustExec(t, db, `INSERT INTO runs (repository_id, playbook, arguments_json, dry_run, tags_json, skip_tags_json,
			timeout_seconds, status, message, notes_json, commit_hash, used_last_commit, ansible_version, started_by, started_at)
			VALUES (1, 'p.yml', '{}', 0, '[]', '[]', 1800, 'succeeded', '', '[]', 'abc', 0, '', ?, ?)`, "someone", sampleTime)
	}
	// The newest of each is gone, so only the counter remembers id 3.
	for _, table := range []string{"servers", "repositories", "runs"} {
		mustExec(t, db, `DELETE FROM `+table+` WHERE id = 3`)
	}
	s.Close()

	s, err = Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	db = s.DB()
	mustExec(t, db, `INSERT INTO servers (project_id, environment_id, name, connection, created_at, test_json) VALUES (1, 1, 'd', 'local', ?, 'null')`, sampleTime)
	mustExec(t, db, `INSERT INTO repositories (project_id, name, url, branch, commit_hash, synced_at, created_by, created_at)
		VALUES (1, 'd', '/r', 'main', 'abc', ?, 1, ?)`, sampleTime, sampleTime)
	mustExec(t, db, `INSERT INTO runs (repository_id, playbook, arguments_json, dry_run, tags_json, skip_tags_json,
		timeout_seconds, status, message, notes_json, commit_hash, used_last_commit, ansible_version, started_by, started_at)
		VALUES (1, 'p.yml', '{}', 0, '[]', '[]', 1800, 'succeeded', '', '[]', 'abc', 0, '', 'someone', ?)`, sampleTime)
	for _, table := range []string{"servers", "repositories", "runs"} {
		var id int64
		if err := db.QueryRow(`SELECT max(id) FROM ` + table).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if id != 4 {
			t.Errorf("new row of %s got id %d, want 4", table, id)
		}
	}
	if got := py(queryRows(t, db, `SELECT name FROM sqlite_sequence WHERE name LIKE '%\_new' ESCAPE '\'`)); got != "[]" {
		t.Errorf("counters left under a temporary name: %s", got)
	}
}

// snapshot is every schema entry and every row of every table, the id
// counters included.
func snapshot(t *testing.T, db *sql.DB) string {
	t.Helper()
	var b strings.Builder
	for _, r := range queryRows(t, db, `SELECT type, name, tbl_name, coalesce(sql, '') FROM sqlite_master ORDER BY type, name`) {
		fmt.Fprintln(&b, pyTuple(r))
		if r[0] == "table" {
			fmt.Fprintln(&b, py(queryRows(t, db, `SELECT * FROM "`+r[1].(string)+`" ORDER BY 1`)))
		}
	}
	return b.String()
}

// TestFailingSlice2MigrationLeavesDatabaseAsItWas: each of 0006 to 0011 runs
// in one transaction, so when it fails at its very end, after every one of
// its own statements has run, the database is as it was before it, and the
// real file still applies afterwards.
func TestFailingSlice2MigrationLeavesDatabaseAsItWas(t *testing.T) {
	ctx := context.Background()
	for v := 6; v <= 11; v++ {
		t.Run(fmt.Sprint(v), func(t *testing.T) {
			dir := t.TempDir()
			slice1Sample(t, dir)
			s, err := open(ctx, dir, migrationsUpTo(t, v-1, nil))
			if err != nil {
				t.Fatal(err)
			}
			before := snapshot(t, s.DB())
			s.Close()

			name := embeddedName(t, v)
			body, err := fs.ReadFile(embedded, name)
			if err != nil {
				t.Fatal(err)
			}
			broken := migrationsUpTo(t, v-1, fstest.MapFS{
				name: {Data: append(body, "\nINSERT INTO no_such_table VALUES (1);\n"...)},
			})
			if s, err := open(ctx, dir, broken); err == nil {
				s.Close()
				t.Fatal("open succeeded with a failing migration")
			} else if !strings.Contains(err.Error(), name) {
				t.Errorf("error does not name %s: %v", name, err)
			}

			s, err = open(ctx, dir, migrationsUpTo(t, v-1, nil))
			if err != nil {
				t.Fatal(err)
			}
			if after := snapshot(t, s.DB()); after != before {
				t.Errorf("the failed migration changed the database.\nbefore:\n%s\nafter:\n%s", before, after)
			}
			s.Close()

			s, err = open(ctx, dir, migrationsUpTo(t, v, nil))
			if err != nil {
				t.Fatalf("the real migration after the failed one: %v", err)
			}
			defer s.Close()
			if got := s.Applied(); len(got) != 1 || got[0] != v {
				t.Errorf("applied %v, want [%d]", got, v)
			}
		})
	}
}
