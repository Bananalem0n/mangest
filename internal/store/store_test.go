package store

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func countRows(t *testing.T, s *Store, query string) int {
	t.Helper()
	var n int
	if err := s.DB().QueryRowContext(context.Background(), query).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func TestOpenCreatesMissingDataFolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "b", "data")

	s, err := Open(context.Background(), dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()

	if _, err := os.Stat(filepath.Join(dir, "mangest.db")); err != nil {
		t.Fatalf("mangest.db was not created: %v", err)
	}
}

func TestOpenTwiceAppliesEachEmbeddedMigrationOnce(t *testing.T) {
	dir := t.TempDir()
	files, err := loadMigrations(embedded)
	if err != nil {
		t.Fatalf("loadMigrations: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("no embedded migrations")
	}

	for i := range 2 {
		s, err := Open(context.Background(), dir)
		if err != nil {
			t.Fatalf("Open #%d: %v", i+1, err)
		}
		want := len(files)
		if i == 1 {
			want = 0
		}
		if got := len(s.Applied()); got != want {
			t.Errorf("Open #%d applied %d migrations, want %d", i+1, got, want)
		}
		if got := countRows(t, s, "SELECT COUNT(*) FROM schema_migrations"); got != len(files) {
			t.Errorf("Open #%d: schema_migrations has %d rows, want %d", i+1, got, len(files))
		}
		if err := s.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
	}
}

// A migration that inserts a row shows a second application as a second row.
func TestOpenTwiceRunsMigrationSQLOnce(t *testing.T) {
	dir := t.TempDir()
	fsys := fstest.MapFS{
		"0001_create.sql": {Data: []byte("CREATE TABLE t (n INTEGER NOT NULL);")},
		"0002_insert.sql": {Data: []byte("INSERT INTO t (n) VALUES (1);\nINSERT INTO t (n) VALUES (2);")},
	}

	for i := range 2 {
		s, err := open(context.Background(), dir, fsys)
		if err != nil {
			t.Fatalf("open #%d: %v", i+1, err)
		}
		if got := countRows(t, s, "SELECT COUNT(*) FROM t"); got != 2 {
			t.Errorf("open #%d: t has %d rows, want 2", i+1, got)
		}
		s.Close()
	}
}

func TestMigrationsRunInNumericOrder(t *testing.T) {
	// 10 sorts before 9 as text. 10 needs the table 9 creates.
	fsys := fstest.MapFS{
		"9_create.sql":  {Data: []byte("CREATE TABLE t (n INTEGER NOT NULL);")},
		"10_insert.sql": {Data: []byte("INSERT INTO t (n) VALUES (10);")},
	}
	s, err := open(context.Background(), t.TempDir(), fsys)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer s.Close()

	if got := s.Applied(); len(got) != 2 || got[0] != 9 || got[1] != 10 {
		t.Errorf("applied %v, want [9 10]", got)
	}
}

func TestNewMigrationIsAppliedOnNextOpen(t *testing.T) {
	dir := t.TempDir()
	first := fstest.MapFS{
		"0001_create.sql": {Data: []byte("CREATE TABLE t (n INTEGER NOT NULL);")},
	}
	s, err := open(context.Background(), dir, first)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	s.Close()

	second := fstest.MapFS{
		"0001_create.sql": first["0001_create.sql"],
		"0002_insert.sql": {Data: []byte("INSERT INTO t (n) VALUES (1);")},
	}
	s, err = open(context.Background(), dir, second)
	if err != nil {
		t.Fatalf("open with a new migration: %v", err)
	}
	defer s.Close()
	if got := s.Applied(); len(got) != 1 || got[0] != 2 {
		t.Errorf("applied %v, want [2]", got)
	}
}

func TestFailedMigrationIsNotRecorded(t *testing.T) {
	dir := t.TempDir()
	broken := fstest.MapFS{
		"0001_create.sql": {Data: []byte("CREATE TABLE t (n INTEGER NOT NULL);")},
		"0002_broken.sql": {Data: []byte("INSERT INTO t (n) VALUES (1);\nNOT SQL;")},
	}
	if s, err := open(context.Background(), dir, broken); err == nil {
		s.Close()
		t.Fatal("open succeeded with a broken migration")
	} else if !strings.Contains(err.Error(), "0002_broken.sql") {
		t.Errorf("error does not name the file: %v", err)
	}

	fixed := fstest.MapFS{
		"0001_create.sql": broken["0001_create.sql"],
		"0002_broken.sql": {Data: []byte("INSERT INTO t (n) VALUES (1);")},
	}
	s, err := open(context.Background(), dir, fixed)
	if err != nil {
		t.Fatalf("open after fixing: %v", err)
	}
	defer s.Close()
	if got := s.Applied(); len(got) != 1 || got[0] != 2 {
		t.Errorf("applied %v, want [2]", got)
	}
	// The failed attempt's first insert was rolled back with it.
	if got := countRows(t, s, "SELECT COUNT(*) FROM t"); got != 1 {
		t.Errorf("t has %d rows, want 1", got)
	}
}

func TestBadMigrationNamesAreRefused(t *testing.T) {
	cases := map[string]fstest.MapFS{
		"no number": {"create.sql": {Data: []byte("SELECT 1;")}},
		"zero":      {"0_create.sql": {Data: []byte("SELECT 1;")}},
		"duplicate": {
			"1_a.sql":  {Data: []byte("SELECT 1;")},
			"01_b.sql": {Data: []byte("SELECT 1;")},
		},
	}
	for name, fsys := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := loadMigrations(fsys); err == nil {
				t.Error("loadMigrations accepted it")
			}
		})
	}
}

func TestForeignKeysAreEnforced(t *testing.T) {
	s, err := Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	if got := countRows(t, s, "PRAGMA foreign_keys"); got != 1 {
		t.Errorf("foreign_keys = %d, want 1", got)
	}
}

func TestOpenPathWithSpecialCharacters(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "my data?#%")
	s, err := Open(context.Background(), dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	if _, err := os.Stat(filepath.Join(dir, "mangest.db")); err != nil {
		t.Fatalf("mangest.db is not where it should be: %v", err)
	}
}
