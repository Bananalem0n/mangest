package servers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"
	"unicode/utf8"

	"mangest/internal/ansible"
)

// Facts are what mangest last read from a server with Ansible's setup
// module: the allow-list of docs/api-slice-8.md, "Server facts", and
// nothing else. A text setup did not give is "", a number nil.
type Facts struct {
	CollectedAt    time.Time  `json:"collected_at"`
	System         string     `json:"system"`
	SystemVersion  string     `json:"system_version"`
	Family         string     `json:"family"`
	Kernel         string     `json:"kernel"`
	Architecture   string     `json:"architecture"`
	CPUs           *int64     `json:"cpus"`
	MemoryMB       *int64     `json:"memory_mb"`
	RootDisk       *Disk      `json:"root_disk"`
	UpSince        *time.Time `json:"up_since"`
	PythonVersion  string     `json:"python_version"`
	PackageManager string     `json:"package_manager"`
	Virtualization string     `json:"virtualization"`
	TimeZone       string     `json:"time_zone"`
	UTCOffset      string     `json:"utc_offset"`
}

// Disk is the size and use of the root file system.
type Disk struct {
	SizeBytes   int64 `json:"size_bytes"`
	UsedBytes   int64 `json:"used_bytes"`
	UsedPercent int64 `json:"used_percent"`
}

// FactsError means Ansible ran but did not bring a server's facts back.
// Message says why in plain words and quotes nothing Ansible printed,
// which can hold the server's environment.
type FactsError struct {
	Name    string
	Message string
}

func (e *FactsError) Error() string { return "facts of " + e.Name + ": " + e.Message }

// maxFactText bounds each text fact: a server decides what setup says.
const maxFactText = 200

// maxUptime is more than any machine has been up; a larger uptime is not
// believed.
const maxUptime = 100 * 365 * 24 * 3600

// factsOf keeps the facts of f, read at at.
func factsOf(f ansible.SetupFacts, at time.Time) Facts {
	at = at.UTC().Truncate(time.Second)
	out := Facts{
		CollectedAt:    at,
		System:         cutFact(f.Distribution),
		SystemVersion:  cutFact(f.DistributionVersion),
		Family:         cutFact(f.OSFamily),
		Kernel:         cutFact(f.Kernel),
		Architecture:   cutFact(f.Architecture),
		CPUs:           f.VCPUs,
		MemoryMB:       f.MemTotalMB,
		PythonVersion:  cutFact(f.PythonVersion),
		PackageManager: cutFact(f.PkgMgr),
		Virtualization: cutFact(f.Virtualization),
		TimeZone:       cutFact(f.TZ),
		UTCOffset:      cutFact(f.TZOffset),
	}
	if up := f.UptimeSeconds; up != nil && *up <= maxUptime {
		since := at.Add(-time.Duration(*up) * time.Second)
		out.UpSince = &since
	}
	if r := f.Root; r != nil && r.SizeTotal != nil && r.SizeAvailable != nil && *r.SizeTotal > 0 && *r.SizeAvailable <= *r.SizeTotal {
		total, used := *r.SizeTotal, *r.SizeTotal-*r.SizeAvailable
		out.RootDisk = &Disk{SizeBytes: total, UsedBytes: used, UsedPercent: percentUp(used, total)}
	}
	return out
}

// percentUp is used as a whole percentage of total, rounded up as df does.
func percentUp(used, total int64) int64 {
	if used <= math.MaxInt64/100 {
		return (used*100 + total - 1) / total
	}
	return int64(math.Ceil(float64(used) / float64(total) * 100))
}

func cutFact(s string) string {
	if len(s) <= maxFactText {
		return s
	}
	cut := maxFactText
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// Facts runs setup on srv, without sudo, and returns the allow-listed
// facts. When they did not come back, problem says why and the facts are
// zero. The error is for a read that could not be done at all, as for Run.
func (t Tester) Facts(ctx context.Context, srv Server, file *ansible.FileInventory) (_ ansible.SetupFacts, problem string, _ error) {
	ctx, cancel := context.WithTimeoutCause(ctx, t.Timeout, errTestTimedOut)
	defer cancel()
	res, err := t.runModule(ctx, ansible.ModuleCall{
		Host:           srv.AnsibleHost(),
		Module:         "ansible.builtin.setup",
		Args:           ansible.SetupArgs,
		KnownHostsFile: t.KnownHostsFile,
		File:           file,
	})
	timedOut, err := t.stopped(ctx, err)
	if err != nil {
		return ansible.SetupFacts{}, "", err
	}
	// Only sorts the failure. It is never kept.
	text, _ := detailOf(res, nil)
	switch h := res.Host; {
	case timedOut:
		return ansible.SetupFacts{}, fmt.Sprintf("Reading the facts of %s took longer than %s and was stopped. Try again, and test the connection if it is stopped again.", srv.Name, seconds(t.Timeout)), nil
	case h == nil:
		return ansible.SetupFacts{}, fmt.Sprintf("Ansible stopped before it could read the facts of %s. Test the connection to see why.", srv.Name), nil
	case h.Unreachable && srv.Connection == ConnectionLocal:
		return ansible.SetupFacts{}, "mangest could not run commands on this machine, so it did not read its facts. Test the connection to see why.", nil
	case h.Unreachable:
		return ansible.SetupFacts{}, connectFailure(srv, text), nil
	case h.Failed || h.Facts == nil:
		return ansible.SetupFacts{}, fmt.Sprintf("mangest reached %s but could not read its facts. Test the connection, then try again.", srv.Name), nil
	default:
		return *h.Facts, "", nil
	}
}

// CollectFacts reads the facts of a server of project and keeps them, as
// a connection test would reach it, and returns the server as saved. A
// server changed while it was read gets nothing written, and is returned
// as it is now. Errors: ErrNotFound, *UntrustedError, *BusyError,
// *FactsError, ansible.ErrNotInstalled, or the context's cause.
func (s *Service) CollectFacts(ctx context.Context, project, id int64) (Server, error) {
	var in testInputs
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var err error
		if in, err = readTestInputs(ctx, tx, project, id); err != nil {
			return err
		}
		if err := HostKeyError([]Server{in.srv}); err != nil {
			return err
		}
		return busyIn(ctx, tx, in.srv)
	})
	if err != nil {
		return Server{}, err
	}
	facts, problem, err := s.readFacts(ctx, in)
	if err != nil {
		return Server{}, err
	}
	if problem != "" {
		return Server{}, &FactsError{Name: in.srv.Name, Message: problem}
	}
	b, err := json.Marshal(factsOf(facts, s.now()))
	if err != nil {
		return Server{}, fmt.Errorf("encode facts: %w", err)
	}
	var srv Server
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		now, err := readTestInputs(ctx, tx, project, id)
		if err != nil {
			return err
		}
		if !sameTest(in, now) {
			srv = now.srv
			return nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE servers SET facts_json = ? WHERE project_id = ? AND id = ?`,
			string(b), project, id); err != nil {
			return fmt.Errorf("save facts: %w", err)
		}
		srv, err = get(ctx, tx, project, id)
		return err
	})
	if err != nil {
		return Server{}, err
	}
	return srv, nil
}

// readFacts runs setup on in.srv the way a test reaches it: the server's
// own key file, its ssh credential, and for a server from a followed file,
// the file itself.
func (s *Service) readFacts(ctx context.Context, in testInputs) (facts ansible.SetupFacts, problem string, err error) {
	read := func(srv Server, file *ansible.FileInventory) error {
		_, err := s.connect(ctx, srv, file, false, func(t Tester, srv Server, file *ansible.FileInventory) error {
			var err error
			facts, problem, err = t.Facts(ctx, srv, file)
			return err
		})
		return err
	}
	if in.file == nil {
		err = read(in.srv, nil)
		return facts, problem, err
	}
	fileProblem, _, err := s.withFile(ctx, in.srv, *in.file, read)
	if err != nil {
		return ansible.SetupFacts{}, "", err
	}
	if fileProblem != "" {
		return ansible.SetupFacts{}, fmt.Sprintf("mangest could not use the inventory file of %s, so it did not read its facts. Test the connection to see why.", in.srv.Name), nil
	}
	return facts, problem, nil
}

// afterTest reads the facts of srv, just tested, when mangest is set to
// and the test ended ready (docs/api-slice-8.md, "After a connection
// test"). A read that does not happen or fails leaves srv as it was.
func (s *Service) afterTest(ctx context.Context, srv Server) Server {
	if !s.factsAfterTest || srv.Status != ServerReady {
		return srv
	}
	got, err := s.CollectFacts(ctx, srv.ProjectID, srv.ID)
	var (
		busy      *BusyError
		failed    *FactsError
		untrusted *UntrustedError
	)
	switch {
	case err == nil:
		return got
	case errors.As(err, &busy), errors.As(err, &failed), errors.As(err, &untrusted), errors.Is(err, ErrNotFound), ctx.Err() != nil:
	default:
		s.log.Warn("the facts of a server that tested ready could not be read", "server", srv.ID, "error", err)
	}
	return srv
}

// busyIn returns a *BusyError when srv is in a running run.
func busyIn(ctx context.Context, q querier, srv Server) error {
	var runID int64
	err := q.QueryRowContext(ctx, `SELECT rs.run_id FROM run_servers rs JOIN runs r ON r.id = rs.run_id
		WHERE rs.server_id = ? AND r.status = 'running' ORDER BY rs.run_id LIMIT 1`, srv.ID).Scan(&runID)
	switch {
	case err == nil:
		return &BusyError{ID: srv.ID, Name: srv.Name, RunID: runID}
	case errors.Is(err, sql.ErrNoRows):
		return nil
	}
	return fmt.Errorf("find a running run of server %d: %w", srv.ID, err)
}
