package standards

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"mangest/internal/tasks"
)

// Sentinel errors returned by the standards service.
var (
	ErrTaskNotFound            = errors.New("standards: no such task in the project")
	ErrServerNotFound          = errors.New("standards: no such server in the project")
	ErrTaskHasNoCatalog        = errors.New("standards: task's current version has no evidence catalog")
	ErrControlNotInCatalog     = errors.New("standards: control is not in the task's current catalog")
	ErrServerNotSelected       = errors.New("standards: server is not selected by the task's pins")
	ErrExceptionNotFound       = errors.New("standards: no such control exception on this task")
	ErrExceptionAlreadyActive  = errors.New("standards: an active exception already exists")
	ErrExceptionOwnerNotMember = errors.New("standards: exception owner is not a member of the project")
	ErrExceptionExpiryInvalid  = errors.New("standards: exception expiry is invalid")
)

// FieldError reports a validation failure on a named input field.
type FieldError struct {
	Field   string
	Message string
}

func (e *FieldError) Error() string { return e.Field + ": " + e.Message }

// Report statuses and rejection reasons matching docs/api-slice-9.md.
const (
	ReportStatusAccepted = "accepted"
	ReportStatusMissing  = "missing"
	ReportStatusRejected = "rejected"
	ReportStatusNone     = "none"

	ReasonRunIncomplete    = "run_incomplete"
	ReasonNotAFile         = "not_a_file"
	ReasonTooLarge         = "too_large"
	ReasonNotValidJSON     = "not_valid_json"
	ReasonDoesNotMatchTask = "does_not_match_task"
	ReasonWrongServer      = "wrong_server"
	ReasonControlInvalid   = "control_invalid"
	ReasonContainsSecret   = "contains_secret"
)

var rejectionMessages = map[string]string{
	ReasonRunIncomplete:    "The check did not finish, so its findings were not read. Run the check again, or open the run to see why it stopped.",
	ReasonNotAFile:         "The check's findings path was not a regular file, so it was not read. Open the run's artifacts to see what the check wrote.",
	ReasonTooLarge:         "The check's findings file is larger than this mangest accepts (%d KiB), so its findings are not shown. Ask whoever runs mangest to raise the limit, or open the run's artifacts.",
	ReasonNotValidJSON:     "The check wrote its findings in a form mangest does not read, so they are not shown. Open the run's artifacts to see what it wrote.",
	ReasonDoesNotMatchTask: "The check's findings did not match this task's control list, so they are not shown. Update the task file or check playbook so they match.",
	ReasonWrongServer:      "The check's findings named a different server, so they are not shown. Check the playbook so each server writes its own name.",
	ReasonControlInvalid:   "The check reported a control mangest could not accept, so its findings are not shown. Open the run's artifacts and check the control list.",
	ReasonContainsSecret:   "The check's findings held a hidden value, so they were discarded. Change the check so it does not write secrets into findings.",
}

const (
	msgNone    = "This check has not run on this server yet. Run the check to see its findings."
	msgMissing = "The check did not write a findings file for this server. Open the run to see whether this check reports single settings on this system."
)

func reportMessage(status, reason string, maxKiB int) string {
	switch status {
	case ReportStatusAccepted:
		return ""
	case ReportStatusMissing:
		return msgMissing
	case ReportStatusNone:
		return msgNone
	case ReportStatusRejected:
		msg, ok := rejectionMessages[reason]
		if !ok {
			return ""
		}
		if reason == ReasonTooLarge {
			return fmt.Sprintf(msg, maxKiB)
		}
		return msg
	default:
		return ""
	}
}

// CellEvidence is advisory evidence attached to one standards cell.
type CellEvidence struct {
	Status  string        `json:"status"`
	Current bool          `json:"current"`
	Counts  ControlCounts `json:"counts"`
}

// ControlCounts counts findings by their displayed outcome.
type ControlCounts struct {
	NotMet        int `json:"not_met"`
	Accepted      int `json:"accepted"`
	CheckFailed   int `json:"check_failed"`
	Unknown       int `json:"unknown"`
	NotReported   int `json:"not_reported"`
	NotApplicable int `json:"not_applicable"`
	Met           int `json:"met"`
}

// ControlsReport summarizes the report shown for a task and server.
type ControlsReport struct {
	Status      string     `json:"status"`
	Message     string     `json:"message"`
	RunID       *int64     `json:"run_id"`
	TaskVersion *int       `json:"task_version"`
	CommitHash  string     `json:"commit_hash"`
	ObservedAt  *time.Time `json:"observed_at"`
	Current     bool       `json:"current"`
	Earlier     bool       `json:"earlier"`
}

// Control is one catalog control with its outcome, active exception and
// matching framework references.
type Control struct {
	ID         string             `json:"id"`
	Title      string             `json:"title"`
	Outcome    *string            `json:"outcome"`
	Shown      string             `json:"shown"`
	Observed   string             `json:"observed"`
	Expected   string             `json:"expected"`
	Exception  *ControlException  `json:"exception"`
	References []ControlReference `json:"references"`
}

// ControlsReply is the answer of GET /standards/{task_id}/servers/{server_id}/controls.
type ControlsReply struct {
	Report   ControlsReport `json:"report"`
	Controls []Control      `json:"controls"`
}

// shown keeps exceptions limited to a not_met finding. applies remains an
// explicit seam because group applicability is a later slice; it is true here.
func shown(outcome string, hasReport, activeException, applies bool) string {
	if !applies || !hasReport {
		return "not_reported"
	}
	if outcome == "not_met" && activeException {
		return "accepted_exception"
	}
	switch outcome {
	case "met":
		return "meets"
	case "not_met":
		return "not_met"
	case "not_applicable":
		return "not_applicable"
	case "unknown":
		return "not_judged"
	case "check_failed":
		return "check_failed"
	default:
		return "not_reported"
	}
}

// Controls reads the evidence report and catalog controls for one task and server.
func (s *Service) Controls(ctx context.Context, project, taskID, serverID int64) (ControlsReply, error) {
	taskVersion, cat, err := s.taskCatalog(ctx, project, taskID)
	if err != nil {
		return ControlsReply{}, err
	}
	if err := s.ensureServer(ctx, project, serverID); err != nil {
		return ControlsReply{}, err
	}
	if cat == nil {
		return ControlsReply{}, ErrTaskHasNoCatalog
	}

	latest, err := s.latestCellReport(ctx, project, taskID, serverID)
	if err != nil {
		return ControlsReply{}, err
	}

	var (
		showRep *reportRow
		earlier bool
		current bool
		status  = ReportStatusNone
		reason  string
		now     = s.now().UTC()
	)
	if latest != nil {
		status = latest.status
		reason = latest.reason
	}
	if latest != nil && latest.status == ReportStatusAccepted {
		showRep = latest
		current = latest.taskVersion == taskVersion && now.Sub(latest.observedAt) <= StaleAfter
	} else {
		prev, err := s.latestAcceptedReport(ctx, project, taskID, serverID)
		if err != nil {
			return ControlsReply{}, err
		}
		if prev != nil {
			showRep = prev
			earlier = true
			current = false
		}
	}

	rep := ControlsReport{
		Status:  status,
		Message: reportMessage(status, reason, s.evidenceMaxKiB),
		Current: current,
		Earlier: earlier,
	}
	obs := map[string]observationRow{}
	var reportPlatform string
	if showRep != nil {
		rep.RunID = &showRep.runID
		rep.TaskVersion = &showRep.taskVersion
		rep.CommitHash = showRep.commitHash
		t := showRep.observedAt.UTC()
		rep.ObservedAt = &t
		reportPlatform = parsePlatformString(showRep.platformJSON)
		obs, err = s.loadObservations(ctx, showRep.id)
		if err != nil {
			return ControlsReply{}, err
		}
	} else if latest != nil {
		rep.RunID = &latest.runID
		rep.TaskVersion = &latest.taskVersion
		rep.CommitHash = latest.commitHash
		t := latest.observedAt.UTC()
		rep.ObservedAt = &t
	}

	excs, err := s.activeExceptionsForServer(ctx, project, taskID, serverID, now)
	if err != nil {
		return ControlsReply{}, err
	}
	refs, err := s.referencesForPlatform(ctx, project, taskID, reportPlatform)
	if err != nil {
		return ControlsReply{}, err
	}

	controls := make([]Control, 0, len(cat.Controls))
	for _, cc := range cat.Controls {
		c := Control{
			ID:         cc.ID,
			Title:      cc.Title,
			References: refs[cc.ID],
		}
		if c.References == nil {
			c.References = []ControlReference{}
		}
		if exc, ok := excs[cc.ID]; ok {
			e := exc
			c.Exception = &e
		}
		o, hasObs := obs[cc.ID]
		if hasObs {
			out := o.outcome
			c.Outcome = &out
			c.Observed = o.observed
			c.Expected = o.expected
		}
		c.Shown = shown(o.outcome, hasObs, c.Exception != nil, true)
		controls = append(controls, c)
	}
	return ControlsReply{Report: rep, Controls: controls}, nil
}

type reportRow struct {
	id           int64
	runID        int64
	taskVersion  int
	commitHash   string
	observedAt   time.Time
	status       string
	reason       string
	platformJSON string
}

type observationRow struct {
	outcome  string
	observed string
	expected string
}

func (s *Service) taskCatalog(ctx context.Context, project, taskID int64) (int, *tasks.Catalog, error) {
	var (
		version int
		defJSON sql.NullString
	)
	err := s.q.QueryRowContext(ctx, `SELECT t.version, tv.definition_json
		FROM tasks t
		LEFT JOIN task_versions tv ON tv.task_id = t.id AND tv.version = t.version
		WHERE t.project_id = ? AND t.id = ?`, project, taskID).Scan(&version, &defJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil, ErrTaskNotFound
	}
	if err != nil {
		return 0, nil, fmt.Errorf("read task %d: %w", taskID, err)
	}
	cat, err := decodeCatalog(defJSON.String)
	if err != nil {
		return 0, nil, fmt.Errorf("decode catalog of task %d: %w", taskID, err)
	}
	return version, cat, nil
}

func (s *Service) ensureServer(ctx context.Context, project, serverID int64) error {
	var one int
	err := s.q.QueryRowContext(ctx, `SELECT 1 FROM servers WHERE project_id = ? AND id = ?`, project, serverID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrServerNotFound
	}
	if err != nil {
		return fmt.Errorf("check server %d: %w", serverID, err)
	}
	return nil
}

func decodeCatalog(defJSON string) (*tasks.Catalog, error) {
	if defJSON == "" || !strings.Contains(defJSON, `"evidence"`) {
		return nil, nil
	}
	var holder struct {
		Evidence *tasks.Catalog `json:"evidence"`
	}
	if err := json.Unmarshal([]byte(defJSON), &holder); err != nil {
		return nil, err
	}
	return holder.Evidence, nil
}

func (s *Service) latestCellReport(ctx context.Context, project, taskID, serverID int64) (*reportRow, error) {
	var runID int64
	err := s.q.QueryRowContext(ctx, `SELECT r.id
		FROM runs r
		JOIN run_servers rs ON rs.run_id = r.id
		WHERE r.project_id = ? AND r.task_id = ? AND rs.server_id = ?
			AND r.status <> 'running'
			AND NOT (rs.status IS 'not_targeted' AND (r.status = 'succeeded' OR r.reason IS 'no_servers_targeted'))
		ORDER BY r.id DESC
		LIMIT 1`, project, taskID, serverID).Scan(&runID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find latest run for task %d server %d: %w", taskID, serverID, err)
	}
	return s.scanReportRow(ctx, `SELECT id, run_id, task_version, commit_hash, observed_at, status, reason, platform
		FROM evidence_reports
		WHERE project_id = ? AND run_id = ? AND server_id = ?`, project, runID, serverID)
}

func (s *Service) latestAcceptedReport(ctx context.Context, project, taskID, serverID int64) (*reportRow, error) {
	return s.scanReportRow(ctx, `SELECT id, run_id, task_version, commit_hash, observed_at, status, reason, platform
		FROM evidence_reports
		WHERE project_id = ? AND task_id = ? AND server_id = ? AND status = 'accepted'
		ORDER BY run_id DESC
		LIMIT 1`, project, taskID, serverID)
}

func (s *Service) scanReportRow(ctx context.Context, query string, args ...any) (*reportRow, error) {
	var (
		r      reportRow
		obsStr string
	)
	err := s.q.QueryRowContext(ctx, query, args...).Scan(
		&r.id, &r.runID, &r.taskVersion, &r.commitHash, &obsStr, &r.status, &r.reason, &r.platformJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read evidence report: %w", err)
	}
	t, err := time.Parse(time.RFC3339, obsStr)
	if err != nil {
		return nil, fmt.Errorf("parse evidence report observed_at: %w", err)
	}
	r.observedAt = t.UTC()
	return &r, nil
}

func (s *Service) loadObservations(ctx context.Context, reportID int64) (map[string]observationRow, error) {
	rows, err := s.q.QueryContext(ctx, `SELECT control_id, outcome, observed, expected
		FROM control_observations WHERE report_id = ?`, reportID)
	if err != nil {
		return nil, fmt.Errorf("read observations of report %d: %w", reportID, err)
	}
	defer rows.Close()
	out := map[string]observationRow{}
	for rows.Next() {
		var (
			id  string
			obs observationRow
		)
		if err := rows.Scan(&id, &obs.outcome, &obs.observed, &obs.expected); err != nil {
			return nil, fmt.Errorf("scan observation of report %d: %w", reportID, err)
		}
		out[id] = obs
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read observations of report %d: %w", reportID, err)
	}
	return out, nil
}

func parsePlatformString(raw string) string {
	if raw == "" || raw == "{}" {
		return ""
	}
	var p struct {
		Distribution string `json:"distribution"`
		Version      string `json:"version"`
	}
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return ""
	}
	if p.Distribution != "" && p.Version != "" {
		return p.Distribution + " " + p.Version
	}
	return p.Distribution
}
