package standards

import (
	"context"
	"fmt"
	"strings"
	"time"

	"mangest/internal/tasks"
)

type runServerKey struct {
	runID    int64
	serverID int64
}

type taskControlServerKey struct {
	taskID    int64
	controlID string
	serverID  int64
}

type gridReport struct {
	id          int64
	taskVersion int
	observedAt  time.Time
	status      string
}

func (s *Service) attachEvidence(ctx context.Context, project int64, g *Grid, byTask map[int64]int, catalogs map[int64]*tasks.Catalog) error {
	if len(catalogs) == 0 {
		return nil
	}

	runIDs := collectGridRunIDs(g.Cells, catalogs)
	reports, acceptedIDs, err := s.loadGridReports(ctx, project, runIDs)
	if err != nil {
		return err
	}
	obsByReport, err := s.loadGridObservations(ctx, acceptedIDs)
	if err != nil {
		return err
	}

	taskIDs := make([]int64, 0, len(catalogs))
	for tid := range catalogs {
		taskIDs = append(taskIDs, tid)
	}
	now := s.now().UTC()
	activeExc, err := s.loadGridActiveExceptions(ctx, project, taskIDs, now)
	if err != nil {
		return err
	}

	for i := range g.Cells {
		c := &g.Cells[i]
		cat := catalogs[c.TaskID]
		if cat == nil {
			continue
		}
		ev := &CellEvidence{Status: ReportStatusNone}
		if c.RunID != nil {
			if rep, ok := reports[runServerKey{*c.RunID, c.ServerID}]; ok {
				ev.Status = rep.status
				if rep.status == ReportStatusAccepted {
					stdVersion := g.Standards[byTask[c.TaskID]].Version
					ev.Current = rep.taskVersion == stdVersion && now.Sub(rep.observedAt) <= StaleAfter
					ev.Counts = countReportControls(cat, c.TaskID, c.ServerID, obsByReport[rep.id], activeExc)
				}
			}
		}
		c.Evidence = ev
	}
	return nil
}

func countReportControls(cat *tasks.Catalog, taskID, serverID int64, obs map[string]string, activeExc map[taskControlServerKey]struct{}) ControlCounts {
	var counts ControlCounts
	for _, ctrl := range cat.Controls {
		outcome, ok := obs[ctrl.ID]
		if !ok {
			counts.NotReported++
			continue
		}
		switch outcome {
		case "met":
			counts.Met++
		case "not_met":
			if _, hasExc := activeExc[taskControlServerKey{taskID, ctrl.ID, serverID}]; hasExc {
				counts.Accepted++
			} else {
				counts.NotMet++
			}
		case "not_applicable":
			counts.NotApplicable++
		case "unknown":
			counts.Unknown++
		case "check_failed":
			counts.CheckFailed++
		}
	}
	return counts
}

func collectGridRunIDs(cells []Cell, catalogs map[int64]*tasks.Catalog) []int64 {
	seen := map[int64]struct{}{}
	var out []int64
	for _, c := range cells {
		if c.RunID == nil || catalogs[c.TaskID] == nil {
			continue
		}
		if _, ok := seen[*c.RunID]; !ok {
			seen[*c.RunID] = struct{}{}
			out = append(out, *c.RunID)
		}
	}
	return out
}

func (s *Service) loadGridReports(ctx context.Context, project int64, runIDs []int64) (map[runServerKey]gridReport, []int64, error) {
	out := map[runServerKey]gridReport{}
	if len(runIDs) == 0 {
		return out, nil, nil
	}
	args := make([]any, 0, len(runIDs)+1)
	args = append(args, project)
	for _, id := range runIDs {
		args = append(args, id)
	}
	q := `SELECT id, run_id, server_id, task_version, observed_at, status
		FROM evidence_reports
		WHERE project_id = ? AND run_id IN (` + placeholders(len(runIDs)) + `)`
	rows, err := s.q.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("read grid evidence reports of project %d: %w", project, err)
	}
	defer rows.Close()
	var acceptedIDs []int64
	for rows.Next() {
		var (
			id, runID, serverID int64
			taskVer             int
			obsStr, status      string
		)
		if err := rows.Scan(&id, &runID, &serverID, &taskVer, &obsStr, &status); err != nil {
			return nil, nil, fmt.Errorf("scan grid evidence report: %w", err)
		}
		at, err := time.Parse(time.RFC3339, obsStr)
		if err != nil {
			return nil, nil, fmt.Errorf("parse evidence report observed_at: %w", err)
		}
		out[runServerKey{runID, serverID}] = gridReport{
			id:          id,
			taskVersion: taskVer,
			observedAt:  at.UTC(),
			status:      status,
		}
		if status == ReportStatusAccepted {
			acceptedIDs = append(acceptedIDs, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read grid evidence reports of project %d: %w", project, err)
	}
	return out, acceptedIDs, nil
}

func (s *Service) loadGridObservations(ctx context.Context, reportIDs []int64) (map[int64]map[string]string, error) {
	out := map[int64]map[string]string{}
	if len(reportIDs) == 0 {
		return out, nil
	}
	args := make([]any, 0, len(reportIDs))
	for _, id := range reportIDs {
		args = append(args, id)
	}
	q := `SELECT report_id, control_id, outcome
		FROM control_observations
		WHERE report_id IN (` + placeholders(len(reportIDs)) + `)`
	rows, err := s.q.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("read grid control observations: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			reportID           int64
			controlID, outcome string
		)
		if err := rows.Scan(&reportID, &controlID, &outcome); err != nil {
			return nil, fmt.Errorf("scan grid control observation: %w", err)
		}
		m := out[reportID]
		if m == nil {
			m = map[string]string{}
			out[reportID] = m
		}
		m[controlID] = outcome
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read grid control observations: %w", err)
	}
	return out, nil
}

func (s *Service) loadGridActiveExceptions(ctx context.Context, project int64, taskIDs []int64, now time.Time) (map[taskControlServerKey]struct{}, error) {
	out := map[taskControlServerKey]struct{}{}
	if len(taskIDs) == 0 {
		return out, nil
	}
	args := make([]any, 0, len(taskIDs)+2)
	args = append(args, project, now.UTC().Format(time.RFC3339))
	for _, id := range taskIDs {
		args = append(args, id)
	}
	q := `SELECT task_id, control_id, server_id
		FROM control_exceptions
		WHERE project_id = ? AND revoked_at IS NULL AND expires_at > ?
			AND task_id IN (` + placeholders(len(taskIDs)) + `)`
	rows, err := s.q.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("read grid active exceptions of project %d: %w", project, err)
	}
	defer rows.Close()
	for rows.Next() {
		var k taskControlServerKey
		if err := rows.Scan(&k.taskID, &k.controlID, &k.serverID); err != nil {
			return nil, fmt.Errorf("scan grid active exception: %w", err)
		}
		out[k] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read grid active exceptions of project %d: %w", project, err)
	}
	return out, nil
}

func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat("?,", n-1) + "?"
}
