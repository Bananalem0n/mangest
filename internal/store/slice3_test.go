package store

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestMigrationsMatchTheSchema: migrations 0012 and 0013 are the schema's
// sections of those numbers.
func TestMigrationsMatchTheSchema(t *testing.T) {
	schema, err := os.ReadFile(filepath.Join("..", "..", "docs", "data-model", "data-model.sql"))
	if err != nil {
		t.Fatal(err)
	}
	sections := map[string]string{}
	starts := regexp.MustCompile(`(?m)^-{70,}\n-- (\d{4}) `).FindAllStringSubmatchIndex(string(schema), -1)
	for i, m := range starts {
		end := len(schema)
		if i+1 < len(starts) {
			end = starts[i+1][0]
		}
		sections[string(schema[m[2]:m[3]])] = strings.TrimRight(string(schema[m[0]:end]), "\n") + "\n"
	}
	banner := regexp.MustCompile(`^-{70,}\n-- \d{4} [^\n]+\n-{70,}\n+`)
	for _, v := range []int{12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 35, 39} {
		name := embeddedName(t, v)
		body, err := os.ReadFile(filepath.Join("migrations", name))
		if err != nil {
			t.Fatal(err)
		}
		want := sections[name[:4]]
		if want == "" {
			t.Fatalf("the schema has no section %s", name[:4])
		}
		if !strings.HasPrefix(string(body), "---") {
			want = banner.ReplaceAllString(want, "")
		}
		if string(body) != want {
			t.Errorf("%s differs from the schema's section %s", name, name[:4])
		}
	}
	if !strings.Contains(sections["0012"], "created_by      INTEGER REFERENCES users (id),  -- NULL") {
		t.Error("section 0012 still makes tasks.created_by NOT NULL")
	}
}

// TestSlice3MigrationsOnASlice2Database applies 0012 and 0013 to a slice-2
// database with rows in it, then checks what the upgrade must keep.
func TestSlice3MigrationsOnASlice2Database(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	slice1Sample(t, dir)
	s, err := open(ctx, dir, migrationsUpTo(t, 11, nil))
	if err != nil {
		t.Fatal(err)
	}
	db := s.DB()
	for _, q := range []string{
		`INSERT INTO users (id, email, display_name, created_at) VALUES (2, 'sari@example.test', 'sari', '` + sampleTime + `')`,
		`INSERT INTO user_groups (id, slug, name, created_by, created_at) VALUES (1, 'techs', 'Techs', 1, '` + sampleTime + `'), (2, 'dba', 'DBA', 1, '` + sampleTime + `')`,
		`INSERT INTO user_group_members (group_id, user_id, added_by, added_at) VALUES (1, 2, 1, '` + sampleTime + `')`,
		`INSERT INTO project_groups (project_id, group_id, role, added_by, added_at) VALUES (1, 1, 'viewer', 1, '` + sampleTime + `')`,
	} {
		mustExec(t, db, q)
	}
	s.Close()

	for v := 12; v <= 13; v++ {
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
	s, err = Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	db = s.DB()
	one := func(query string) string {
		t.Helper()
		rows := queryRows(t, db, query)
		if len(rows) != 1 {
			t.Fatalf("%s: %d rows", query, len(rows))
		}
		return pyTuple(rows[0])
	}
	refuses := func(query string, args ...any) string { t.Helper(); return refusal(t, db, query, args...) }
	type line struct{ name, got, want string }
	lines := []line{
		{"old run", one(`SELECT task_id, task_name, task_version, inventory_repository_id, inventory_commit FROM runs WHERE id = 1`), "(None, '', None, None, '')"},
		{"old repository", one(`SELECT task_files FROM repositories WHERE id = 1`), "(0,)"},
	}
	task := `INSERT INTO tasks (project_id, repository_id, playbook, slug, name, origin, created_by, created_at, updated_by, updated_at)
		VALUES (1, 1, 'playbooks/ping.yml', ?, 'Ping', ?, ?, ?, ?, ?)`
	lines = append(lines,
		line{"app task", refuses(task, "ping", "app", 1, sampleTime, 1, sampleTime), "allowed"},
		line{"file task with no person", refuses(task, "from-file", "file", nil, sampleTime, nil, sampleTime), "allowed"},
		line{"origin 'git'", refuses(task, "x", "git", 1, sampleTime, 1, sampleTime), "CHECK constraint failed"},
		line{"new task", one(`SELECT origin, version, source_path, source_error FROM tasks WHERE slug = 'from-file'`), "('file', 1, '', '')"},
	)
	field := `INSERT INTO task_fields (task_id, position, variable, label, kind) VALUES (1, ?, ?, 'x', ?)`
	version := `INSERT INTO task_versions (task_id, version, definition_json, saved_by, saved_at) VALUES (1, ?, '{}', ?, ?)`
	grant := `INSERT INTO task_groups (project_id, task_id, group_id, added_by, added_at) VALUES (1, 1, ?, 1, ?)`
	lines = append(lines,
		line{"field named ansible_user", refuses(field, 0, "ansible_user", "text"), "CHECK constraint failed"},
		line{"field of kind password", refuses(field, 0, "pw", "password"), "CHECK constraint failed"},
		line{"field", refuses(field, 0, "path", "text"), "allowed"},
		line{"version 1", refuses(version, 1, 1, sampleTime), "allowed"},
		line{"version 1 again", refuses(version, 1, 1, sampleTime), "UNIQUE constraint failed"},
		line{"version 0", refuses(version, 0, 1, sampleTime), "CHECK constraint failed"},
		line{"version read from a file", refuses(version, 2, nil, sampleTime), "allowed"},
		line{"task handed to a group with no role in the project", refuses(grant, 2, sampleTime), "FOREIGN KEY constraint failed"},
		line{"task handed to a group with a role", refuses(grant, 1, sampleTime), "allowed"},
	)
	mustExec(t, db, `DELETE FROM project_groups WHERE group_id = 1`)
	lines = append(lines, line{"group out of the project takes its tasks", one(`SELECT count(*) FROM task_groups`), "(0,)"})
	mustExec(t, db, `DELETE FROM tasks WHERE id = 1`)
	lines = append(lines,
		line{"versions and fields go with a deleted task", one(`SELECT (SELECT count(*) FROM task_versions), (SELECT count(*) FROM task_fields)`), "(0, 0)"},
		line{"foreign_key_check", pyValue(len(queryRows(t, db, `PRAGMA foreign_key_check`))), "0"},
	)
	for _, l := range lines {
		if l.got != l.want {
			t.Errorf("%s: got %s, want %s", l.name, l.got, l.want)
		}
	}
}
