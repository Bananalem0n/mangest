package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mangest/internal/tasks"
)

// taskVersion reads the task's newest version without the repository's
// lock, which a starting run holds.
func (x *approvalAPI) taskVersion(t *testing.T) int {
	t.Helper()
	return x.count(t, `SELECT coalesce(max(version), 0) FROM task_versions WHERE task_id = ?`, x.task)
}

// editTask makes the task's next version straight through the service, so
// it does not wait for the repository's pin as a PATCH would. It returns
// once the new version is in the database; the service call may still be
// waiting to read the task back.
func (x *approvalAPI) editTask(t *testing.T, summary string) {
	t.Helper()
	base := x.taskVersion(t)
	go func() {
		_, _ = x.srv.tasks.Edit(context.Background(), 1, x.task, tasks.Change{BaseVersion: base, Summary: &summary})
	}()
	deadline := time.Now().Add(10 * time.Second)
	for x.taskVersion(t) == base {
		if time.Now().After(deadline) {
			t.Fatal("the task edit did not commit")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Approve: a task edit committed after the claim and before the
// launch reads the task is task_changed; nothing starts and the request
// stays pending ("Approve", step 6).
func TestApprovePinsTheVersionAtLaunch(t *testing.T) {
	x := newApprovalAPI(t)
	appID := x.ask(t, "pinned")
	x.actAs(t, "admin")
	body := x.reviewedBody(t, appID)
	x.srv.beforeApprovedLaunch = func() { x.editTask(t, "edited after the claim") }
	x.actAs(t, "admin")
	e := x.refused(t, "POST", fmt.Sprintf("/api/projects/1/approvals/%d/approve", appID), body, http.StatusConflict, "task_changed")
	x.srv.beforeApprovedLaunch = nil
	if d, _ := e["details"].(obj); d == nil || id(d["version"]) != 2 {
		t.Errorf("details = %v, want version 2", e["details"])
	}
	if n := x.count(t, `SELECT count(*) FROM runs`); n != 0 {
		t.Errorf("%d runs started for a version no one approved", n)
	}
	if app := x.approval(t, appID); app["status"] != "pending" || app["run_id"] != nil {
		t.Errorf("request = %v %v, want pending with no run", app["status"], app["run_id"])
	}
}

// Schedules: two schedules due in one look; while the first (a
// dry run) starts, the second's task changes. The second must not start the
// new version: it is held with a pending request for version 2.
func TestScheduleBatchRereadsTheApproval(t *testing.T) {
	x := newApprovalAPI(t)
	x.actAs(t, "owner")
	other := x.want(t, "POST", "/api/projects/1/servers", `{"name": "this-machine-2", "connection": "local"}`, http.StatusCreated)
	// The first schedule runs where no second person is needed, so it is not
	// pinned to a version and starts whatever the edit (D11: a dry run in a
	// require_approval environment would be).
	lab := x.want(t, "POST", "/api/projects/1/environments", `{"name": "Lab"}`, http.StatusCreated)
	free := x.want(t, "POST", "/api/projects/1/servers", fmt.Sprintf(`{"name": "this-machine-3", "connection": "local", "environment_id": %d}`, id(lab["id"])), http.StatusCreated)
	dry := x.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", x.task),
		fmt.Sprintf(`{"name": "A dry", "cron_expr": "* * * * *", "server_ids": [%d], "values": {"message": "dry"}, "dry_run": true}`, id(free["id"])), http.StatusCreated)
	real := x.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", x.task),
		fmt.Sprintf(`{"name": "B real", "cron_expr": "* * * * *", "server_ids": [%d], "values": {"message": "real"}}`, id(other["id"])), http.StatusCreated)
	x.approveAs(t, "admin", id(real["approval"].(obj)["approval_id"]), http.StatusOK)

	now := time.Now().UTC().Truncate(time.Minute).Add(30 * time.Second)
	if _, err := x.db.DB().Exec(`UPDATE task_schedules SET next_run_at = ?`, now.Truncate(time.Minute).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	edited := false
	x.srv.afterSync = func() {
		if edited {
			return
		}
		edited = true
		x.editTask(t, "edited during the batch")
	}
	defer func() { x.srv.afterSync = nil }()
	x.sched.SetClock(func() time.Time { return now })
	defer x.sched.SetClock(time.Now)
	_ = x.sched.Tick(context.Background())

	x.actAs(t, "owner")
	// Owner ruling 4C: the second schedule runs the version approved,
	// never the one saved during the batch, which waits as a candidate.
	if n := x.count(t, `SELECT count(*) FROM runs WHERE dry_run = 0 AND task_version <> 1`); n != 0 {
		t.Errorf("%d real runs of the version saved during the batch, want none", n)
	}
	s := x.schedule(t, id(real["id"]))
	cand, _ := s["revision"].(obj)["candidate"].(obj)
	if a := s["approval"].(obj); a["status"] != "approved" || id(a["task_version"]) != 1 || cand == nil || id(cand["task_version"]) != 2 {
		t.Errorf("second schedule = %v, want approved for version 1 with a pending candidate for version 2", s)
	}
	if s["last_run_id"] != nil {
		x.waitRun(t, id(s["last_run_id"]))
	}
	if d := x.schedule(t, id(dry["id"])); d["last_run_id"] == nil {
		t.Errorf("the dry schedule did not start: %v", d)
	} else {
		x.waitRun(t, id(d["last_run_id"]))
	}
}

// The approver's connection drops while the run starts. After,
// the request is pending with no run, or approved with its run and its
// event; never approved with no run.
func TestApproveSurvivesADroppedConnection(t *testing.T) {
	x := newApprovalAPI(t)
	appID := x.ask(t, "dropped")
	x.actAs(t, "admin")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	x.srv.afterSync = cancel
	defer func() { x.srv.afterSync = nil }()
	req := httptest.NewRequest("POST", fmt.Sprintf("/api/projects/1/approvals/%d/approve", appID), strings.NewReader(`{}`)).WithContext(ctx)
	req.Host = "127.0.0.1"
	req.RemoteAddr = "127.0.0.1:50000"
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	x.srv.ServeHTTP(rec, req)

	app := x.approval(t, appID)
	switch {
	case app["status"] == "pending" && app["run_id"] == nil:
	case app["status"] == "approved" && app["run_id"] != nil:
		x.waitRun(t, id(app["run_id"]))
		if n := x.count(t, `SELECT count(*) FROM audit_events WHERE action = 'task.run_approved'`); n != 1 {
			t.Errorf("approved with a run but %d task.run_approved events", n)
		}
	default:
		t.Fatalf("after a dropped connection: status %v, run %v", app["status"], app["run_id"])
	}
}
