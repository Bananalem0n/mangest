package schedules

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"mangest/internal/approvals"
	"mangest/internal/audit"
)

// ErrInputsChanged means the schedule's own row no longer matches the
// request being approved (finding B1): approval_inputs_changed.
var ErrInputsChanged = errors.New("schedules: the schedule's servers, values or switches differ from the request")

// ApprovedIn puts app, the request of schedule id just approved in tx, in
// force: the schedule runs its revision from now, and the revision it ran
// before, if any, is replaced (promotion, docs/api-execution.md, 8.2). The
// schedule's next start is counted from now when it is on.
func (s *Service) ApprovedIn(ctx context.Context, tx *sql.Tx, project, id int64, app approvals.Approval) error {
	cur, err := scanSchedule(tx.QueryRowContext(ctx, selectCols+` WHERE ts.project_id = ? AND ts.id = ?`, project, id))
	if err != nil {
		return err
	}
	// B1: the start runs what the approval row holds; the schedule's own
	// row must say the same.
	want, _ := json.Marshal(cur.Values)
	got, _ := json.Marshal(app.Values)
	if !slices.Equal(cur.ServerIDs, app.ServerIDs) || !bytes.Equal(want, got) || cur.DryRun != app.DryRun ||
		cur.ShowDiff != app.ShowDiff || cur.UseLastCommit != app.UseLastCommit {
		return ErrInputsChanged
	}
	now := s.clock().UTC().Truncate(time.Second)
	// The revision that was in force becomes the fallback when it
	// is verified; otherwise a fallback still eligible is kept. Anything
	// else is let go, and released once this commits.
	var fallback any
	if cur.inForceID != nil && *cur.inForceID != app.ID {
		if cur.inForceVerified {
			fallback = *cur.inForceID
		} else if cur.fallbackID != nil {
			ok, err := fallbackEligibleIn(ctx, tx, *cur.fallbackID)
			if err != nil {
				return err
			}
			if ok {
				fallback = *cur.fallbackID
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE task_schedules SET in_force_approval_id = ?, fallback_approval_id = ?, in_force_verified = 0,
		running_fallback = 0, hold_reason = '', legacy_hold = 0, updated_at = ? WHERE id = ?`, app.ID, fallback, now.Format(time.RFC3339), id); err != nil {
		return fmt.Errorf("schedules: put the approval of schedule %d in force: %w", id, err)
	}
	if cur.inForceID != nil && *cur.inForceID != app.ID {
		var oldCommit string
		var oldVersion sql.NullInt64
		_ = tx.QueryRowContext(ctx, `SELECT commit_hash, task_version FROM run_approvals WHERE id = ?`, *cur.inForceID).Scan(&oldCommit, &oldVersion)
		if err := audit.Record(ctx, tx, audit.Event{
			ProjectID: project, Action: "task.schedule_promoted", SubjectType: "task", SubjectID: cur.TaskID, SubjectName: cur.TaskName,
			Changes: audit.Changes{"schedule": [2]any{cur.Name, cur.Name}, "approval_id": [2]any{*cur.inForceID, app.ID},
				"commit": [2]any{oldCommit, app.Commit}, "task_version": [2]any{oldVersion.Int64, app.TaskVersion}}, At: now,
		}); err != nil {
			return err
		}
	}
	if !cur.Enabled {
		return nil
	}
	parsed, err := ParseCron(cur.CronExpr)
	if err != nil {
		return fmt.Errorf("schedules: schedule %d: %w", id, err)
	}
	nxt, err := parsed.NextIn(now, zoneOf(cur.TimeZone))
	if err != nil {
		return fmt.Errorf("schedules: schedule %d: %w", id, err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE task_schedules SET next_run_at = ?, updated_at = ? WHERE id = ?`,
		nxt.Format(time.RFC3339), now.Format(time.RFC3339), id); err != nil {
		return fmt.Errorf("schedules: give schedule %d its next start: %w", id, err)
	}
	return nil
}

// needsApproval reports whether a run sch starts would need a second
// person now (docs/api-slice-7.md, "Which runs need approval", "Approval of
// a schedule"): a server is in a require_approval environment.
// changes_servers plays no part (D7), and a dry run needs it too (D11).
func (s *Service) needsApproval(ctx context.Context, q dbQuerier, sch Schedule) (bool, error) {
	if s.approvalsService() == nil {
		return false, nil
	}
	names, err := approvals.RequiredEnvironmentsIn(ctx, q, sch.ProjectID, sch.ServerIDs)
	if err != nil {
		return false, err
	}
	return len(names) > 0, nil
}

// request makes a request of kind schedule for sch as it is, in tx, bound
// to the revision captured before tx. With a capture configured, a request
// whose capture is missing or was made for other inputs is refused
// (sync_incomplete): nothing is saved. Without one (a test of schedules
// alone), the request covers no revision and can never be approved.
func (s *Service) request(ctx context.Context, tx *sql.Tx, sch Schedule, asker audit.Actor, bound *approvals.Bound, role string) (int64, error) {
	if asker.UserID == 0 {
		return 0, errors.New("schedules: a request for approval needs a person to ask for it")
	}
	if s.captureFn() != nil && !matches(bound, sch) {
		return 0, errNoCapture()
	}
	if !matches(bound, sch) {
		bound = nil
	}
	return s.approvalsService().CreateIn(ctx, tx, sch.ProjectID, approvals.Input{
		Kind: approvals.KindSchedule, TaskID: sch.TaskID, TaskVersion: sch.taskVersion, ScheduleID: sch.ID,
		ServerIDs: sch.ServerIDs, Values: sch.Values, DryRun: sch.DryRun, ShowDiff: sch.ShowDiff, UseLastCommit: sch.UseLastCommit,
		RequestedBy: asker.UserID, RequesterName: asker.Name, Bound: bound, Role: role,
	})
}

// clearIn clears sch's revision in force and its fallback, in tx, with
// task.schedule_revision_cleared (docs/api-execution.md, 6.3). A cleared
// revision is never revived. The snapshots nothing references any more
// are released once tx commits (releaseAfter).
func (s *Service) clearIn(ctx context.Context, tx *sql.Tx, sch Schedule, why string, now time.Time) error {
	if sch.inForceID == nil {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE task_schedules SET in_force_approval_id = NULL, fallback_approval_id = NULL, in_force_verified = 0,
		running_fallback = 0 WHERE id = ?`, sch.ID); err != nil {
		return fmt.Errorf("schedules: clear the revision of schedule %d: %w", sch.ID, err)
	}
	return audit.Record(ctx, tx, audit.Event{
		ProjectID: sch.ProjectID, Action: "task.schedule_revision_cleared", SubjectType: "task", SubjectID: sch.TaskID,
		SubjectName: sch.TaskName, Changes: audit.Changes{"schedule": [2]any{sch.Name, sch.Name}, "why": [2]any{nil, why},
			"approval_id": [2]any{*sch.inForceID, nil}}, At: now,
	})
}

// releaseAfter deletes, after a commit, the snapshots nothing references.
func (s *Service) releaseAfter(ctx context.Context) {
	if a := s.approvalsService(); a != nil && a.Revisions() != nil {
		_ = a.Revisions().Release(context.WithoutCancel(ctx))
	}
}
