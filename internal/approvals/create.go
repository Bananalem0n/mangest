package approvals

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"mangest/internal/audit"
	"mangest/internal/revisions"
)

// Create makes a request, or, for a task run, returns the pending request
// the same person already made for the same task version, servers, values
// and switches, so a retry never makes two.
func (s *Service) Create(ctx context.Context, project int64, in Input) (Approval, error) {
	// The capture holds go however this ends: a recorded request took them
	// over, and one that was the same as a pending request, or failed,
	// never needs them.
	defer s.dropCapture(ctx, in.Bound)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Approval{}, fmt.Errorf("approvals: begin create: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.expireIn(ctx, tx); err != nil {
		return Approval{}, err
	}
	id, err := s.findSame(ctx, tx, project, in)
	if err != nil {
		return Approval{}, err
	}
	if id == 0 {
		if id, err = s.CreateIn(ctx, tx, project, in); err != nil {
			return Approval{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Approval{}, fmt.Errorf("approvals: commit create: %w", err)
	}
	return s.Get(ctx, project, id)
}

func (s *Service) dropCapture(ctx context.Context, b *Bound) {
	if s.revs == nil || b == nil {
		return
	}
	_ = s.revs.Drop(context.WithoutCancel(ctx), b.Snapshot.Claim)
	if b.Inventory != nil {
		_ = s.revs.Drop(context.WithoutCancel(ctx), b.Inventory.Claim)
	}
}

// DropCapture lets go of a capture whose request was not recorded.
func (s *Service) DropCapture(ctx context.Context, b *Bound) { s.dropCapture(ctx, b) }

func (s *Service) findSame(ctx context.Context, tx *sql.Tx, project int64, in Input) (int64, error) {
	if in.Kind != KindRun {
		return 0, nil
	}
	servers, values, err := encode(in)
	if err != nil {
		return 0, err
	}
	// A bound request is the same only for the same revision and binding
	// (docs/api-execution.md, 4.2 step 2).
	var snap any
	key := ""
	if in.Bound != nil {
		snap, key = in.Bound.Snapshot.SnapshotID, in.Bound.Binding.Key
	}
	var id int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM run_approvals
		WHERE project_id = ? AND kind = 'run' AND status = 'pending' AND requested_by = ? AND task_id = ? AND task_version = ?
		AND server_ids_json = ? AND values_json = ? AND dry_run = ? AND show_diff = ? AND use_last_commit = ?
		AND snapshot_id IS ? AND binding_key = ?
		ORDER BY id LIMIT 1`,
		project, in.RequestedBy, in.TaskID, in.TaskVersion, servers, values,
		boolInt(in.DryRun), boolInt(in.ShowDiff), boolInt(in.UseLastCommit), snap, key).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("approvals: look for the same request: %w", err)
	}
	return id, nil
}

func encode(in Input) (string, string, error) {
	servers, err := json.Marshal(in.ServerIDs)
	if err != nil {
		return "", "", fmt.Errorf("approvals: encode servers: %w", err)
	}
	values := in.Values
	if values == nil {
		values = map[string]any{}
	}
	vals, err := json.Marshal(values)
	if err != nil {
		return "", "", fmt.Errorf("approvals: encode values: %w", err)
	}
	return string(servers), string(vals), nil
}

// CreateIn makes a request in tx, the transaction that also saves what it
// is for, and records task.run_approval_requested.
func (s *Service) CreateIn(ctx context.Context, tx *sql.Tx, project int64, in Input) (int64, error) {
	if in.Kind != KindRun && in.Kind != KindSchedule {
		return 0, fmt.Errorf("approvals: kind %q is not a kind of request", in.Kind)
	}
	servers, values, err := encode(in)
	if err != nil {
		return 0, err
	}
	var schedule any
	if in.Kind == KindSchedule {
		schedule = in.ScheduleID
	}
	now := s.now().UTC().Truncate(time.Second)
	var taskName, commit string
	var repository int64
	if err := tx.QueryRowContext(ctx, `SELECT t.name, t.repository_id, COALESCE(r.commit_hash, '') FROM tasks t
		LEFT JOIN repositories r ON r.id = t.repository_id
		WHERE t.project_id = ? AND t.id = ?`, project, in.TaskID).Scan(&taskName, &repository, &commit); err != nil {
		return 0, fmt.Errorf("approvals: read task: %w", err)
	}
	role := in.Role
	if role == "" {
		role = RoleRequest
	}
	var snap, invSnap any
	bindingJSON, bindingKey := "", ""
	if b := in.Bound; b != nil {
		// Record (docs/api-execution.md, 4.2 step 3): the capture is still
		// held and ready, and the live rows still bind what was captured.
		holds := []revisions.Hold{b.Snapshot}
		if b.Inventory != nil {
			holds = append(holds, *b.Inventory)
		}
		for _, h := range holds {
			if err := revisions.ReadyIn(ctx, tx, h.SnapshotID); err != nil {
				return 0, err
			}
			held, err := revisions.HeldIn(ctx, tx, h)
			if err != nil {
				return 0, err
			}
			if !held {
				return 0, revisions.ErrUnavailable
			}
		}
		bi := b.Binding.Input
		bi.ProjectID, bi.TaskID, bi.TaskVersion, bi.RepositoryID = project, in.TaskID, in.TaskVersion, repository
		bi.ServerIDs, bi.Values, bi.DryRun, bi.ShowDiff = in.ServerIDs, in.Values, in.DryRun, in.ShowDiff
		live, err := revisions.Read(ctx, tx, bi, true)
		if err != nil {
			return 0, err
		}
		if live.Key != b.Binding.Key || live.Commit != b.Binding.Commit {
			return 0, &revisions.SyncIncompleteError{Why: "the live state moved during the capture"}
		}
		commit = live.Commit
		snap, bindingJSON, bindingKey = b.Snapshot.SnapshotID, live.JSON, live.Key
		if b.Inventory != nil {
			invSnap = b.Inventory.SnapshotID
		}
		for _, h := range holds {
			if err := revisions.DropIn(ctx, tx, h.Claim); err != nil {
				return 0, err
			}
		}
	}
	// target_change_mark: the last target change the binding read here
	// already includes (docs/api-execution.md, 23). request_change_mark is
	// the same, and an approval never overwrites it.
	res, err := tx.ExecContext(ctx, `INSERT INTO run_approvals
		(project_id, task_id, kind, task_version, schedule_id, server_ids_json, values_json, dry_run, show_diff, use_last_commit,
		 status, requested_by, requester_name, created_at, expires_at, commit_hash,
		 snapshot_id, inventory_snapshot_id, binding_json, binding_key, role, target_change_mark, request_change_mark)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'pending', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?,
		 (SELECT COALESCE(max(id), 0) FROM target_changes), (SELECT COALESCE(max(id), 0) FROM target_changes))`,
		project, in.TaskID, in.Kind, in.TaskVersion, schedule, servers, values,
		boolInt(in.DryRun), boolInt(in.ShowDiff), boolInt(in.UseLastCommit),
		in.RequestedBy, in.RequesterName, now.Format(time.RFC3339), now.Add(Lifetime).Format(time.RFC3339), commit,
		snap, invSnap, bindingJSON, bindingKey, role)
	if err != nil {
		return 0, fmt.Errorf("approvals: insert: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("approvals: read inserted id: %w", err)
	}
	changes := audit.Changes{"approval_id": [2]any{nil, id}, "kind": [2]any{nil, in.Kind}}
	if in.Kind == KindSchedule {
		changes["schedule_id"] = [2]any{nil, in.ScheduleID}
	}
	if err := audit.Record(ctx, tx, audit.Event{
		ProjectID: project, Action: "task.run_approval_requested", SubjectType: "task",
		SubjectID: in.TaskID, SubjectName: taskName, Changes: changes, At: now,
	}); err != nil {
		return 0, err
	}
	return id, nil
}

// CancelIn withdraws request id in tx when it is still pending, for a
// schedule that was changed or deleted. actorID is 0 when mangest does it.
func (s *Service) CancelIn(ctx context.Context, tx *sql.Tx, project, id, actorID int64, actorName string) error {
	if err := s.expireIn(ctx, tx); err != nil {
		return err
	}
	cur, err := scanApproval(tx.QueryRowContext(ctx, selectCols+` WHERE a.project_id = ? AND a.id = ?`, project, id))
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if cur.Status != StatusPending {
		return nil
	}
	return s.decide(ctx, tx, cur, StatusCancelled, "task.run_approval_cancelled", actorID, actorName, "")
}
