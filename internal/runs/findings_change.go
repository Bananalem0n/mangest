package runs

import (
	"context"
	"database/sql"
	"fmt"
)

type standardCounts struct {
	notMet      int
	checkFailed int
	unknown     int
}

func (c standardCounts) anyNonZero() bool {
	return c.notMet > 0 || c.checkFailed > 0 || c.unknown > 0
}

// notifyStandardChanged compares each accepted report of runID with the newest
// earlier accepted report of the same project, task and server. When any
// server's counts changed (or a first accepted report has counts above zero),
// it invokes the registered onStandardChanged hook with the summed counts.
func (s *Service) notifyStandardChanged(ctx context.Context, runID int64) error {
	s.mu.Lock()
	fn := s.onStandardChanged
	s.mu.Unlock()
	if fn == nil {
		return nil
	}

	var (
		project int64
		taskID  sql.NullInt64
	)
	if err := s.db.QueryRowContext(ctx, `SELECT project_id, task_id FROM runs WHERE id = ?`, runID).Scan(&project, &taskID); err != nil {
		return fmt.Errorf("standard changed for run %d: %w", runID, err)
	}
	if !taskID.Valid {
		// Custom runs have no task or control catalog.
		return nil
	}
	task := taskID.Int64

	rows, err := s.db.QueryContext(ctx, `WITH ranked AS (
		SELECT r.server_id, r.run_id,
			COALESCE(SUM(CASE WHEN o.outcome = 'not_met' THEN 1 ELSE 0 END), 0) AS not_met,
			COALESCE(SUM(CASE WHEN o.outcome = 'check_failed' THEN 1 ELSE 0 END), 0) AS check_failed,
			COALESCE(SUM(CASE WHEN o.outcome = 'unknown' THEN 1 ELSE 0 END), 0) AS unknown,
			ROW_NUMBER() OVER (PARTITION BY r.server_id ORDER BY r.run_id DESC) AS rn
		FROM evidence_reports r
		LEFT JOIN control_observations o ON o.report_id = r.id
		WHERE r.project_id = ? AND r.task_id = ? AND r.status = 'accepted' AND r.run_id <= ?
		  AND r.server_id IN (SELECT server_id FROM evidence_reports WHERE run_id = ? AND status = 'accepted')
		GROUP BY r.id, r.server_id, r.run_id
	)
	SELECT cur.not_met, cur.check_failed, cur.unknown,
		prev.run_id, COALESCE(prev.not_met, 0), COALESCE(prev.check_failed, 0), COALESCE(prev.unknown, 0)
	FROM ranked cur
	LEFT JOIN ranked prev ON prev.server_id = cur.server_id AND prev.rn = 2
	WHERE cur.rn = 1 AND cur.run_id = ?`,
		project, task, runID, runID, runID)
	if err != nil {
		return fmt.Errorf("standard changed for run %d: %w", runID, err)
	}
	defer rows.Close()

	var total standardCounts
	servers := 0
	for rows.Next() {
		var (
			cur, prev standardCounts
			prevRunID sql.NullInt64
		)
		if err := rows.Scan(&cur.notMet, &cur.checkFailed, &cur.unknown,
			&prevRunID, &prev.notMet, &prev.checkFailed, &prev.unknown); err != nil {
			return fmt.Errorf("standard changed for run %d: %w", runID, err)
		}
		var changed bool
		if !prevRunID.Valid {
			changed = cur.anyNonZero()
		} else {
			changed = cur != prev
		}
		if changed {
			total.notMet += cur.notMet
			total.checkFailed += cur.checkFailed
			total.unknown += cur.unknown
			servers++
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("standard changed for run %d: %w", runID, err)
	}
	if servers > 0 {
		fn(project, task, total.notMet, total.checkFailed, total.unknown, servers)
	}
	return nil
}

// SetOnStandardChanged registers a callback invoked when a finished check run
// changes any server's accepted control counts.
func (s *Service) SetOnStandardChanged(fn func(project, task int64, notMet, checkFailed, unknown, servers int)) {
	s.mu.Lock()
	s.onStandardChanged = fn
	s.mu.Unlock()
}
