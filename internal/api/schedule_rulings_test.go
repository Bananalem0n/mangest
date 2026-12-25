package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"mangest/internal/schedules"
)

// dryRunSchedule makes, as the person acting, a dry-run hourly schedule of
// the task on this machine. It waits for approval, a dry run too (D11);
// due makes it due all the same, and the rights of the person it runs as
// are checked before approval ("Each start", steps 2 and 3).
func (x *approvalAPI) dryRunSchedule(t *testing.T, name string) int64 {
	t.Helper()
	sch := x.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", x.task),
		fmt.Sprintf(`{"name": %q, "cron_expr": "@hourly", "server_ids": [%d], "values": {"message": "dry"}, "dry_run": true}`, name, x.server), http.StatusCreated)
	return id(sch["id"])
}

// Q3: a schedule whose maker may no longer start it is paused with a
// plain reason, the pause is in the trail as done by mangest, nothing
// starts, and it is not tried again every period.
func TestScheduleOfMakerWhoLostTheRightPauses(t *testing.T) {
	for _, c := range []struct {
		name, change, reason string
	}{
		{"account disabled", `UPDATE users SET disabled_at = '2026-12-12T00:00:00Z' WHERE id = ?`, "disabled"},
		{"taken out of the project", `DELETE FROM project_members WHERE project_id = 1 AND user_id = ?`, "role"},
		{"made a viewer", `UPDATE project_members SET role = 'viewer' WHERE project_id = 1 AND user_id = ?`, "task"},
		{"operator without protected servers", `UPDATE project_members SET role = 'operator', may_run_protected = 0 WHERE project_id = 1 AND user_id = ?`, "protected"},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newApprovalAPI(t)
			x.actAs(t, "admin")
			schID := x.dryRunSchedule(t, "Hourly check")
			x.actAs(t, "owner")
			if _, err := x.db.DB().Exec(c.change, x.people["admin"]); err != nil {
				t.Fatal(err)
			}

			x.due(t, schID)
			if n := x.count(t, `SELECT count(*) FROM runs`); n != 0 {
				t.Fatalf("%d runs started for a maker who lost the right, want none", n)
			}
			s := x.schedule(t, schID)
			reason, _ := s["paused_reason"].(string)
			if s["enabled"] != false || s["next_run_at"] != nil || !strings.Contains(reason, c.reason) {
				t.Fatalf("schedule = enabled %v, next %v, reason %q; want paused, with a reason about %q", s["enabled"], s["next_run_at"], reason, c.reason)
			}
			if s["last_error"] != "" {
				t.Errorf("last_error = %q, want the reason in paused_reason", s["last_error"])
			}
			if n := x.count(t, `SELECT count(*) FROM audit_events WHERE action = 'task.schedule_paused' AND actor_user_id IS NULL AND actor_name = 'mangest' AND changes_json LIKE ?`, "%"+reason+"%"); n != 1 {
				t.Errorf("task.schedule_paused by mangest with the reason: %d events, want 1", n)
			}

			// The next period does not try again.
			x.due(t, schID)
			if n := x.count(t, `SELECT count(*) FROM audit_events WHERE action = 'task.schedule_paused'`); n != 1 {
				t.Errorf("%d pauses recorded, want 1: the paused schedule was tried again", n)
			}
		})
	}
}

// Q3: a schedule with no maker never runs, and never as user 1.
func TestScheduleWithNoMakerDoesNotRunAsTheOwner(t *testing.T) {
	x := newApprovalAPI(t)
	schID := x.dryRunSchedule(t, "Orphan")
	if _, err := x.db.DB().Exec(`UPDATE task_schedules SET created_by = NULL WHERE id = ?`, schID); err != nil {
		t.Fatal(err)
	}
	if s := x.schedule(t, schID); s["run_as_user_id"] != nil || s["run_as_name"] != "" {
		t.Errorf("run as = %v %q, want null and \"\"", s["run_as_user_id"], s["run_as_name"])
	}

	x.due(t, schID)
	if n := x.count(t, `SELECT count(*) FROM runs`); n != 0 {
		t.Fatalf("%d runs started for a schedule with no maker, want none", n)
	}
	if s := x.schedule(t, schID); s["enabled"] != false || s["paused_reason"] == "" {
		t.Errorf("schedule = %v, want paused with a reason", s)
	}

	// The runner itself refuses one, whatever calls it.
	sch, err := x.sched.Get(context.Background(), 1, schID)
	if err != nil {
		t.Fatal(err)
	}
	runID, err := x.srv.ExecuteScheduledRun(context.Background(), sch)
	var pe *schedules.PauseError
	if !errors.As(err, &pe) || runID != 0 {
		t.Errorf("ExecuteScheduledRun with no maker = %d, %v; want a pause", runID, err)
	}
	if n := x.count(t, `SELECT count(*) FROM runs`); n != 0 {
		t.Errorf("%d runs started, want none", n)
	}
}

// Q3 before D2 ("Each start", steps 2 and 3): an approved schedule whose
// task changed would ask a second person again, but when its maker lost
// the right first, it pauses and asks nobody.
func TestLostRightsPauseBeforeAskingForApprovalAgain(t *testing.T) {
	x := newApprovalAPI(t)
	x.actAs(t, "admin")
	sch := x.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", x.task),
		fmt.Sprintf(`{"name": "Nightly", "cron_expr": "@daily", "server_ids": [%d], "values": {"message": "night"}}`, x.server), http.StatusCreated)
	schID, appID := id(sch["id"]), id(sch["approval"].(obj)["approval_id"])
	x.actAs(t, "protected")
	x.want(t, "POST", fmt.Sprintf("/api/projects/1/approvals/%d/approve", appID), x.reviewedBody(t, appID), http.StatusOK)
	x.actAs(t, "owner")
	x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/tasks/%d", x.task), `{"base_version": 1, "summary": "a new version"}`, http.StatusOK)
	if _, err := x.db.DB().Exec(`UPDATE project_members SET role = 'viewer' WHERE project_id = 1 AND user_id = ?`, x.people["admin"]); err != nil {
		t.Fatal(err)
	}

	x.due(t, schID)
	s := x.schedule(t, schID)
	if s["enabled"] != false || s["paused_reason"] == "" || s["last_skip_at"] != nil {
		t.Errorf("schedule = enabled %v, reason %q, skip %v; want paused, not skipped", s["enabled"], s["paused_reason"], s["last_skip_at"])
	}
	if n := x.count(t, `SELECT count(*) FROM run_approvals WHERE status = 'pending'`); n != 0 {
		t.Errorf("%d new requests made for a maker who lost the right, want none", n)
	}
}

// Q3: the schedule says whom it runs as, the person who made it; an edit by
// another admin does not change that.
func TestScheduleSaysWhomItRunsAs(t *testing.T) {
	x := newApprovalAPI(t)
	x.actAs(t, "admin")
	schID := x.dryRunSchedule(t, "Mine")
	x.actAs(t, "owner")
	s := x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/schedules/%d", schID), `{"name": "Renamed by the owner"}`, http.StatusOK)
	if id(s["run_as_user_id"]) != x.people["admin"] || s["run_as_name"] != "admin" || id(s["created_by"]) != x.people["admin"] {
		t.Errorf("schedule = run as %v %q, created by %v; want the admin who made it", s["run_as_user_id"], s["run_as_name"], s["created_by"])
	}
}

// A schedule has a time zone, UTC when none is sent; next_run_at is
// read in it, and next_runs gives the next three starts.
func TestScheduleTimeZoneInTheAPI(t *testing.T) {
	x := newApprovalAPI(t)
	// Without approval in the way, so the schedules get their next starts.
	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"require_approval": false}`, http.StatusOK)
	path := fmt.Sprintf("/api/projects/1/tasks/%d/schedules", x.task)
	s := x.want(t, "POST", path, fmt.Sprintf(`{"name": "Nightly in WIB", "cron_expr": "0 2 * * *", "time_zone": "Asia/Jakarta", "server_ids": [%d], "values": {"message": "night"}, "dry_run": true}`, x.server), http.StatusCreated)
	next, _ := s["next_run_at"].(string)
	runs, _ := s["next_runs"].([]any)
	if s["time_zone"] != "Asia/Jakarta" || !strings.HasSuffix(next, "T19:00:00Z") || len(runs) != 3 || runs[0] != next {
		t.Fatalf("schedule = zone %v, next %v, next_runs %v; want Asia/Jakarta, 19:00 UTC and three starts", s["time_zone"], next, runs)
	}
	for i := 1; i < 3; i++ {
		a, _ := time.Parse(time.RFC3339, runs[i-1].(string))
		b, _ := time.Parse(time.RFC3339, runs[i].(string))
		if b.Sub(a) != 24*time.Hour {
			t.Errorf("next_runs %v are not a day apart", runs)
		}
	}
	schID := id(s["id"])

	s = x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/schedules/%d", schID), `{"time_zone": "UTC"}`, http.StatusOK)
	if next, _ := s["next_run_at"].(string); s["time_zone"] != "UTC" || !strings.HasSuffix(next, "T02:00:00Z") {
		t.Errorf("moved to UTC = zone %v, next %v", s["time_zone"], s["next_run_at"])
	}
	e := x.refused(t, "PATCH", fmt.Sprintf("/api/projects/1/schedules/%d", schID), `{"time_zone": "Mars/Olympus"}`, http.StatusUnprocessableEntity, "validation_error")
	if e["details"].(obj)["field"] != "time_zone" {
		t.Errorf("details = %v, want field time_zone", e["details"])
	}

	plain := x.want(t, "POST", path, fmt.Sprintf(`{"name": "No zone", "cron_expr": "@daily", "server_ids": [%d], "values": {"message": "x"}, "dry_run": true}`, x.server), http.StatusCreated)
	if plain["time_zone"] != "UTC" {
		t.Errorf("no zone sent: time_zone = %v, want UTC", plain["time_zone"])
	}
	e = x.refused(t, "POST", path, fmt.Sprintf(`{"name": "Mars", "cron_expr": "@daily", "time_zone": "Mars/Olympus", "server_ids": [%d], "values": {"message": "x"}, "dry_run": true}`, x.server), http.StatusUnprocessableEntity, "validation_error")
	if e["details"].(obj)["field"] != "time_zone" {
		t.Errorf("details = %v, want field time_zone", e["details"])
	}

	off := x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/schedules/%d", schID), `{"enabled": false}`, http.StatusOK)
	if r, ok := off["next_runs"].([]any); !ok || len(r) != 0 {
		t.Errorf("paused: next_runs = %v, want []", off["next_runs"])
	}
}
