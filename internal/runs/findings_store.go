package runs

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"mangest/internal/tasks"
)

// EvidenceMaxBytes returns the largest structured findings file this service
// reads after a check run, in bytes.
func (s *Service) EvidenceMaxBytes() int64 {
	return s.evidenceMaxBytes
}

// EvidenceMaxKiB returns the largest structured findings file this service
// reads after a check run, in KiB.
func (s *Service) EvidenceMaxKiB() int {
	return int(s.evidenceMaxBytes >> 10)
}

type ingestRunMeta struct {
	id          int64
	projectID   int64
	taskID      int64
	taskVersion int
	commit      string
	dryRun      int
	status      string
	reason      string
	finishedAt  string
}

type ingestServer struct {
	id     int64
	name   string
	status string
}

type reportToStore struct {
	status        string
	reason        string
	detail        string
	checkID       string
	checkRevision any
	platform      string
	sha256Hex     string
	sizeBytes     int
	controls      []ParsedControl
}

// ingestFindings reads and stores per-server structured control evidence for a
// finished run of a task version that declares an evidence catalog. It never
// modifies the run or its server result rows.
// secretsKnown says whether hider is the run's own list of secret values. A
// run ended away from its watcher (a start that failed, a stop, a restart)
// has lost that list, so its findings files are never read: text that holds
// a secret could not be told apart, and nothing may be stored unchecked.
func (s *Service) ingestFindings(ctx context.Context, runID int64, hider *valueHider, secretsKnown bool) error {
	meta, cat, ok, err := s.loadFindingsTarget(ctx, runID)
	if err != nil || !ok {
		return err
	}
	srvs, err := s.loadRunServersByID(ctx, runID)
	if err != nil {
		return err
	}
	runIncomplete := meta.status == StatusCancelled ||
		meta.status == StatusTimedOut ||
		meta.reason == ReasonCancelled ||
		meta.reason == ReasonTimedOut ||
		meta.reason == ReasonRestarted ||
		meta.reason == ReasonAnsibleError

	limit := s.evidenceMaxBytes
	if limit <= 0 {
		limit = DefaultEvidenceMaxBytes
	}

	var errs []error
	for _, srv := range srvs {
		// Step 1: not_targeted or unreachable gets no report row.
		if srv.status == ResultNotTargeted || srv.status == ResultUnreachable {
			continue
		}
		var rep reportToStore
		if runIncomplete {
			// Step 2: incomplete run gets rejected/run_incomplete without opening files.
			rep = rejectedReport(ReasonRunIncomplete, "")
		} else if !secretsKnown {
			continue
		} else {
			var rerr error
			rep, rerr = s.readAndJudgeServerFindings(runID, srv.name, limit, cat, hider)
			if rerr != nil {
				errs = append(errs, rerr)
				continue
			}
		}
		if err := s.storeServerReport(ctx, meta, srv, rep); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *Service) loadFindingsTarget(ctx context.Context, runID int64) (ingestRunMeta, *tasks.Catalog, bool, error) {
	var (
		m                  ingestRunMeta
		taskID, taskVer    sql.NullInt64
		reason, finishedAt sql.NullString
	)
	m.id = runID
	err := s.db.QueryRowContext(ctx, `SELECT project_id, task_id, task_version, commit_hash, dry_run,
		status, reason, finished_at FROM runs WHERE id = ?`, runID).Scan(
		&m.projectID, &taskID, &taskVer, &m.commit, &m.dryRun, &m.status, &reason, &finishedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ingestRunMeta{}, nil, false, ErrNotFound
	}
	if err != nil {
		return ingestRunMeta{}, nil, false, fmt.Errorf("ingest findings of run %d: %w", runID, err)
	}
	if m.status == StatusRunning || !finishedAt.Valid {
		return ingestRunMeta{}, nil, false, fmt.Errorf("ingest findings of run %d: run has not finished", runID)
	}
	if !taskID.Valid || !taskVer.Valid {
		// Custom run: skipped whole.
		return ingestRunMeta{}, nil, false, nil
	}
	m.taskID = taskID.Int64
	m.taskVersion = int(taskVer.Int64)
	m.reason = reason.String
	m.finishedAt = finishedAt.String

	var defJSON string
	err = s.db.QueryRowContext(ctx, `SELECT tv.definition_json
		FROM task_versions tv
		JOIN tasks t ON t.id = tv.task_id
		WHERE t.project_id = ? AND tv.task_id = ? AND tv.version = ?`,
		m.projectID, m.taskID, m.taskVersion).Scan(&defJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return ingestRunMeta{}, nil, false, nil
	}
	if err != nil {
		return ingestRunMeta{}, nil, false, fmt.Errorf("ingest findings of run %d: read task version: %w", runID, err)
	}
	var holder struct {
		Evidence *tasks.Catalog `json:"evidence"`
	}
	if err := json.Unmarshal([]byte(defJSON), &holder); err != nil {
		return ingestRunMeta{}, nil, false, fmt.Errorf("ingest findings of run %d: decode task version: %w", runID, err)
	}
	if holder.Evidence == nil {
		return ingestRunMeta{}, nil, false, nil
	}
	cat, ferr := holder.Evidence.Validate()
	if ferr != nil {
		return ingestRunMeta{}, nil, false, fmt.Errorf("ingest findings of run %d: invalid catalog: %w", runID, ferr)
	}
	return m, cat, true, nil
}

func (s *Service) loadRunServersByID(ctx context.Context, runID int64) ([]ingestServer, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT server_id, server_name, status
		FROM run_servers WHERE run_id = ? ORDER BY server_id ASC`, runID)
	if err != nil {
		return nil, fmt.Errorf("ingest findings of run %d: read servers: %w", runID, err)
	}
	defer rows.Close()
	var list []ingestServer
	for rows.Next() {
		var (
			srv    ingestServer
			status sql.NullString
		)
		if err := rows.Scan(&srv.id, &srv.name, &status); err != nil {
			return nil, fmt.Errorf("ingest findings of run %d: scan server: %w", runID, err)
		}
		srv.status = status.String
		list = append(list, srv)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ingest findings of run %d: read servers: %w", runID, err)
	}
	return list, nil
}

func (s *Service) readAndJudgeServerFindings(runID int64, serverName string, limit int64, cat *tasks.Catalog, hider *valueHider) (reportToStore, error) {
	// Step 3: refuse unsafe server names before opening anything.
	if !validEvidenceServerName(serverName) {
		return rejectedReport(ReasonNotAFile, ""), nil
	}
	raw, status, reason, err := s.readServerFindingsBytes(runID, serverName, limit)
	if err != nil {
		return reportToStore{}, err
	}
	if status == ReportStatusMissing {
		return missingReport(), nil
	}
	if status == ReportStatusRejected {
		return rejectedReport(reason, ""), nil
	}

	// Steps 5 to 7: pure validation against the task version's catalog.
	pf, badReason, detail := JudgeFindings(raw, cat, serverName)
	if badReason != "" {
		if hasHiddenText(hider, detail) {
			return rejectedReport(ReasonContainsSecret, ""), nil
		}
		return rejectedReport(badReason, detail), nil
	}

	// Step 8: check every text field against the run's hide list and key hider.
	if hasHiddenFindings(hider, pf) {
		return rejectedReport(ReasonContainsSecret, ""), nil
	}

	sum := sha256.Sum256(raw)
	return reportToStore{
		status:        ReportStatusAccepted,
		checkID:       pf.Check,
		checkRevision: pf.Revision,
		platform:      pf.PlatformJSON,
		sha256Hex:     hex.EncodeToString(sum[:]),
		sizeBytes:     len(raw),
		controls:      pf.Controls,
	}, nil
}

func (s *Service) readServerFindingsBytes(runID int64, serverName string, limit int64) ([]byte, string, string, error) {
	runDir, err := s.openRunDir(runID)
	if err != nil {
		return classifyOpenError(runID, err)
	}
	defer runDir.Close()

	artRoot, err := openRootNoFollow(runDir, "artifacts")
	if err != nil {
		return classifyOpenError(runID, err)
	}
	defer artRoot.Close()

	evRoot, err := openRootNoFollow(artRoot, EvidenceArtifactsDir)
	if err != nil {
		return classifyOpenError(runID, err)
	}
	defer evRoot.Close()

	f, _, err := openNoFollow(evRoot, serverName+".json", false)
	if err != nil {
		return classifyOpenError(runID, err)
	}
	defer f.Close()

	// Step 4: read at most limit+1 bytes without trusting Stat size.
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, "", "", fmt.Errorf("ingest findings of run %d: read %s.json: %w", runID, serverName, err)
	}
	if int64(len(raw)) > limit {
		return nil, ReportStatusRejected, ReasonTooLarge, nil
	}
	return raw, "", "", nil
}

func classifyOpenError(runID int64, err error) ([]byte, string, string, error) {
	if errors.Is(err, errMissing) {
		return nil, ReportStatusMissing, "", nil
	}
	if errors.Is(err, errLeaves) || errors.Is(err, errNotKind) {
		return nil, ReportStatusRejected, ReasonNotAFile, nil
	}
	return nil, "", "", fmt.Errorf("ingest findings of run %d: %w", runID, err)
}

func validEvidenceServerName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	return !strings.ContainsAny(name, "/\\\x00")
}

func missingReport() reportToStore {
	return reportToStore{status: ReportStatusMissing, platform: "{}"}
}

func rejectedReport(reason, detail string) reportToStore {
	return reportToStore{status: ReportStatusRejected, reason: reason, detail: detail, platform: "{}"}
}

func (s *Service) storeServerReport(ctx context.Context, meta ingestRunMeta, srv ingestServer, rep reportToStore) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("ingest findings of run %d server %d: %w", meta.id, srv.id, err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, rollback(tx))
		}
	}()

	res, err := tx.ExecContext(ctx, `INSERT INTO evidence_reports (
		project_id, run_id, task_id, task_version, commit_hash, server_id, server_name,
		dry_run, observed_at, status, reason, detail, check_id, check_revision,
		platform, sha256, size_bytes
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT (run_id, server_id) DO NOTHING`,
		meta.projectID, meta.id, meta.taskID, meta.taskVersion, meta.commit, srv.id, srv.name,
		meta.dryRun, meta.finishedAt, rep.status, rep.reason, rep.detail, rep.checkID, rep.checkRevision,
		rep.platform, rep.sha256Hex, rep.sizeBytes)
	if err != nil {
		return fmt.Errorf("ingest findings of run %d server %d: %w", meta.id, srv.id, err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("ingest findings of run %d server %d: %w", meta.id, srv.id, err)
	}
	if rows == 0 {
		// Second call for the same (run_id, server_id): already stored.
		return tx.Commit()
	}
	if rep.status == ReportStatusAccepted && len(rep.controls) > 0 {
		reportID, err := res.LastInsertId()
		if err != nil {
			return fmt.Errorf("ingest findings of run %d server %d: %w", meta.id, srv.id, err)
		}
		for _, ctrl := range rep.controls {
			if _, err := tx.ExecContext(ctx, `INSERT INTO control_observations (
				report_id, control_id, outcome, observed, expected
			) VALUES (?, ?, ?, ?, ?)`,
				reportID, ctrl.ID, ctrl.Outcome, ctrl.Observed, ctrl.Expected); err != nil {
				return fmt.Errorf("ingest findings of run %d server %d control %s: %w", meta.id, srv.id, ctrl.ID, err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("ingest findings of run %d server %d: %w", meta.id, srv.id, err)
	}
	return nil
}
