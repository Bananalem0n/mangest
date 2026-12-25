package servers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync"
	"time"

	"mangest/internal/credentials"
	"mangest/internal/sandbox"
)

var (
	// ErrProjectStopped means project execution is stopped; no connection is attempted.
	ErrProjectStopped = errors.New("project emergency stop is engaged")
	// ErrNotFound means the project has no server with the id. A server
	// of another project is not found.
	ErrNotFound = errors.New("no such server")
	// ErrNoEnvironment means the project has no environment to put a new
	// server in.
	ErrNoEnvironment = errors.New("the project has no environment")
	// ErrEnvironmentNotFound means the project has no environment with the
	// id a request named. An environment of another project is not found.
	ErrEnvironmentNotFound = errors.New("no such environment")
	// ErrNameTaken means another server has the name.
	ErrNameTaken = errors.New("a server with that name exists")
	// ErrFromInventory means the server comes from a followed inventory
	// file, which decides its settings.
	ErrFromInventory = errors.New("the server comes from a followed inventory file")
)

// Config is what a Service needs besides the database.
type Config struct {
	RunnerIsolation sandbox.Mode
	Reads           *sandbox.Reads
	// KnownHostsFile is the absolute path of the known-hosts file in the
	// data folder. No server's ssh reads it; each reads its own file
	// (KeyFile).
	KnownHostsFile string
	// TestTimeout bounds one connection test. Zero means
	// DefaultTestTimeout.
	TestTimeout time.Duration
	// Now gives the current time. Nil means time.Now.
	Now func() time.Time
	// Files gives the repository files a server from a followed file is
	// tested with. Without it such a test cannot be done.
	Files Files
	// Logger records connection tests run in the background that could
	// not be done. Nil discards.
	Logger *slog.Logger
	// DataDir is the data folder, which holds each server's host key file.
	// Empty means the folder of KnownHostsFile.
	DataDir string
	// Credentials resolves ssh_key and become_password credentials.
	Credentials *credentials.Service
	// FactsAfterTest reads a server's facts after each connection test that
	// ends ready (docs/api-slice-8.md, "After a connection test").
	FactsAfterTest bool
}

// Service keeps server records and tests servers.
func (s *Service) checkProjectStopped(ctx context.Context, project int64) error {
	var at sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT emergency_stop_at FROM projects WHERE id = ?`, project).Scan(&at); err != nil {
		return fmt.Errorf("check project emergency stop: %w", err)
	}
	if at.Valid {
		return ErrProjectStopped
	}
	return nil
}

type Service struct {
	isolation sandbox.Mode
	reads     *sandbox.Reads

	db      *sql.DB
	tester  Tester
	now     func() time.Time
	files   Files
	log     *slog.Logger
	dataDir string
	creds   *credentials.Service
	bg      *background
	// factsAfterTest is Config.FactsAfterTest.
	factsAfterTest bool
	// keyLocks holds a *sync.Mutex per server id, for its host key file.
	keyLocks sync.Map
}

// New returns a Service keeping records in db, which must have the schema
// from the store's migrations. It brings every server's status column in
// line with its stored test first (see refreshStatuses).
func New(db *sql.DB, cfg Config) (*Service, error) {
	if !filepath.IsAbs(cfg.KnownHostsFile) {
		return nil, fmt.Errorf("servers: known-hosts file %q is not an absolute path", cfg.KnownHostsFile)
	}
	if cfg.TestTimeout <= 0 {
		cfg.TestTimeout = DefaultTestTimeout
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	if cfg.DataDir == "" {
		cfg.DataDir = filepath.Dir(cfg.KnownHostsFile)
	}
	// ssh is handed the key files' paths from other working folders.
	dataDir, err := filepath.Abs(cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("servers: data folder: %w", err)
	}
	s := &Service{
		isolation: cfg.RunnerIsolation, reads: cfg.Reads,

		db:      db,
		tester:  Tester{KnownHostsFile: cfg.KnownHostsFile, Timeout: cfg.TestTimeout, Now: cfg.Now},
		now:     cfg.Now,
		files:   cfg.Files,
		log:     cfg.Logger,
		dataDir: dataDir,
		creds:   cfg.Credentials,
		bg:      newBackground(),

		factsAfterTest: cfg.FactsAfterTest,
	}
	if err := s.refreshStatuses(context.Background()); err != nil {
		return nil, err
	}
	if err := s.upgradeHostKeys(context.Background()); err != nil {
		return nil, err
	}
	return s, nil
}

// refreshStatuses sets the status column of every server whose stored test
// gives another status to the one it gives. Migration 0010 could tell only
// which check of a slice-1 test failed, so it wrote every failed login as
// unreachable, and a failed test with no failed check as not_tested; the
// SSH text the test kept says which it really was. SQL cannot sort that
// text the way statusOf does, so it is done here, before the first read.
// Doing it on every start also keeps the column, which lists filter on,
// in line with a later mangest that recognises more of what SSH prints.
func (s *Service) refreshStatuses(ctx context.Context) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id, status, test_json FROM servers ORDER BY id`)
		if err != nil {
			return fmt.Errorf("read server statuses: %w", err)
		}
		type fix struct {
			id     int64
			status string
		}
		var fixes []fix
		for rows.Next() {
			var (
				id               int64
				status, testJSON string
				test             Test
			)
			if err := rows.Scan(&id, &status, &testJSON); err != nil {
				rows.Close()
				return fmt.Errorf("read server statuses: %w", err)
			}
			if err := json.Unmarshal([]byte(testJSON), &test); err != nil {
				rows.Close()
				return fmt.Errorf("server %d: test: %w", id, err)
			}
			if want := statusOf(test); want != status {
				fixes = append(fixes, fix{id, want})
			}
		}
		// The rows are read to the end and closed before the first write,
		// on the transaction's one connection.
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("read server statuses: %w", err)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("read server statuses: %w", err)
		}
		for _, f := range fixes {
			if _, err := tx.ExecContext(ctx, `UPDATE servers SET status = ? WHERE id = ?`, f.status, f.id); err != nil {
				return fmt.Errorf("server %d: save status: %w", f.id, err)
			}
		}
		return nil
	})
}
