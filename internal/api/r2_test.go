package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"mangest/internal/schedules"
	"mangest/internal/webhooks"
)

// Rulings D11 and D12 (docs/api-slice-7.md), proved over the API: every way
// found around two-person approval stays closed.

// addPerson adds name to project 1 with role, and returns their id.
func (x *approvalAPI) addPerson(t *testing.T, name, role string, protected bool) int64 {
	t.Helper()
	db := x.db.DB()
	uid := addUser(t, db, name)
	giveRole(t, db, 1, uid, role)
	if _, err := db.Exec(`UPDATE project_members SET may_run_protected = ? WHERE project_id = 1 AND user_id = ?`, protected, uid); err != nil {
		t.Fatal(err)
	}
	x.people[name] = uid
	return uid
}

// editAs saves the task's next version as name.
func (x *approvalAPI) editAs(t *testing.T, name, summary string) {
	t.Helper()
	x.actAs(t, name)
	x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/tasks/%d", x.task),
		fmt.Sprintf(`{"base_version": %d, "summary": %q}`, x.taskVersion(t), summary), http.StatusOK)
}

// nightly makes, as the owner, a real-run schedule of the task, and returns
// its id and its request's.
func (x *approvalAPI) nightly(t *testing.T) (int64, int64) {
	t.Helper()
	x.actAs(t, "owner")
	sch := x.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", x.task),
		fmt.Sprintf(`{"name": "Nightly", "cron_expr": "@daily", "server_ids": [%d], "values": {"message": "night"}}`, x.server), http.StatusCreated)
	return id(sch["id"]), id(sch["approval"].(obj)["approval_id"])
}

// approvedNightly is nightly, approved by the operator who may run
// protected.
func (x *approvalAPI) approvedNightly(t *testing.T) int64 {
	t.Helper()
	schID, appID := x.nightly(t)
	x.actAs(t, "protected")
	x.want(t, "POST", fmt.Sprintf("/api/projects/1/approvals/%d/approve", appID), x.reviewedBody(t, appID), http.StatusOK)
	return schID
}

// reviewedBody opens the review of request appID as the person acting now,
// as the page does before approve (docs/api-execution.md, 8.2), and
// returns an approve body with its token and the unknown part accepted.
// When the review is refused, it is {}, so approve answers why.
func (x *approvalAPI) reviewedBody(t *testing.T, appID int64, note ...string) string {
	t.Helper()
	r := call(t, x.ts, "GET", fmt.Sprintf("/api/projects/1/approvals/%d/review", appID), "")
	if r.status != http.StatusOK {
		return `{}`
	}
	var rv struct {
		Token string `json:"review_token"`
	}
	if err := json.Unmarshal(r.body, &rv); err != nil {
		t.Fatal(err)
	}
	if len(note) > 0 {
		return fmt.Sprintf(`{"review_token": %q, "accept_unknown": true, "note": %q}`, rv.Token, note[0])
	}
	return fmt.Sprintf(`{"review_token": %q, "accept_unknown": true}`, rv.Token)
}

// pendingOf is the schedule's pending request: its id and who asked it.
func (x *approvalAPI) pendingOf(t *testing.T, schID int64) (int64, int64) {
	t.Helper()
	x.actAs(t, "owner")
	s := x.schedule(t, schID)
	a := s["approval"].(obj)
	// docs/api-execution.md, M7: a schedule with a revision in force shows
	// that approval; the request for newer content is its candidate.
	if a["status"] == "approved" {
		if c, _ := s["revision"].(obj)["candidate"].(obj); c != nil {
			a = c
		}
	}
	if a["status"] != "pending" || a["approval_id"] == nil {
		t.Fatalf("schedule approval = %v, want a pending request", a)
	}
	appID := id(a["approval_id"])
	return appID, id(x.approval(t, appID)["requested_by"])
}

func (x *approvalAPI) approveAs(t *testing.T, name string, appID int64, status int) obj {
	t.Helper()
	x.actAs(t, name)
	return x.want(t, "POST", fmt.Sprintf("/api/projects/1/approvals/%d/approve", appID), x.reviewedBody(t, appID), status)
}

func (x *approvalAPI) refuseApproval(t *testing.T, name string, appID int64) obj {
	t.Helper()
	x.actAs(t, name)
	return x.refused(t, "POST", fmt.Sprintf("/api/projects/1/approvals/%d/approve", appID), `{}`, http.StatusConflict, "self_approval_forbidden")
}

// D11: a custom dry run into a require_approval environment is refused,
// with no request made, and the message says to save it as a task.
func TestR2D11CustomDryRunIsRefused(t *testing.T) {
	x := newApprovalAPI(t)
	x.actAs(t, "requester")
	e := x.refused(t, "POST", "/api/projects/1/runs",
		fmt.Sprintf(`{"repository_id": 1, "playbook": "playbooks/show-values.yml", "server_ids": [%d], "arguments": {"message": "dry"}, "dry_run": true}`, x.server),
		http.StatusConflict, "approval_required")
	d, _ := e["details"].(obj)
	if d == nil || d["approval_id"] != nil || d["dry_run"] != true || jsonText(d["environments"]) != `["default"]` {
		t.Errorf("details = %v, want approval_id null, dry_run true and the environment", e["details"])
	}
	if _, ok := d["detail"]; ok {
		t.Errorf("details = %v, want no detail: no scan decides any more", d)
	}
	if msg := fmt.Sprint(e["message"]); !strings.Contains(msg, "task") || !strings.Contains(msg, "dry run") {
		t.Errorf("message = %q, want it to say a dry run needs approval too and to run it as a task", msg)
	}
	if n := x.count(t, `SELECT count(*) FROM runs`); n != 0 {
		t.Errorf("%d runs started, want none", n)
	}
	if n := x.count(t, `SELECT count(*) FROM run_approvals`); n != 0 {
		t.Errorf("%d requests made, want none", n)
	}
}

// D11: a task dry run into the environment makes a request, as a real run
// does, without confirm_protected; approving it runs it as a dry run.
func TestR2D11TaskDryRunAsks(t *testing.T) {
	x := newApprovalAPI(t)
	x.actAs(t, "requester")
	e := x.refused(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/runs", x.task),
		fmt.Sprintf(`{"values": {"message": "dry"}, "server_ids": [%d], "dry_run": true}`, x.server), http.StatusConflict, "approval_required")
	d, _ := e["details"].(obj)
	if d == nil || d["approval_id"] == nil || d["dry_run"] != true {
		t.Fatalf("details = %v, want a request for a dry run", e["details"])
	}
	if _, ok := d["detail"]; ok {
		t.Errorf("details = %v, want no detail", d)
	}
	app := x.approval(t, id(d["approval_id"]))
	if app["dry_run"] != true || app["status"] != "pending" || id(app["requested_by"]) != x.people["requester"] {
		t.Errorf("request = %v, want a pending dry-run request by the requester", app)
	}
	if n := x.count(t, `SELECT count(*) FROM runs`); n != 0 {
		t.Fatalf("%d runs started before approval", n)
	}
	out := x.approveAs(t, "admin", id(d["approval_id"]), http.StatusAccepted)
	run := x.waitRun(t, id(out["run"].(obj)["id"]))
	if run["dry_run"] != true || run["status"] != "succeeded" {
		t.Errorf("approved run = %v %v, want a dry run that succeeded", run["dry_run"], run["status"])
	}
}

// D11: a dry-run schedule is treated as a real one: approved when saved,
// and again on any edit.
func TestR2D11DryRunScheduleNeedsApproval(t *testing.T) {
	x := newApprovalAPI(t)
	x.actAs(t, "owner")
	sch := x.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", x.task),
		fmt.Sprintf(`{"name": "Dry", "cron_expr": "@daily", "server_ids": [%d], "values": {"message": "dry"}, "dry_run": true}`, x.server), http.StatusCreated)
	schID := id(sch["id"])
	a, _ := sch["approval"].(obj)
	if a == nil || a["status"] != "pending" || a["approval_id"] == nil || sch["next_run_at"] != nil {
		t.Fatalf("dry-run schedule = %v, want a pending request and no next start", sch)
	}
	if app := x.approval(t, id(a["approval_id"])); app["dry_run"] != true || app["kind"] != "schedule" {
		t.Errorf("request = %v, want a dry-run schedule request", app)
	}
	x.due(t, schID)
	if n := x.count(t, `SELECT count(*) FROM runs`); n != 0 {
		t.Fatalf("%d runs started while the dry-run schedule waited", n)
	}
	x.approveAs(t, "admin", id(a["approval_id"]), http.StatusOK)
	x.due(t, schID)
	s := x.schedule(t, schID)
	if s["last_run_id"] == nil {
		t.Fatalf("approved dry-run schedule did not start: %v", s)
	}
	x.waitRun(t, id(s["last_run_id"]))
	x.actAs(t, "owner")
	s = x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/schedules/%d", schID), `{"values": {"message": "dry, changed"}}`, http.StatusOK)
	if a := s["approval"].(obj); a["status"] != "pending" || id(a["approval_id"]) == id(sch["approval"].(obj)["approval_id"]) || s["next_run_at"] != nil {
		t.Errorf("edited dry-run schedule = %v, want a new pending request", s)
	}
}

// D12: the person who saved the version a request is for may
// not approve it, whoever asked, by any route.
func TestR2D12EditorCannotApproveTheirOwnVersion(t *testing.T) {
	t.Run("A, one editor", func(t *testing.T) {
		x := newApprovalAPI(t)
		schID := x.approvedNightly(t)
		x.editAs(t, "admin", "adi's edit")
		x.due(t, schID)
		appID, _ := x.pendingOf(t, schID)
		x.refuseApproval(t, "admin", appID)
		x.approveAs(t, "owner", appID, http.StatusOK)
	})
	t.Run("C, the maker re-saves the schedule after the edit", func(t *testing.T) {
		x := newApprovalAPI(t)
		schID := x.approvedNightly(t)
		x.editAs(t, "admin", "adi's edit")
		x.actAs(t, "owner")
		x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/schedules/%d", schID), `{"cron_expr": "0 3 * * *"}`, http.StatusOK)
		appID, asker := x.pendingOf(t, schID)
		if asker != x.people["owner"] {
			t.Fatalf("request asked by %d, want the owner who saved the schedule", asker)
		}
		x.refuseApproval(t, "admin", appID)
		x.approveAs(t, "protected", appID, http.StatusOK)
	})
	t.Run("D, an edit while the first request waits, then the maker re-saves", func(t *testing.T) {
		x := newApprovalAPI(t)
		schID, _ := x.nightly(t)
		x.editAs(t, "admin", "adi's edit")
		x.actAs(t, "owner")
		x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/schedules/%d", schID), `{"cron_expr": "0 3 * * *"}`, http.StatusOK)
		appID, _ := x.pendingOf(t, schID)
		x.refuseApproval(t, "admin", appID)
		x.approveAs(t, "protected", appID, http.StatusOK)
	})
	t.Run("E, a task run asked by an operator after the edit", func(t *testing.T) {
		x := newApprovalAPI(t)
		x.editAs(t, "admin", "adi's edit")
		appID := x.ask(t, "after adi's edit")
		x.actAs(t, "admin")
		if app := x.approval(t, appID); app["may_decide"] != false {
			t.Errorf("may_decide for the saver = %v, want false", app["may_decide"])
		}
		e := x.refuseApproval(t, "admin", appID)
		if msg := fmt.Sprint(e["message"]); !strings.Contains(msg, "someone else") || !strings.Contains(msg, "start the run themselves") {
			t.Errorf("message = %q, want it to say someone else approves, and the saver can start it", msg)
		}
		if n := x.count(t, `SELECT count(*) FROM runs`); n != 0 {
			t.Errorf("%d runs started, want none", n)
		}
		out := x.approveAs(t, "protected", appID, http.StatusAccepted)
		x.waitRun(t, id(out["run"].(obj)["id"]))
	})
	t.Run("B, two editors: the earlier may approve the later's version", func(t *testing.T) {
		x := newApprovalAPI(t)
		x.addPerson(t, "bayu", "admin", false)
		schID := x.approvedNightly(t)
		x.editAs(t, "admin", "adi's edit")
		x.editAs(t, "bayu", "bayu's typo fix")
		x.due(t, schID)
		appID, asker := x.pendingOf(t, schID)
		if asker != x.people["bayu"] {
			t.Fatalf("request asked by %d, want bayu, who saved the version", asker)
		}
		x.approveAs(t, "admin", appID, http.StatusOK)
	})
	t.Run("F, the maker edits last: the first editor may approve", func(t *testing.T) {
		x := newApprovalAPI(t)
		schID := x.approvedNightly(t)
		x.editAs(t, "admin", "adi's edit")
		x.editAs(t, "owner", "the owner's edit")
		x.due(t, schID)
		appID, _ := x.pendingOf(t, schID)
		x.refuseApproval(t, "owner", appID)
		x.approveAs(t, "admin", appID, http.StatusOK)
	})
}

// D12: a task-file version is saved by the operator whose
// sync read it, so they cannot approve the request it causes. The trail
// still names mangest as the actor of the file's events.
func TestR2D12TaskFileVersionIsTheSyncers(t *testing.T) {
	x := newApprovalAPI(t)
	x.actAs(t, "owner")
	x.want(t, "PATCH", "/api/projects/1/repositories/1", `{"task_files": true}`, http.StatusOK)
	filed := "name: Filed\nplaybook: playbooks/show-values.yml\nchanges_servers: true\nfields:\n  - variable: message\n    label: Message\n    kind: text\n"
	commitTo(t, x.pack, map[string]string{".mangest/tasks/filed.yml": filed})
	x.want(t, "POST", "/api/projects/1/repositories/1/sync", `{}`, http.StatusOK)
	task := x.taskID(t, "filed")
	if n := x.count(t, `SELECT count(*) FROM task_versions WHERE task_id = ? AND version = 1 AND saved_by = ?`, task, x.people["owner"]); n != 1 {
		t.Errorf("version 1 of the file task is not saved by the owner whose sync read it")
	}
	sch := x.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", task),
		fmt.Sprintf(`{"name": "Filed nightly", "cron_expr": "@daily", "server_ids": [%d], "values": {"message": "night"}}`, x.server), http.StatusCreated)
	schID := id(sch["id"])
	x.approveAs(t, "protected", id(sch["approval"].(obj)["approval_id"]), http.StatusOK)

	commitTo(t, x.pack, map[string]string{".mangest/tasks/filed.yml": strings.Replace(filed, "show-values", "show-greeting", 1)})
	x.actAs(t, "requester")
	x.want(t, "POST", "/api/projects/1/repositories/1/sync", `{}`, http.StatusOK)
	if n := x.count(t, `SELECT count(*) FROM task_versions WHERE task_id = ? AND version = 2 AND saved_by = ?`, task, x.people["requester"]); n != 1 {
		t.Errorf("version 2 is not saved by the requester whose sync read it")
	}
	if n := x.count(t, `SELECT count(*) FROM tasks WHERE id = ? AND updated_by = ?`, task, x.people["requester"]); n != 1 {
		t.Errorf("the task's updated_by is not the requester")
	}
	if n := x.count(t, `SELECT count(*) FROM audit_events WHERE action = 'task.updated' AND subject_id = ? AND actor_user_id IS NULL AND actor_name = 'mangest'`, task); n != 1 {
		t.Errorf("the file's task.updated is not mangest's: %d events", n)
	}
	x.due(t, schID)
	appID, _ := x.pendingOf(t, schID)
	x.refuseApproval(t, "requester", appID)
	x.approveAs(t, "protected", appID, http.StatusOK)
}

// D12: a team of two who may approve (one admin, one operator with
// may_run_protected) is never left with a request nobody may approve when
// the person who saved the version starts the run, or saves the schedule.
func TestR2D12TwoPersonTeam(t *testing.T) {
	x := newApprovalAPI(t)
	x.editAs(t, "admin", "the admin's edit")
	x.actAs(t, "admin")
	e := x.refused(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/runs", x.task),
		fmt.Sprintf(`{"values": {"message": "mine"}, "server_ids": [%d], "confirm_protected": true}`, x.server), http.StatusConflict, "approval_required")
	appID := id(e["details"].(obj)["approval_id"])
	x.refuseApproval(t, "admin", appID)
	out := x.approveAs(t, "protected", appID, http.StatusAccepted)
	run := x.waitRun(t, id(out["run"].(obj)["id"]))
	if id(run["started_by_user_id"]) != x.people["admin"] {
		t.Errorf("run started by %v, want the admin who asked", run["started_by_user_id"])
	}

	x.actAs(t, "admin")
	sch := x.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", x.task),
		fmt.Sprintf(`{"name": "Mine", "cron_expr": "@daily", "server_ids": [%d], "values": {"message": "mine"}}`, x.server), http.StatusCreated)
	x.approveAs(t, "protected", id(sch["approval"].(obj)["approval_id"]), http.StatusOK)
}

// A schedule whose pending request goes stale because the task got a
// new version is not left stuck: the stale request is withdrawn and a new
// one is made at once, asked by the person who saved the new version.
func TestR2F7StaleRequestIsReplaced(t *testing.T) {
	x := newApprovalAPI(t)
	schID, first := x.nightly(t)
	x.editAs(t, "admin", "adi's edit")
	x.actAs(t, "owner")
	s := x.schedule(t, schID)
	a := s["approval"].(obj)
	if a["status"] != "pending" || id(a["approval_id"]) == first || id(a["task_version"]) != 2 || s["next_run_at"] != nil {
		t.Fatalf("schedule after the task changed = %v, want a new pending request for version 2", s)
	}
	if app := x.approval(t, first); app["status"] != "cancelled" {
		t.Errorf("stale request = %v, want cancelled", app["status"])
	}
	if app := x.approval(t, id(a["approval_id"])); id(app["requested_by"]) != x.people["admin"] {
		t.Errorf("new request asked by %v, want the admin who saved the version", app["requested_by"])
	}
	x.approveAs(t, "protected", id(a["approval_id"]), http.StatusOK)
	if s := x.schedule(t, schID); s["next_run_at"] == nil {
		t.Errorf("approved schedule = %v, want a next start", s)
	}
}

// A start that finds its schedule paused, between the look that found
// it due and the start, records no skip.
func TestR2F10PausedMeanwhileRecordsNothing(t *testing.T) {
	x := newApprovalAPI(t)
	schID := x.approvedNightly(t)
	x.sched.SetRunner(func(ctx context.Context, sch schedules.Schedule) (int64, error) {
		if _, err := x.db.DB().Exec(`UPDATE task_schedules SET enabled = 0 WHERE id = ?`, sch.ID); err != nil {
			return 0, err
		}
		return x.srv.ExecuteScheduledRun(ctx, sch)
	})
	x.due(t, schID)
	s := x.schedule(t, schID)
	if s["last_skip_at"] != nil || s["last_skip_reason"] != "" || s["last_run_at"] != nil || s["last_error"] != "" {
		t.Errorf("schedule = %v, want nothing recorded for a start that found it paused", s)
	}
	if n := x.count(t, `SELECT count(*) FROM audit_events WHERE action = 'task.schedule_skipped'`); n != 0 {
		t.Errorf("%d task.schedule_skipped events, want none", n)
	}
	if n := x.count(t, `SELECT count(*) FROM runs`); n != 0 {
		t.Errorf("%d runs started, want none", n)
	}
}

// A server that leaves the inventory of a require_approval environment
// through a sync sends approval.server_left: a person's sync, and the sync
// a run makes itself.
func TestR2F6ServerLeavingTheInventoryByASyncSendsANotice(t *testing.T) {
	x := newApprovalAPI(t)
	whs := webhooks.New(x.db.DB(), webhooks.Config{Credentials: x.creds, PublicURL: "https://mangest.example.test", AllowLoopback: true,
		LookupIP: func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
		}, RetryDelays: []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}})
	t.Cleanup(func() { _ = whs.Shutdown(context.Background()) })
	x.srv.webhooks = whs
	rec := newReceiver(t)
	x.actAs(t, "owner")
	cred := x.want(t, "POST", "/api/projects/1/credentials", fmt.Sprintf(`{"name": "hook", "kind": "secret", "value": %q}`, rec.srv.URL+"/hook"), http.StatusCreated)
	x.want(t, "POST", "/api/projects/1/webhooks", fmt.Sprintf(`{"name": "Ops", "url_credential_id": %d}`, id(cred["id"])), http.StatusCreated)

	lab := "[web]\nweb-1\nweb-2\nweb-3\n\n[all:vars]\nansible_connection=local\n"
	commitTo(t, x.pack, map[string]string{"inventories/lab.ini": lab})
	x.want(t, "POST", "/api/projects/1/repositories/1/sync", `{}`, http.StatusOK)
	x.want(t, "POST", "/api/projects/1/inventory-sources", `{"repository_id": 1, "path": "inventories/lab.ini", "environment_id": 1}`, http.StatusCreated)
	quiet := func(what string) {
		t.Helper()
		select {
		case <-rec.seen:
			t.Errorf("a notice %s: %v", what, rec.got[len(rec.got)-1])
		case <-time.After(300 * time.Millisecond):
		}
	}
	quiet("for following a file")

	// An operator's sync drops web-3 from the file.
	commitTo(t, x.pack, map[string]string{"inventories/lab.ini": strings.Replace(lab, "web-3\n", "", 1)})
	x.actAs(t, "requester")
	x.want(t, "POST", "/api/projects/1/repositories/1/sync", `{}`, http.StatusOK)
	if got := rec.next(t); got["event"] != "approval.server_left" || got["link"] != "https://mangest.example.test/projects/1/history" {
		t.Errorf("notice = %v, want approval.server_left", got)
	}
	x.want(t, "POST", "/api/projects/1/repositories/1/sync", `{}`, http.StatusOK)
	quiet("for a sync that changed nothing")

	// A run's own sync drops web-2: the run itself is refused (D11), but the
	// file was read again.
	commitTo(t, x.pack, map[string]string{"inventories/lab.ini": strings.Replace(lab, "web-2\nweb-3\n", "", 1)})
	web1 := x.count(t, `SELECT id FROM servers WHERE name = 'web-1' AND in_inventory = 1`)
	x.refused(t, "POST", "/api/projects/1/runs",
		fmt.Sprintf(`{"repository_id": 1, "playbook": "playbooks/show-values.yml", "server_ids": [%d], "arguments": {"message": "x"}, "dry_run": true}`, web1),
		http.StatusConflict, "approval_required")
	if got := rec.next(t); got["event"] != "approval.server_left" {
		t.Errorf("notice = %v, want approval.server_left", got)
	}
	if n := x.count(t, `SELECT count(*) FROM servers WHERE name IN ('web-2', 'web-3') AND in_inventory = 0`); n != 2 {
		t.Errorf("%d of web-2 and web-3 out of the inventory, want 2", n)
	}
}
