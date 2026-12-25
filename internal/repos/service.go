package repos

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"mangest/internal/credentials"
)

// DefaultGitTimeout bounds one connect or one sync. git never prompts, so a
// repository it cannot log in to fails at once; the limit is for a remote
// that does not answer.
const DefaultGitTimeout = 2 * time.Minute

// Config is what a Service needs besides the database.
type Config struct {
	// DataDir is the data folder. Checkouts live in its repos folder.
	DataDir string
	// GitTimeout bounds one connect or one sync. Zero means
	// DefaultGitTimeout.
	GitTimeout time.Duration
	// Now gives the current time. Nil means time.Now.
	Now func() time.Time
	// Credentials resolves git_ssh_key and git_token credentials when cloning
	// and syncing repositories.
	Credentials *credentials.Service
	// Logger records the git host key upgrade. Nil discards.
	Logger *slog.Logger
}

// Service keeps repository records and their checkouts.
type Service struct {
	db       *sql.DB
	reposDir string
	// dataDir and data are the data folder's path and the folder itself,
	// to refuse a source that overlaps it.
	dataDir string
	data    fs.FileInfo
	timeout time.Duration
	now     func() time.Time
	creds   *credentials.Service
	locks   locks
	// tmpDir holds the sign-in folders of git commands running now.
	tmpDir string
	log    *slog.Logger
	// gitKeyLocks holds one mutex per project, so two writers of its git
	// host key file never interleave.
	gitKeyLocks sync.Map
	// finalize serialises the step that gives a new checkout its id, so
	// cleaning up after a failed insert never touches another connect's
	// folder.
	finalize sync.Mutex
}

// New returns a Service keeping records in db, which must have the schema
// from the store's migrations, and checkouts in the repos folder of
// cfg.DataDir, which it creates. It finishes or undoes any connect or sync
// that a previous mangest stopped in the middle of.
func New(db *sql.DB, cfg Config) (*Service, error) {
	if cfg.DataDir == "" {
		return nil, errors.New("repos: no data folder")
	}
	dataDir, err := filepath.Abs(cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("repos: data folder: %w", err)
	}
	dir := filepath.Join(dataDir, "repos")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("repos: create %s: %w", dir, err)
	}
	data, err := os.Stat(dataDir)
	if err != nil {
		return nil, fmt.Errorf("repos: data folder: %w", err)
	}
	if cfg.GitTimeout <= 0 {
		cfg.GitTimeout = DefaultGitTimeout
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	// Sign-in folders live in this mangest's own data folder, outside every
	// repository copy, so a sweep never takes another mangest's live one.
	tmpDir := filepath.Join(dataDir, "tmp")
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return nil, fmt.Errorf("repos: create %s: %w", tmpDir, err)
	}
	if err := os.Chmod(tmpDir, 0o700); err != nil {
		return nil, fmt.Errorf("repos: %s: %w", tmpDir, err)
	}
	stale, err := filepath.Glob(filepath.Join(tmpDir, "mangest-git-auth-*"))
	if err != nil {
		return nil, fmt.Errorf("repos: find stale git auth directories: %w", err)
	}
	for _, path := range stale {
		if err := removeTree(path); err != nil {
			return nil, fmt.Errorf("repos: remove stale git auth directory: %w", err)
		}
	}
	s := &Service{db: db, reposDir: dir, dataDir: dataDir, data: data, tmpDir: tmpDir, log: cfg.Logger,
		timeout: cfg.GitTimeout, now: cfg.Now, creds: cfg.Credentials, locks: locks{m: map[int64]*repoLock{}}}
	if err := s.recover(); err != nil {
		return nil, err
	}
	if err := s.upgradeGitHostKeys(context.Background()); err != nil {
		return nil, err
	}
	return s, nil
}

// CheckoutDir is the absolute path of a repository's checkout.
func (s *Service) CheckoutDir(id int64) string {
	return filepath.Join(s.reposDir, strconv.FormatInt(id, 10))
}
