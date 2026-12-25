package schedules

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// ListByProject lists all schedules in project ordered by id.
func (s *Service) ListByProject(ctx context.Context, project int64) ([]Schedule, error) {
	return s.queryList(ctx, `WHERE ts.project_id = ? ORDER BY ts.id`, project)
}

// ListByTask lists all schedules for taskID in project ordered by id.
func (s *Service) ListByTask(ctx context.Context, project, taskID int64) ([]Schedule, error) {
	if _, _, err := lookupTask(ctx, s.db, project, taskID); err != nil {
		return nil, err
	}
	return s.queryList(ctx, `WHERE ts.project_id = ? AND ts.task_id = ? ORDER BY ts.id`, project, taskID)
}

// Get fetches one schedule in project.
func (s *Service) Get(ctx context.Context, project, id int64) (Schedule, error) {
	sch, err := scanSchedule(s.db.QueryRowContext(ctx, selectCols+` WHERE ts.project_id = ? AND ts.id = ?`, project, id))
	if err != nil {
		return Schedule{}, err
	}
	if err := s.fillApproval(ctx, s.db, &sch); err != nil {
		return Schedule{}, err
	}
	return sch, nil
}

const selectCols = `SELECT ts.id, ts.project_id, ts.task_id, t.name, ts.name, ts.cron_expr, ts.time_zone,
	ts.server_ids_json, ts.values_json, ts.dry_run, ts.show_diff, ts.use_last_commit,
	ts.enabled, ts.paused_reason, ts.next_run_at, ts.last_run_at, ts.last_run_id, ts.last_error,
	ts.last_skip_at, ts.last_skip_reason, u.id, COALESCE(u.display_name, ''),
	ts.created_by, ts.created_at, ts.updated_at, ts.approval_id, t.changes_servers, t.version,
	ts.in_force_approval_id, ts.hold_reason, ts.fallback_approval_id, ts.in_force_verified, ts.running_fallback
	FROM task_schedules ts
	JOIN tasks t ON t.project_id = ts.project_id AND t.id = ts.task_id
	LEFT JOIN users u ON u.id = ts.created_by`

func (s *Service) queryList(ctx context.Context, suffix string, args ...any) ([]Schedule, error) {
	rows, err := s.db.QueryContext(ctx, selectCols+" "+suffix, args...)
	if err != nil {
		return nil, fmt.Errorf("schedules: list: %w", err)
	}
	out := []Schedule{}
	for rows.Next() {
		sch, err := scanSchedule(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, sch)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("schedules: list: %w", err)
	}
	// Read after the rows are closed: the store may hand out a single
	// connection.
	for i := range out {
		if err := s.fillApproval(ctx, s.db, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanSchedule(row rowScanner) (Schedule, error) {
	var (
		sch                       Schedule
		serversJSON, valuesJSON   string
		dry, diff, useLast, enInt int
		nextStr, lastStr, skipStr sql.NullString
		lastRunID, createdBy      sql.NullInt64
		runAs                     sql.NullInt64
		createdStr, updatedStr    string
		approvalID, inForce       sql.NullInt64
		fallback                  sql.NullInt64
	)
	err := row.Scan(
		&sch.ID, &sch.ProjectID, &sch.TaskID, &sch.TaskName, &sch.Name, &sch.CronExpr, &sch.TimeZone,
		&serversJSON, &valuesJSON, &dry, &diff, &useLast,
		&enInt, &sch.PausedReason, &nextStr, &lastStr, &lastRunID, &sch.LastError,
		&skipStr, &sch.LastSkipReason, &runAs, &sch.RunAsName,
		&createdBy, &createdStr, &updatedStr, &approvalID, &sch.changesServers, &sch.taskVersion,
		&inForce, &sch.HoldReason, &fallback, &sch.inForceVerified, &sch.runningFallback,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Schedule{}, ErrNotFound
	}
	if err != nil {
		return Schedule{}, fmt.Errorf("schedules: scan: %w", err)
	}
	sch.DryRun = dry != 0
	sch.ShowDiff = diff != 0
	sch.UseLastCommit = useLast != 0
	sch.Enabled = enInt != 0
	sch.ServerIDs = []int64{}
	_ = json.Unmarshal([]byte(serversJSON), &sch.ServerIDs)
	sch.Values = map[string]any{}
	dec := json.NewDecoder(bytes.NewReader([]byte(valuesJSON)))
	dec.UseNumber()
	_ = dec.Decode(&sch.Values)
	if nextStr.Valid && nextStr.String != "" {
		if t, err := time.Parse(time.RFC3339, nextStr.String); err == nil {
			sch.NextRunAt = &t
		}
	}
	if lastStr.Valid && lastStr.String != "" {
		if t, err := time.Parse(time.RFC3339, lastStr.String); err == nil {
			sch.LastRunAt = &t
		}
	}
	if skipStr.Valid && skipStr.String != "" {
		if t, err := time.Parse(time.RFC3339, skipStr.String); err == nil {
			sch.LastSkipAt = &t
		}
	}
	if runAs.Valid {
		v := runAs.Int64
		sch.RunAsUserID = &v
	}
	if lastRunID.Valid {
		v := lastRunID.Int64
		sch.LastRunID = &v
	}
	if createdBy.Valid {
		v := createdBy.Int64
		sch.CreatedBy = &v
	}
	if approvalID.Valid {
		v := approvalID.Int64
		sch.approvalID = &v
	}
	if inForce.Valid {
		v := inForce.Int64
		sch.inForceID = &v
	}
	if fallback.Valid {
		v := fallback.Int64
		sch.fallbackID = &v
	}
	sch.HoldMessage = HoldMessages[sch.HoldReason]
	sch.CreatedAt, _ = time.Parse(time.RFC3339, createdStr)
	sch.UpdatedAt, _ = time.Parse(time.RFC3339, updatedStr)
	sch.NextRuns = nextRuns(sch)
	return sch, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
