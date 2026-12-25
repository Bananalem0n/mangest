// Package store opens mangest's SQLite database in the data folder and keeps
// its schema current with numbered SQL files embedded in the program.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"time"

	_ "modernc.org/sqlite"
)

// FileName is the database file inside the data folder.
const FileName = "mangest.db"

// Until mangest has projects and sign-in, every record belongs to the
// project and environment migration 0007 creates, and the account migration
// 0006 creates stands for the "admin" that slice 1 named as every starter.
const (
	DefaultProjectID     = 1
	DefaultEnvironmentID = 1
	AdminUserID          = 1
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// embedded holds the migrations shipped with the program, as a folder root.
var embedded = mustSub(migrationFiles, "migrations")

func mustSub(fsys fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(fsys, dir)
	if err != nil {
		panic(err)
	}
	return sub
}

// Store is an open database.
type Store struct {
	db      *sql.DB
	applied []int
}

// Open creates dataDir if it is missing, opens mangest.db inside it and
// applies every embedded migration that has not been applied before.
func Open(ctx context.Context, dataDir string) (*Store, error) {
	return open(ctx, dataDir, embedded)
}

func open(ctx context.Context, dataDir string, migrations fs.FS) (*Store, error) {
	files, err := loadMigrations(migrations)
	if err != nil {
		return nil, err
	}
	// 0700: the folder will hold known_hosts and repository checkouts.
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create data folder: %w", err)
	}
	abs, err := filepath.Abs(filepath.Join(dataDir, FileName))
	if err != nil {
		return nil, fmt.Errorf("database path: %w", err)
	}
	db, err := sql.Open("sqlite", dsn(abs))
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("open database %s: %w", abs, err)
	}
	applied, err := migrate(ctx, db, files)
	if err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, applied: applied}, nil
}

// OpenSnapshotSource opens the existing mangest.db in dataDir without
// applying migrations, for a reader such as a backup that must leave the
// data folder as it found it.
func OpenSnapshotSource(ctx context.Context, dataDir string) (*sql.DB, error) {
	abs, err := filepath.Abs(filepath.Join(dataDir, FileName))
	if err != nil {
		return nil, fmt.Errorf("database path: %w", err)
	}
	if _, err := os.Stat(abs); err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	db, err := sql.Open("sqlite", dsn(abs))
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("open database %s: %w", abs, err)
	}
	return db, nil
}

// dsn builds a file: URI so that a path holding '?', '#' or '%' still names
// the right file.
func dsn(path string) string {
	q := url.Values{}
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Set("_busy_timeout", "5000")
	// Writers take the lock at BEGIN, so two writers wait for each other
	// instead of failing when a read lock cannot be upgraded.
	q.Set("_txlock", "immediate")
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: q.Encode()}
	return u.String()
}

// DB is the database handle for packages that keep records.
func (s *Store) DB() *sql.DB { return s.db }

// Applied lists the migration numbers this Open applied, in order. It is
// empty when the schema was already current.
func (s *Store) Applied() []int { return s.applied }

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

type migration struct {
	version int
	name    string
	sql     string
}

var migrationName = regexp.MustCompile(`^([0-9]+)_[a-z0-9_]+\.sql$`)

// loadMigrations reads the *.sql files at the root of fsys and sorts them by
// number. Every file must be named <number>_<words>.sql, and no two may share
// a number.
func loadMigrations(fsys fs.FS) ([]migration, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("read migrations: %w", err)
	}
	seen := map[int]string{}
	var out []migration
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		m := migrationName.FindStringSubmatch(e.Name())
		if m == nil {
			return nil, fmt.Errorf("migration %s: name must be <number>_<words>.sql", e.Name())
		}
		v, err := strconv.Atoi(m[1])
		if err != nil || v < 1 {
			return nil, fmt.Errorf("migration %s: number must be 1 or more", e.Name())
		}
		if other, ok := seen[v]; ok {
			return nil, fmt.Errorf("migrations %s and %s share number %d", other, e.Name(), v)
		}
		seen[v] = e.Name()
		body, err := fs.ReadFile(fsys, e.Name())
		if err != nil {
			return nil, fmt.Errorf("read migration %s: %w", e.Name(), err)
		}
		out = append(out, migration{version: v, name: e.Name(), sql: string(body)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	return out, nil
}

// migrate applies each migration not yet recorded in schema_migrations, one
// transaction per file. The check runs inside the transaction, so two
// programs starting on the same folder cannot both apply a file.
func migrate(ctx context.Context, db *sql.DB, files []migration) ([]int, error) {
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version    INTEGER PRIMARY KEY,
		name       TEXT NOT NULL,
		applied_at TEXT NOT NULL
	)`); err != nil {
		return nil, fmt.Errorf("create schema_migrations: %w", err)
	}
	applied := []int{}
	for _, m := range files {
		did, err := applyOne(ctx, db, m)
		if err != nil {
			return nil, err
		}
		if did {
			applied = append(applied, m.version)
		}
	}
	return applied, nil
}

func applyOne(ctx context.Context, db *sql.DB, m migration) (applied bool, err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("migration %s: begin: %w", m.name, err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, rollback(tx))
		}
	}()

	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version = ?`, m.version).Scan(&n); err != nil {
		return false, fmt.Errorf("migration %s: %w", m.name, err)
	}
	if n > 0 {
		return false, tx.Commit()
	}
	if _, err := tx.ExecContext(ctx, m.sql); err != nil {
		return false, fmt.Errorf("migration %s: %w", m.name, err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)`,
		m.version, m.name, time.Now().UTC().Format(time.RFC3339)); err != nil {
		return false, fmt.Errorf("migration %s: record: %w", m.name, err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("migration %s: commit: %w", m.name, err)
	}
	return true, nil
}

func rollback(tx *sql.Tx) error {
	if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
		return fmt.Errorf("rollback: %w", err)
	}
	return nil
}
