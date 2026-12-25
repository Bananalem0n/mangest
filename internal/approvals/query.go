package approvals

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"mangest/internal/revisions"
)

func (s *Service) List(ctx context.Context, project int64, status string) ([]Approval, error) {
	if err := s.expire(ctx); err != nil {
		return nil, err
	}
	query := selectCols + ` WHERE a.project_id = ?`
	args := []any{project}
	if status != "" {
		query += ` AND a.status = ?`
		args = append(args, status)
	}
	query += ` ORDER BY a.id DESC`

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("approvals: list: %w", err)
	}
	var out []Approval
	for rows.Next() {
		app, err := scanApproval(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, app)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("approvals: list: %w", err)
	}
	// Server names are read after the rows are closed: the store may hand
	// out a single connection.
	for i := range out {
		s.nameServers(ctx, &out[i])
	}
	if out == nil {
		out = []Approval{}
	}
	return out, nil
}

func (s *Service) Get(ctx context.Context, project, id int64) (Approval, error) {
	if err := s.expire(ctx); err != nil {
		return Approval{}, err
	}
	app, err := scanApproval(s.db.QueryRowContext(ctx, selectCols+` WHERE a.project_id = ? AND a.id = ?`, project, id))
	if err != nil {
		return Approval{}, err
	}
	s.nameServers(ctx, &app)
	return app, nil
}

const selectCols = `SELECT a.id, a.project_id, a.kind, a.task_id, t.name, a.task_version, t.version, a.schedule_id, COALESCE(ts.name, ''),
	a.server_ids_json, a.values_json, a.dry_run, a.show_diff, a.use_last_commit, a.status, a.requested_by, a.requester_name,
	a.created_at, a.expires_at, a.decided_by, a.decider_name, a.decided_at, a.note, a.run_id, a.commit_hash, COALESCE(tv.saved_by, 0),
	COALESCE(a.snapshot_id, 0), COALESCE(a.inventory_snapshot_id, 0), a.binding_json, a.binding_key, a.role, a.superseded_by,
	COALESCE(rs.state, 'none'), a.independent, a.revoked_by, a.revoker_name, a.revoked_at, a.revoke_note
	FROM run_approvals a
	JOIN tasks t ON t.project_id = a.project_id AND t.id = a.task_id
	LEFT JOIN task_schedules ts ON ts.project_id = a.project_id AND ts.id = a.schedule_id
	LEFT JOIN task_versions tv ON tv.task_id = a.task_id AND tv.version = a.task_version
	LEFT JOIN revision_snapshots rs ON rs.id = a.snapshot_id`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanApproval(row rowScanner) (Approval, error) {
	var (
		app                    Approval
		serversJSON, valsJSON  string
		dry, diff, useLast     int
		taskVersion, schedule  sql.NullInt64
		decidedBy, runID       sql.NullInt64
		createdStr, expiresStr string
		decidedStr             sql.NullString
		superseded             sql.NullInt64
		files                  string
		independent            int
		revokedBy              sql.NullInt64
		revokedStr             sql.NullString
	)
	err := row.Scan(
		&app.ID, &app.ProjectID, &app.Kind, &app.TaskID, &app.TaskName, &taskVersion, &app.CurrentTaskVersion, &schedule, &app.ScheduleName,
		&serversJSON, &valsJSON, &dry, &diff, &useLast, &app.Status, &app.RequestedBy, &app.RequesterName,
		&createdStr, &expiresStr, &decidedBy, &app.DeciderName, &decidedStr, &app.Note, &runID, &app.Commit, &app.savedBy,
		&app.snapshotID, &app.inventorySnapshotID, &app.bindingJSON, &app.bindingKey, &app.Role, &superseded, &files,
		&independent, &revokedBy, &app.RevokerName, &revokedStr, &app.RevokeNote,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Approval{}, ErrNotFound
	}
	if err != nil {
		return Approval{}, fmt.Errorf("approvals: scan: %w", err)
	}
	app.TaskVersion = ptr(taskVersion)
	app.ScheduleID = ptr(schedule)
	app.SupersededBy = ptr(superseded)
	if files == revisions.StateReady {
		files = "kept"
	}
	app.Revision = Revision{Commit: app.Commit, TaskVersion: app.TaskVersion, Files: files, OtherInventory: revisions.OtherOf(app.bindingJSON)}
	app.BindingSummary = revisions.Summarize(app.bindingJSON)
	if app.BindingSummary == nil {
		app.BindingSummary = []revisions.Summary{}
	}
	app.DecidedBy = ptr(decidedBy)
	app.RunID = ptr(runID)
	app.Independent = independent != 0
	app.RevokedBy = ptr(revokedBy)
	if revokedStr.Valid && revokedStr.String != "" {
		if t, err := time.Parse(time.RFC3339, revokedStr.String); err == nil {
			app.RevokedAt = &t
		}
	}
	app.DryRun, app.ShowDiff, app.UseLastCommit = dry != 0, diff != 0, useLast != 0
	app.ServerIDs = []int64{}
	if err := json.Unmarshal([]byte(serversJSON), &app.ServerIDs); err != nil {
		return Approval{}, fmt.Errorf("approvals: request %d: servers: %w", app.ID, err)
	}
	app.ServerNames = []string{}
	app.Values = map[string]any{}
	dec := json.NewDecoder(bytes.NewReader([]byte(valsJSON)))
	dec.UseNumber()
	if err := dec.Decode(&app.Values); err != nil {
		return Approval{}, fmt.Errorf("approvals: request %d: values: %w", app.ID, err)
	}
	if app.CreatedAt, err = time.Parse(time.RFC3339, createdStr); err != nil {
		return Approval{}, fmt.Errorf("approvals: request %d: created_at: %w", app.ID, err)
	}
	if app.ExpiresAt, err = time.Parse(time.RFC3339, expiresStr); err != nil {
		return Approval{}, fmt.Errorf("approvals: request %d: expires_at: %w", app.ID, err)
	}
	if decidedStr.Valid && decidedStr.String != "" {
		if t, err := time.Parse(time.RFC3339, decidedStr.String); err == nil {
			app.DecidedAt = &t
		}
	}
	return app, nil
}

func ptr(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	n := v.Int64
	return &n
}

func (s *Service) nameServers(ctx context.Context, app *Approval) {
	for _, sid := range app.ServerIDs {
		var name string
		if err := s.db.QueryRowContext(ctx, `SELECT name FROM servers WHERE project_id = ? AND id = ?`, app.ProjectID, sid).Scan(&name); err == nil {
			app.ServerNames = append(app.ServerNames, name)
		} else {
			app.ServerNames = append(app.ServerNames, fmt.Sprintf("#%d", sid))
		}
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
