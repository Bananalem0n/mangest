package runs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"mangest/internal/ansible"
	"mangest/internal/credentials"
	"mangest/internal/sandbox"
)

// ErrNotFound means there is no run with that id.
var ErrNotFound = errors.New("run not found")

// ErrNotRunning means the run has already ended.
var ErrNotRunning = errors.New("run is not running")

// ErrStopping means the Service is stopping and starts no more runs.
var ErrStopping = errors.New("runs: mangest is stopping")

// RestartedMessage is the message of a run that was running when mangest
// stopped (docs/api.md, How a run ends).
const RestartedMessage = "mangest restarted"

// stopGrace is how long Ansible has to stop by itself after it is
// interrupted, before it and everything it started are killed. Measured,
// Ansible stops a local run in well under a second; ssh to a slow server
// may take longer. Cancel promises the end within 15 seconds, which this
// leaves room for.
var stopGrace = 5 * time.Second

// Source gives a run the repository's files. *repos.Service is one.
type Source interface {
	// Export writes the repository's files at commit into dest, a folder
	// that does not exist yet.
	Export(ctx context.Context, repositoryID int64, commit, dest string) error
}

// Config is what a Service needs besides the database.
type Config struct {
	// DataDir is the data folder. Each run has a folder in its runs
	// folder.
	DataDir string
	// KnownHostsFile is the absolute path of the known-hosts file in the
	// data folder. A run's ssh does not read it: it reads a file of its own
	// made from its servers' confirmed keys (servers.RunKnownHosts).
	KnownHostsFile string
	// Source gives each run the repository's files.
	Source Source
	// Now gives the current time. Nil means time.Now.
	Now func() time.Time
	// StopLeft stops what a run's Ansible left running when an earlier
	// mangest stopped abruptly, and returns the record with what it found
	// (ansible.StopLeft). Nil means ansible.StopLeft with the grace
	// period Cancel gives; tests make it fail.
	StopLeft func(ansible.Identity) (ansible.Identity, bool, error)
	// Credentials resolves encrypted runtime secrets.
	Credentials *credentials.Service
	// SeeHostKeys, when set, is given the servers ssh refused over their
	// host key in a run, once the run has ended, to scan each once
	// (servers.Service.SeeHostKeys, ruling D14).
	SeeHostKeys func(ctx context.Context, project int64, ids []int64, foundBy string) error
	// RunnerIsolation is --runner-isolation. "" means sandbox.ModeAuto.
	RunnerIsolation sandbox.Mode
	// Probe reports the runner backend at each run start. Nil means
	// sandbox.Detect; tests fake a capability.
	Probe func() sandbox.Capability
	// EvidenceMaxBytes is the largest structured findings file read after a
	// check run, in bytes (--evidence-max-kib). 0 means DefaultEvidenceMaxBytes.
	EvidenceMaxBytes int64
	// Systemd must match the detected capability. A probe alone cannot opt in.
	Systemd *sandbox.Systemd
}

// Service starts runs and keeps their records.
type Service struct {
	db      *sql.DB
	dataDir string
	runsDir string
	source  Source
	creds   *credentials.Service
	now     func() time.Time
	// seeHostKeys is Config.SeeHostKeys.
	seeHostKeys      func(ctx context.Context, project int64, ids []int64, foundBy string) error
	isolation        sandbox.Mode
	probe            func() sandbox.Capability
	evidenceMaxBytes int64
	systemd          *sandbox.Systemd

	mu sync.Mutex
	// active holds the runs this Service started that have not ended.
	active map[int64]*active
	// stopping is set by Shutdown. No run is recorded after it.
	stopping bool
	// wg counts the goroutines that follow a run to its end.
	wg sync.WaitGroup
	// launched, when set, is called once a run's Ansible has started.
	// Tests use it to let a run end before Start returns.
	launched func(id int64)
	// ansibleStarted, when set, is called with the process id of a run's
	// Ansible as soon as it has started, held (ansible.StartHeld). Tests
	// use it to follow what Ansible starts by process ids alone.
	ansibleStarted func(id int64, pid int)
	// onFinished, when set, is notified after a run's final status is committed.
	onFinished        func(id int64)
	onStandardChanged func(project, task int64, notMet, checkFailed, unknown, servers int)

	// stopLeft is Config.StopLeft.
	stopLeft func(ansible.Identity) (ansible.Identity, bool, error)
	// stuck holds, by id, the runs an earlier mangest left running whose
	// processes could not be stopped yet. It is guarded by mu.
	stuck map[int64]stuckRun
	// leftTry holds a token while tryLeft tries a run.
	leftTry chan struct{}
	// retryDone, guarded by mu, is closed when retryStuck returns, and is
	// nil while it does not run.
	retryDone chan struct{}
	// retryEvery is how often retryStuck tries: stuckRetryEvery, shorter
	// in tests.
	retryEvery time.Duration
	// quit ends when Shutdown is called, and with it retryStuck.
	quit     context.Context
	stopQuit context.CancelFunc
}

// New returns a Service keeping records in db, which must have the schema
// from the store's migrations, and run folders in the runs folder of
// cfg.DataDir, which it creates.
func New(db *sql.DB, cfg Config) (*Service, error) {
	if cfg.DataDir == "" {
		return nil, errors.New("runs: no data folder")
	}
	if cfg.Source == nil {
		return nil, errors.New("runs: no source of repository files")
	}
	if !filepath.IsAbs(cfg.KnownHostsFile) {
		return nil, fmt.Errorf("runs: known-hosts file %q is not an absolute path", cfg.KnownHostsFile)
	}
	dataDir, err := filepath.Abs(cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("runs: data folder: %w", err)
	}
	dir := filepath.Join(dataDir, "runs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("runs: create %s: %w", dir, err)
	}
	// Do not traverse links in stale run slots during restart cleanup.
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return nil, errors.New("runs: invalid runs directory")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if strings.HasPrefix(entry.Name(), copyPrefix) {
			if err := removeTree(path); err != nil {
				return nil, fmt.Errorf("runs: remove %s: %w", path, err)
			}
		} else if entry.IsDir() {
			if err := removeTree(filepath.Join(path, ".secrets")); err != nil {
				return nil, fmt.Errorf("runs: remove stale secrets: %w", err)
			}
		}
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.StopLeft == nil {
		cfg.StopLeft = func(id ansible.Identity) (ansible.Identity, bool, error) {
			return ansible.StopLeft(id, stopGrace)
		}
	}
	if cfg.RunnerIsolation == "" {
		cfg.RunnerIsolation = sandbox.ModeAuto
	}
	if _, err := sandbox.ParseMode(string(cfg.RunnerIsolation)); err != nil {
		return nil, fmt.Errorf("runs: %w", err)
	}
	if cfg.Probe == nil {
		cfg.Probe = sandbox.Detect
	}
	evidenceMaxBytes := cfg.EvidenceMaxBytes
	if evidenceMaxBytes == 0 {
		evidenceMaxBytes = DefaultEvidenceMaxBytes
	}
	if evidenceMaxBytes < MinEvidenceMaxBytes || evidenceMaxBytes > MaxEvidenceMaxBytes {
		return nil, fmt.Errorf("runs: evidence max bytes %d is outside %d to %d", evidenceMaxBytes, MinEvidenceMaxBytes, MaxEvidenceMaxBytes)
	}
	quit, stopQuit := context.WithCancel(context.Background())
	return &Service{db: db, dataDir: dataDir, runsDir: dir, source: cfg.Source,
		creds: cfg.Credentials, now: cfg.Now, seeHostKeys: cfg.SeeHostKeys, active: map[int64]*active{}, stopLeft: cfg.StopLeft, stuck: map[int64]stuckRun{},
		leftTry: make(chan struct{}, 1), retryEvery: stuckRetryEvery, quit: quit, stopQuit: stopQuit,
		isolation: cfg.RunnerIsolation, probe: cfg.Probe, evidenceMaxBytes: evidenceMaxBytes, systemd: cfg.Systemd}, nil
}

// Dir is the absolute path of a run's folder.
func (s *Service) Dir(id int64) string {
	return filepath.Join(s.runsDir, strconv.FormatInt(id, 10))
}

// ArtifactsDir is the absolute path of a run's artifacts folder.
func (s *Service) ArtifactsDir(id int64) string { return filepath.Join(s.Dir(id), "artifacts") }

// OutputPath is the absolute path of a run's output.log.
func (s *Service) OutputPath(id int64) string { return filepath.Join(s.Dir(id), "output.log") }
