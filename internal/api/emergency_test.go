package api

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"mangest/internal/runs"
)

// The emergency stop (docs/api-emergency-stop.md): while project 1's emergency stop is set, no start path starts a run.

const stoppedMessage = "This project's emergency stop is on, so nothing was started. Ask an admin of the project to release it once it is safe."

func (x *approvalAPI) emergencyStop(t *testing.T) {
	t.Helper()
	if _, err := x.db.DB().Exec(`UPDATE projects SET emergency_stop_at='2026-12-19T01:02:03Z', emergency_stop_by=?, emergency_stop_revision=1 WHERE id=1`, x.people["admin"]); err != nil {
		t.Fatal(err)
	}
}

func wantStopped(t *testing.T, e obj, message string) obj {
	t.Helper()
	d, _ := e["details"].(obj)
	if e["message"] != message || d == nil || d["engaged_at"] != "2026-12-19T01:02:03Z" || d["engaged_by_name"] != "admin" {
		t.Errorf("project_stopped = %v, want %q with engaged_at and engaged_by_name", e, message)
	}
	return d
}

func TestEmergencyStopRefusesEveryStart(t *testing.T) {
	x := newApprovalAPI(t)
	appID := x.ask(t, "while stopped")
	schID, schApp := x.nightly(t)
	x.approveAs(t, "protected", schApp, http.StatusOK)
	x.emergencyStop(t)

	// An approval of kind run: refused, and the request stays pending.
	x.actAs(t, "admin")
	wantStopped(t, x.refused(t, "POST", x.approvePath(appID), x.reviewedBody(t, appID), http.StatusConflict, "project_stopped"), stoppedMessage)
	if a := x.approval(t, appID); a["status"] != "pending" {
		t.Errorf("approval after a stopped approve: %v, want pending", a["status"])
	}

	// A due schedule is skipped, not paused, and moves on.
	x.due(t, schID)
	s := x.schedule(t, schID)
	next, _ := time.Parse(time.RFC3339, fmt.Sprint(s["next_run_at"]))
	if s["last_skip_reason"] != "This start was skipped because the project's emergency stop was on." || s["enabled"] != true || !next.After(time.Now()) {
		t.Errorf("schedule after a stopped start = %v", s)
	}
	if n := x.count(t, `SELECT count(*) FROM audit_events WHERE action = 'task.schedule_skipped'`); n != 1 {
		t.Errorf("%d task.schedule_skipped events, want 1", n)
	}

	// The direct paths, on servers that need no approval.
	x.actAs(t, "owner")
	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"protected": false, "require_approval": false}`, http.StatusOK)
	wantStopped(t, x.refused(t, "POST", "/api/projects/1/runs", fmt.Sprintf(`{"repository_id": 1, "playbook": "playbooks/show-values.yml", "server_ids": [%d], "arguments": {"message": "x"}}`, x.server),
		http.StatusConflict, "project_stopped"), stoppedMessage)
	wantStopped(t, x.refused(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/runs", x.task), fmt.Sprintf(`{"values": {"message": "x"}, "server_ids": [%d]}`, x.server),
		http.StatusConflict, "project_stopped"), stoppedMessage)

	if n := x.count(t, `SELECT count(*) FROM runs`); n != 0 {
		t.Errorf("%d runs recorded while stopped, want none", n)
	}
}

// A stop set after the run was recorded and before its last guard ends it
// cancelled, with no Ansible, and the approve answers project_stopped, not
// approval_inputs_changed.
func TestEmergencyStopAtTheGuard(t *testing.T) {
	x := newApprovalAPI(t)
	appID := x.ask(t, "stopped at the guard")
	x.srv.beforeHandoff = func() {
		x.srv.beforeHandoff = nil
		x.emergencyStop(t)
	}
	x.actAs(t, "admin")
	d := wantStopped(t, x.refused(t, "POST", x.approvePath(appID), x.reviewedBody(t, appID), http.StatusConflict, "project_stopped"), runs.StoppedAtGuardMessage)
	var status, message string
	if err := x.db.DB().QueryRow(`SELECT status, message FROM runs WHERE id = ?`, id(d["run_id"])).Scan(&status, &message); err != nil {
		t.Fatal(err)
	}
	if status != "cancelled" || message != runs.StoppedAtGuardMessage {
		t.Errorf("run = %s %q, want cancelled by the stop", status, message)
	}
	if n := x.count(t, `SELECT count(*) FROM runs WHERE handed_at IS NOT NULL`); n != 0 {
		t.Errorf("a run went past the guard while stopped")
	}
	if n := x.count(t, `SELECT count(*) FROM run_evidence WHERE execution_json <> ''`); n != 0 {
		t.Errorf("a run reached Ansible while stopped")
	}
	if a := x.approval(t, appID); a["status"] != "pending" {
		t.Errorf("approval after the guard refused: %v, want pending", a["status"])
	}
}

// An unbound run caught at the last guard (internal/runs proves the run
// ends cancelled) answers project_stopped with its run_id.
func TestEmergencyStopAtTheGuardAnswer(t *testing.T) {
	s := &Server{log: slog.New(slog.DiscardHandler)}
	err := errors.Join(&runs.RefusedError{Message: runs.StoppedAtGuardMessage, Cancel: true},
		&runs.StoppedError{EngagedAt: "2026-12-19T01:02:03Z", EngagedByName: "admin", Recorded: true})
	var ae *apiError
	if !errors.As(s.startError(runs.Run{ID: 7}, err), &ae) || ae.status != http.StatusConflict || ae.code != "project_stopped" ||
		ae.message != runs.StoppedAtGuardMessage || ae.details["run_id"] != int64(7) || ae.details["engaged_by_name"] != "admin" {
		t.Errorf("answer = %+v", ae)
	}
}
