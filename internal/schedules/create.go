package schedules

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"mangest/internal/approvals"
	"mangest/internal/audit"
	"mangest/internal/revisions"
)

// Create stores a new schedule on taskID in project. One that needs
// approval is saved with a request, asked by the person saving it, and no
// next start.
func (s *Service) Create(ctx context.Context, project, taskID int64, in Input) (Schedule, error) {
	name, err := cleanName(in.Name)
	if err != nil {
		return Schedule{}, err
	}
	cronText := strings.TrimSpace(in.CronExpr)
	parsed, err := ParseCron(cronText)
	if err != nil {
		return Schedule{}, &FieldError{Field: "cron_expr", Message: fmt.Sprintf("Invalid cron expression: %s.", err.Error())}
	}
	zone, loc, err := loadZone(in.TimeZone)
	if err != nil {
		return Schedule{}, err
	}
	serverIDs, err := cleanServerIDs(in.ServerIDs)
	if err != nil {
		return Schedule{}, err
	}
	values := in.Values
	if values == nil {
		values = map[string]any{}
	}
	valuesBytes, err := json.Marshal(values)
	if err != nil {
		return Schedule{}, &FieldError{Field: "values", Message: "Values must be a valid JSON object."}
	}
	serversBytes, _ := json.Marshal(serverIDs)

	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	now := s.clock().UTC().Truncate(time.Second)
	nowStr := now.Format(time.RFC3339)
	var nextArg any
	if enabled {
		nxt, err := parsed.NextIn(now, loc)
		if err != nil {
			return Schedule{}, &FieldError{Field: "cron_expr", Message: err.Error()}
		}
		nextArg = nxt.Format(time.RFC3339)
	}

	actor := audit.ActorOf(ctx)
	var createdBy any
	if actor.UserID != 0 {
		createdBy = actor.UserID
	}

	// Finding B3: the revision a request binds is captured before the
	// transaction, whenever a server is in a require_approval environment
	// now; the transaction only records it.
	pre := Schedule{ProjectID: project, TaskID: taskID, ServerIDs: serverIDs, Values: values, DryRun: in.DryRun,
		ShowDiff: in.ShowDiff, UseLastCommit: in.UseLastCommit}
	if err := s.db.QueryRowContext(ctx, `SELECT version FROM tasks WHERE project_id = ? AND id = ?`, project, taskID).Scan(&pre.taskVersion); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Schedule{}, fmt.Errorf("schedules: read task: %w", err)
	}
	var bound *approvals.Bound
	if needs, err := s.needsApproval(ctx, s.db, pre); err != nil {
		return Schedule{}, err
	} else if needs {
		if bound, err = s.bind(ctx, pre); err != nil {
			return Schedule{}, err
		}
		defer s.drop(ctx, bound)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Schedule{}, fmt.Errorf("schedules: begin create: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	taskName, archived, err := lookupTask(ctx, tx, project, taskID)
	if err != nil {
		return Schedule{}, err
	}
	if archived {
		return Schedule{}, ErrTaskArchived
	}
	if err := checkServersInProject(ctx, tx, project, serverIDs); err != nil {
		return Schedule{}, err
	}

	res, err := tx.ExecContext(ctx, `INSERT INTO task_schedules
		(project_id, task_id, name, cron_expr, time_zone, server_ids_json, values_json, dry_run, show_diff, use_last_commit, enabled, next_run_at, created_by, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		project, taskID, name, cronText, zone, string(serversBytes), string(valuesBytes),
		boolInt(in.DryRun), boolInt(in.ShowDiff), boolInt(in.UseLastCommit), boolInt(enabled),
		nextArg, createdBy, nowStr, nowStr)
	if err != nil {
		return Schedule{}, fmt.Errorf("schedules: insert: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Schedule{}, fmt.Errorf("schedules: read inserted id: %w", err)
	}
	if err := audit.Record(ctx, tx, audit.Event{
		ProjectID:   project,
		Action:      "task.schedule_created",
		SubjectType: "task",
		SubjectID:   taskID,
		SubjectName: taskName,
		Changes:     audit.Changes{"schedule": [2]any{nil, name}, "cron_expr": [2]any{nil, cronText}, "time_zone": [2]any{nil, zone}},
		At:          now,
	}); err != nil {
		return Schedule{}, err
	}
	saved, err := scanSchedule(tx.QueryRowContext(ctx, selectCols+` WHERE ts.project_id = ? AND ts.id = ?`, project, id))
	if err != nil {
		return Schedule{}, err
	}
	needs, err := s.needsApproval(ctx, tx, saved)
	if err != nil {
		return Schedule{}, err
	}
	if needs {
		appID, err := s.request(ctx, tx, saved, actor, bound, approvals.RoleRequest)
		if err != nil {
			return Schedule{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE task_schedules SET approval_id = ?, next_run_at = NULL, hold_reason = ? WHERE id = ?`,
			appID, HoldAwaiting, id); err != nil {
			return Schedule{}, fmt.Errorf("schedules: link request: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return Schedule{}, fmt.Errorf("schedules: commit create: %w", err)
	}
	return s.Get(ctx, project, id)
}

// errNoCapture: a schedule that needs approval was saved with nothing to
// bind its request to (no capture, or the schedule changed meanwhile).
func errNoCapture() error {
	return &revisions.SyncIncompleteError{Why: "the schedule's request has no captured revision"}
}
