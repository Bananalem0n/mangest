package tasks

import (
	"context"
	"fmt"
	"time"
)

// Suggestion is a task offered beside a person's favorites
// (docs/api-suggestions.md).
type Suggestion struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// SuggestionWindow is how far back starts count.
const SuggestionWindow = 30 * 24 * time.Hour

// Suggestions returns the tasks of project that person started by hand,
// successfully and not as a dry run, in the last SuggestionWindow, most
// starts first, then the latest start, then the lower id. Archived tasks and
// the person's favorites are left out. Only runs with evidence whose trigger
// is person count: schedules, approvals, custom runs and runs from before
// evidence existed never do. Whether the person may run each one now is the
// caller's to check, so every candidate is returned.
func (s *Service) Suggestions(ctx context.Context, project, person int64) ([]Suggestion, error) {
	since := s.now().Add(-SuggestionWindow).UTC().Truncate(time.Second).Format(time.RFC3339)
	rows, err := s.db.QueryContext(ctx, `SELECT t.id, t.name FROM runs r
		JOIN run_evidence e ON e.run_id = r.id AND e.trigger = 'person'
		JOIN tasks t ON t.project_id = r.project_id AND t.id = r.task_id AND t.archived_at IS NULL
		WHERE r.project_id = ? AND r.started_by_user_id = ? AND r.status = 'succeeded' AND r.dry_run = 0
			AND r.started_at >= ?
			AND NOT EXISTS (SELECT 1 FROM task_favorites f WHERE f.person_id = r.started_by_user_id
				AND f.project_id = r.project_id AND f.task_id = r.task_id)
		GROUP BY t.id ORDER BY count(*) DESC, max(r.started_at) DESC, t.id`, project, person, since)
	if err != nil {
		return nil, fmt.Errorf("suggest tasks: %w", err)
	}
	defer rows.Close()
	list := []Suggestion{}
	for rows.Next() {
		var g Suggestion
		if err := rows.Scan(&g.ID, &g.Name); err != nil {
			return nil, fmt.Errorf("suggest tasks: %w", err)
		}
		list = append(list, g)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("suggest tasks: %w", err)
	}
	return list, nil
}
