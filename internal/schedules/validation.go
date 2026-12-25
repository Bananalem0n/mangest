package schedules

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// nextRuns is the schedule's next three starts, from next_run_at; none
// when it has no next start.
func nextRuns(sch Schedule) []time.Time {
	out := []time.Time{}
	if sch.NextRunAt == nil {
		return out
	}
	parsed, err := ParseCron(sch.CronExpr)
	if err != nil {
		return out
	}
	loc := zoneOf(sch.TimeZone)
	at := sch.NextRunAt.UTC()
	out = append(out, at)
	for len(out) < 3 {
		nxt, err := parsed.NextIn(at, loc)
		if err != nil {
			break
		}
		out = append(out, nxt)
		at = nxt
	}
	return out
}

// loadZone checks a schedule's time zone, an IANA name; none is UTC.
func loadZone(raw string) (string, *time.Location, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		name = "UTC"
	}
	// "Local" is the zone of the machine mangest runs on, which the person
	// choosing a schedule's zone cannot see.
	loc, err := time.LoadLocation(name)
	if err != nil || name == "Local" {
		return "", nil, &FieldError{Field: "time_zone", Message: fmt.Sprintf("%q is not a time zone mangest knows. Use a name such as Asia/Jakarta or UTC.", name)}
	}
	return name, loc, nil
}

// zoneOf is the location of a stored time zone name. A name was checked
// when it was saved and the zone database is built into the program, so
// it loads; UTC is the fallback all the same.
func zoneOf(name string) *time.Location {
	if _, loc, err := loadZone(name); err == nil {
		return loc
	}
	return time.UTC
}

type dbQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func lookupTask(ctx context.Context, q dbQuerier, project, taskID int64) (string, bool, error) {
	var name string
	var archived sql.NullString
	err := q.QueryRowContext(ctx, `SELECT name, archived_at FROM tasks WHERE project_id = ? AND id = ?`, project, taskID).
		Scan(&name, &archived)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, ErrTaskNotFound
	}
	if err != nil {
		return "", false, fmt.Errorf("schedules: look up task: %w", err)
	}
	return name, archived.Valid && archived.String != "", nil
}

func checkServersInProject(ctx context.Context, q dbQuerier, project int64, ids []int64) error {
	for _, id := range ids {
		var exists bool
		if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM servers WHERE project_id = ? AND id = ? AND in_inventory = 1)`, project, id).Scan(&exists); err != nil {
			return fmt.Errorf("schedules: check server %d: %w", id, err)
		}
		if !exists {
			return &FieldError{Field: "server_ids", Message: fmt.Sprintf("There is no active server with id %d in this project.", id)}
		}
	}
	return nil
}

func cleanName(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", &FieldError{Field: "name", Message: "Schedule name must be valid UTF-8 text."}
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", &FieldError{Field: "name", Message: "Give the schedule a name."}
	}
	if utf8.RuneCountInString(trimmed) > 120 {
		return "", &FieldError{Field: "name", Message: "Use a schedule name of 120 characters or fewer."}
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) {
			return "", &FieldError{Field: "name", Message: "Schedule name cannot contain control characters."}
		}
	}
	return trimmed, nil
}

func cleanServerIDs(ids []int64) ([]int64, error) {
	if len(ids) == 0 {
		return nil, &FieldError{Field: "server_ids", Message: "Choose at least one server for the schedule."}
	}
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id < 1 {
			return nil, &FieldError{Field: "server_ids", Message: "Server ids must be positive whole numbers."}
		}
		if slices.Contains(out, id) {
			return nil, &FieldError{Field: "server_ids", Message: fmt.Sprintf("Server %d is listed more than once.", id)}
		}
		out = append(out, id)
	}
	return out, nil
}
