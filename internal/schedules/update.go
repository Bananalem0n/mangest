package schedules

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"mangest/internal/approvals"
	"mangest/internal/audit"
)

// Update modifies an existing schedule in project. Any change but a new
// name or a pause withdraws the schedule's pending request and, when it
// needs approval, asks again (D2).
func (s *Service) Update(ctx context.Context, project, id int64, ch Change) (Schedule, error) {
	// Finding B3: capture, before the transaction, the revision a request
	// for the schedule as changed would bind, unless the change is only a
	// new name or a pause.
	var bound *approvals.Bound
	if pre, err := s.Get(ctx, project, id); err == nil && !onlyNameOrPause(ch, pre) {
		if ch.ServerIDs != nil {
			pre.ServerIDs = *ch.ServerIDs
		}
		if ch.HasValues {
			pre.Values = ch.Values
			if pre.Values == nil {
				pre.Values = map[string]any{}
			}
		}
		if ch.DryRun != nil {
			pre.DryRun = *ch.DryRun
		}
		if ch.ShowDiff != nil {
			pre.ShowDiff = *ch.ShowDiff
		}
		if ch.UseLastCommit != nil {
			pre.UseLastCommit = *ch.UseLastCommit
		}
		if needs, err := s.needsApproval(ctx, s.db, pre); err != nil {
			return Schedule{}, err
		} else if needs {
			if bound, err = s.bind(ctx, pre); err != nil {
				return Schedule{}, err
			}
			defer s.drop(ctx, bound)
		}
	}
	defer s.releaseAfter(ctx)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Schedule{}, fmt.Errorf("schedules: begin update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	cur, err := scanSchedule(tx.QueryRowContext(ctx, selectCols+` WHERE ts.project_id = ? AND ts.id = ?`, project, id))
	if err != nil {
		return Schedule{}, err
	}
	if err := s.fillApproval(ctx, tx, &cur); err != nil {
		return Schedule{}, err
	}
	before := cur

	changes := audit.Changes{}
	if ch.Name != nil {
		n, err := cleanName(*ch.Name)
		if err != nil {
			return Schedule{}, err
		}
		changes.Note("name", cur.Name, n)
		cur.Name = n
	}
	recalcNext := false
	if ch.CronExpr != nil {
		c := strings.TrimSpace(*ch.CronExpr)
		if _, err := ParseCron(c); err != nil {
			return Schedule{}, &FieldError{Field: "cron_expr", Message: fmt.Sprintf("Invalid cron expression: %s.", err.Error())}
		}
		if c != cur.CronExpr {
			changes.Note("cron_expr", cur.CronExpr, c)
			cur.CronExpr = c
			recalcNext = true
		}
	}
	if ch.TimeZone != nil {
		zone, _, err := loadZone(*ch.TimeZone)
		if err != nil {
			return Schedule{}, err
		}
		if zone != cur.TimeZone {
			changes.Note("time_zone", cur.TimeZone, zone)
			cur.TimeZone = zone
			recalcNext = true
		}
	}
	if ch.ServerIDs != nil {
		ids, err := cleanServerIDs(*ch.ServerIDs)
		if err != nil {
			return Schedule{}, err
		}
		if err := checkServersInProject(ctx, tx, project, ids); err != nil {
			return Schedule{}, err
		}
		cur.ServerIDs = ids
	}
	if ch.HasValues {
		if ch.Values == nil {
			cur.Values = map[string]any{}
		} else {
			cur.Values = ch.Values
		}
	}
	if ch.DryRun != nil {
		cur.DryRun = *ch.DryRun
	}
	if ch.ShowDiff != nil {
		cur.ShowDiff = *ch.ShowDiff
	}
	if ch.UseLastCommit != nil {
		cur.UseLastCommit = *ch.UseLastCommit
	}
	if ch.Enabled != nil && *ch.Enabled != cur.Enabled {
		changes.Note("enabled", cur.Enabled, *ch.Enabled)
		cur.Enabled = *ch.Enabled
		recalcNext = true
	}
	// Turned on again, by anyone: mangest's reason for pausing it goes. The
	// next start checks the rights of the person it runs as again.
	if cur.Enabled {
		cur.PausedReason = ""
	}

	serversBytes, _ := json.Marshal(cur.ServerIDs)
	valuesBytes, err := json.Marshal(cur.Values)
	if err != nil {
		return Schedule{}, &FieldError{Field: "values", Message: "Values must be a valid JSON object."}
	}
	beforeValues, _ := json.Marshal(before.Values)

	asksAgain := cur.CronExpr != before.CronExpr || cur.TimeZone != before.TimeZone || !slices.Equal(cur.ServerIDs, before.ServerIDs) ||
		!bytes.Equal(valuesBytes, beforeValues) || cur.DryRun != before.DryRun || cur.ShowDiff != before.ShowDiff ||
		cur.UseLastCommit != before.UseLastCommit || (cur.Enabled && !before.Enabled)
	// Turning on a schedule whose request was refused or let expire is how
	// an admin asks again.
	if ch.Enabled != nil && *ch.Enabled && (before.Approval.Status == ApprovalRejected || before.Approval.Status == approvals.StatusExpired) {
		asksAgain = true
	}
	needs, err := s.needsApproval(ctx, tx, cur)
	if err != nil {
		return Schedule{}, err
	}
	// One that needs approval and was never asked for (saved before its
	// environment asked for approval) asks now, as the next start would;
	// but never on a pause or a new name, which capture nothing: a pause is
	// the emergency stop and must always save.
	if needs && before.approvalID == nil && !onlyNameOrPause(ch, before) {
		asksAgain = true
	}
	now := s.clock().UTC().Truncate(time.Second)
	nowStr := now.Format(time.RFC3339)
	// docs/api-execution.md, 6.3 (B1, H5): a change that asks again, a
	// pause, or no longer needing approval clears the revision in force in
	// this transaction; it is never revived.
	why := ""
	switch {
	case !needs:
		why = "not_needed"
	case !cur.Enabled && before.Enabled:
		why = "paused"
	case asksAgain:
		why = "edited"
	}
	if why != "" {
		if err := s.clearIn(ctx, tx, before, why, now); err != nil {
			return Schedule{}, err
		}
		cur.inForceID = nil
	}
	if !needs {
		cur.HoldReason = ""
	}
	approved := !needs || (cur.inForceID != nil && cur.HoldReason == "")
	if asksAgain && s.approvalsService() != nil {
		actor := audit.ActorOf(ctx)
		if before.approvalID != nil {
			if err := s.approvalsService().CancelIn(ctx, tx, project, *before.approvalID, actor.UserID, actor.Name); err != nil {
				return Schedule{}, err
			}
		}
		cur.approvalID = nil
		if needs {
			appID, err := s.request(ctx, tx, cur, actor, bound, approvals.RoleRequest)
			if err != nil {
				return Schedule{}, err
			}
			cur.approvalID = &appID
			cur.HoldReason = HoldAwaiting
			approved = false
		}
	}
	if !cur.Enabled || !approved {
		cur.NextRunAt = nil
	} else if recalcNext || cur.NextRunAt == nil {
		parsed, err := ParseCron(cur.CronExpr)
		if err != nil {
			return Schedule{}, &FieldError{Field: "cron_expr", Message: err.Error()}
		}
		nxt, err := parsed.NextIn(now, zoneOf(cur.TimeZone))
		if err != nil {
			return Schedule{}, &FieldError{Field: "cron_expr", Message: err.Error()}
		}
		cur.NextRunAt = &nxt
	}

	var nextArg any
	if cur.NextRunAt != nil {
		nextArg = cur.NextRunAt.UTC().Format(time.RFC3339)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE task_schedules
		SET name = ?, cron_expr = ?, time_zone = ?, server_ids_json = ?, values_json = ?, dry_run = ?, show_diff = ?, use_last_commit = ?, enabled = ?, paused_reason = ?, next_run_at = ?, approval_id = ?, hold_reason = ?, updated_at = ?
		WHERE project_id = ? AND id = ?`,
		cur.Name, cur.CronExpr, cur.TimeZone, string(serversBytes), string(valuesBytes),
		boolInt(cur.DryRun), boolInt(cur.ShowDiff), boolInt(cur.UseLastCommit), boolInt(cur.Enabled), cur.PausedReason,
		nextArg, cur.approvalID, cur.HoldReason, nowStr, project, id); err != nil {
		return Schedule{}, fmt.Errorf("schedules: update: %w", err)
	}
	if len(changes) > 0 {
		if err := audit.Record(ctx, tx, audit.Event{
			ProjectID:   project,
			Action:      "task.schedule_updated",
			SubjectType: "task",
			SubjectID:   cur.TaskID,
			SubjectName: cur.TaskName,
			Changes:     changes,
			At:          now,
		}); err != nil {
			return Schedule{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Schedule{}, fmt.Errorf("schedules: commit update: %w", err)
	}
	return s.Get(ctx, project, id)
}

// onlyNameOrPause reports whether ch changes nothing but the name, or turns
// the schedule off: no request is made for such a change.
func onlyNameOrPause(ch Change, cur Schedule) bool {
	return ch.CronExpr == nil && ch.TimeZone == nil && ch.ServerIDs == nil && !ch.HasValues && ch.DryRun == nil &&
		ch.ShowDiff == nil && ch.UseLastCommit == nil && (ch.Enabled == nil || !*ch.Enabled)
}
