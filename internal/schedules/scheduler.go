package schedules

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"mangest/internal/audit"
)

// Tick finds all enabled schedules due at or before the clock's now and takes each
// through docs/api-slice-7.md, "Each start": a start one period late or
// more is skipped (Q4); one with no person to run as pauses (Q3); the rest
// go to the RunnerFunc, which may pause the schedule or skip the start in
// turn. Each due start moves next_run_at on first, so it is taken once.
func (s *Service) Tick(ctx context.Context) error {
	s.mu.Lock()
	runner := s.runner
	s.mu.Unlock()
	if runner == nil {
		return nil
	}

	now := s.clock().UTC().Truncate(time.Second)
	nowStr := now.Format(time.RFC3339)

	due, err := s.queryList(ctx, `WHERE ts.enabled = 1 AND ts.next_run_at IS NOT NULL AND ts.next_run_at <= ? ORDER BY ts.next_run_at, ts.id`, nowStr)
	if err != nil {
		return err
	}
	var errs []error
	for _, sch := range due {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := s.start(ctx, runner, sch, now); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// start takes one due start of sch at now.
func (s *Service) start(ctx context.Context, runner RunnerFunc, sch Schedule, now time.Time) error {
	nowStr := now.Format(time.RFC3339)
	loc := zoneOf(sch.TimeZone)
	var nextArg any
	late := false
	latest := *sch.NextRunAt
	if parsed, err := ParseCron(sch.CronExpr); err == nil {
		if nxt, err := parsed.NextIn(now, loc); err == nil {
			nextArg = nxt.Format(time.RFC3339)
		}
		latest, late = latestMissed(parsed, *sch.NextRunAt, now, loc)
	}
	res, err := s.db.ExecContext(ctx, `UPDATE task_schedules SET next_run_at = ?, updated_at = ?
		WHERE id = ? AND enabled = 1 AND next_run_at IS NOT NULL AND next_run_at <= ?`,
		nextArg, nowStr, sch.ID, nowStr)
	if err != nil {
		return fmt.Errorf("schedules: take the start of schedule %d: %w", sch.ID, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil
	}

	if late {
		return s.skip(ctx, sch, now, fmt.Sprintf("The start due at %s was skipped because it was one period late or more when mangest looked for it.",
			latest.In(loc).Format("2006-01-02 15:04 MST")))
	}
	if sch.RunAsUserID == nil {
		return s.pause(ctx, sch, now, NoMakerReason)
	}
	runID, rerr := runner(ctx, sch)
	var pe *PauseError
	var se *SkipError
	switch {
	case errors.Is(rerr, ErrTurnedOff):
		return nil
	case errors.As(rerr, &pe):
		return s.pause(ctx, sch, now, pe.Reason)
	case errors.As(rerr, &se):
		return s.skip(ctx, sch, now, se.Reason)
	}
	var lastRunArg any
	lastErr := ""
	if rerr != nil {
		lastErr = rerr.Error()
	} else if runID > 0 {
		lastRunArg = runID
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE task_schedules SET last_run_at = ?, last_run_id = ?, last_error = ? WHERE id = ?`,
		nowStr, lastRunArg, lastErr, sch.ID); err != nil {
		return fmt.Errorf("schedules: record the start of schedule %d: %w", sch.ID, err)
	}
	return nil
}

// latestMissed is Q4 measured from the latest missed start: the latest start at or before now, counted from due, the
// oldest one not taken yet, and whether that start is one period late or
// more, the period being the time from it to the start after it. The
// latest start is always followed by one after now, so it is late only
// when that next start cannot be worked out.
func latestMissed(c Cron, due, now time.Time, loc *time.Location) (time.Time, bool) {
	latest := due
	for {
		after, err := c.NextIn(latest, loc)
		if err != nil {
			return latest, true
		}
		if now.Before(after) {
			return latest, false
		}
		latest = after
	}
}

// pause turns sch off with reason, as mangest, and puts it in the trail
// (Q3). It stays off until someone turns it on.
func (s *Service) pause(ctx context.Context, sch Schedule, now time.Time, reason string) error {
	defer s.releaseAfter(ctx)
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE task_schedules SET enabled = 0, next_run_at = NULL, paused_reason = ?, updated_at = ? WHERE id = ?`,
			reason, now.Format(time.RFC3339), sch.ID); err != nil {
			return fmt.Errorf("schedules: pause schedule %d: %w", sch.ID, err)
		}
		// docs/api-execution.md, 6.3: a pause by mangest clears the
		// revision in force too.
		cur, err := scanSchedule(tx.QueryRowContext(ctx, selectCols+` WHERE ts.id = ?`, sch.ID))
		if err != nil {
			return err
		}
		if err := s.clearIn(audit.WithActor(ctx, audit.Mangest), tx, cur, "paused", now); err != nil {
			return err
		}
		return audit.Record(audit.WithActor(ctx, audit.Mangest), tx, audit.Event{
			ProjectID:   sch.ProjectID,
			Action:      "task.schedule_paused",
			SubjectType: "task",
			SubjectID:   sch.TaskID,
			SubjectName: sch.TaskName,
			Changes:     audit.Changes{"schedule": [2]any{sch.Name, sch.Name}, "enabled": [2]any{true, false}, "paused_reason": [2]any{"", reason}},
			At:          now,
		})
	})
}

// skip records that this start of sch did not happen, and why (Q4), as
// mangest. The schedule stays as it is.
func (s *Service) skip(ctx context.Context, sch Schedule, now time.Time, reason string) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE task_schedules SET last_skip_at = ?, last_skip_reason = ? WHERE id = ?`,
			now.Format(time.RFC3339), reason, sch.ID); err != nil {
			return fmt.Errorf("schedules: record the skip of schedule %d: %w", sch.ID, err)
		}
		return audit.Record(audit.WithActor(ctx, audit.Mangest), tx, audit.Event{
			ProjectID:   sch.ProjectID,
			Action:      "task.schedule_skipped",
			SubjectType: "task",
			SubjectID:   sch.TaskID,
			SubjectName: sch.TaskName,
			Changes:     audit.Changes{"schedule": [2]any{sch.Name, sch.Name}, "reason": [2]any{nil, reason}},
			At:          now,
		})
	})
}

// StartLoop polls Tick at interval until ctx is cancelled.
func (s *Service) StartLoop(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 15 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.Tick(ctx); err != nil && ctx.Err() == nil {
				s.logger().Warn("a look for due schedule starts failed", "error", err)
			}
		}
	}
}
