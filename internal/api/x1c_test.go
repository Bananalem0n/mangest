package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"mangest/internal/repos/repotest"
	"mangest/internal/store"
	"mangest/internal/webhooks"
)

// Rulings D6 to D10 (docs/api-slice-7.md), proved over the API.

// D6: the owner makes a schedule and an operator approves it. An
// admin edits the task; the next start is held, and the request it makes is
// the admin's, so the admin cannot approve it.
func TestX1cD6EditorCannotApproveTheHeldSchedule(t *testing.T) {
	x := newApprovalAPI(t)
	x.actAs(t, "owner")
	sch := x.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", x.task),
		fmt.Sprintf(`{"name": "Nightly", "cron_expr": "@daily", "server_ids": [%d], "values": {"message": "night"}}`, x.server), http.StatusCreated)
	schID := id(sch["id"])
	x.approveAs(t, "protected", id(sch["approval"].(obj)["approval_id"]), http.StatusOK)

	x.actAs(t, "admin")
	x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/tasks/%d", x.task), `{"base_version": 1, "playbook": "playbooks/show-greeting.yml"}`, http.StatusOK)
	x.due(t, schID)
	// Owner ruling 4C: the approved version keeps running; the edit never
	// runs until approved.
	if n := x.count(t, `SELECT count(*) FROM runs WHERE task_version <> 1 OR playbook <> 'playbooks/show-values.yml'`); n != 0 {
		t.Fatalf("%d runs of the edit no one approved", n)
	}
	candID, _ := x.pendingOf(t, schID)
	x.actAs(t, "admin")
	a := obj{"approval_id": float64(candID)}
	app := x.approval(t, id(a["approval_id"]))
	if id(app["requested_by"]) != x.people["admin"] || app["requester_name"] != "admin" {
		t.Errorf("held schedule's request asked by %v (%v), want the admin who edited the task (D6)", app["requested_by"], app["requester_name"])
	}
	e := x.refused(t, "POST", fmt.Sprintf("/api/projects/1/approvals/%d/approve", id(a["approval_id"])), `{}`, http.StatusConflict, "self_approval_forbidden")
	if msg := fmt.Sprint(e["message"]); !strings.Contains(msg, "saved the task version") {
		t.Errorf("message = %q, want it to say the request is the editor's because they saved the version", msg)
	}

	// The person it runs as, who did not edit, may approve the edit.
	x.approveAs(t, "owner", id(a["approval_id"]), http.StatusOK)
}

// D6: when nothing was edited (the environment started to require approval)
// the request is the person the schedule runs as.
func TestX1cD6NothingEditedAsksTheRunAsPerson(t *testing.T) {
	x := newApprovalAPI(t)
	x.actAs(t, "owner")
	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"require_approval": false}`, http.StatusOK)
	sch := x.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", x.task),
		fmt.Sprintf(`{"name": "Nightly", "cron_expr": "@daily", "server_ids": [%d], "values": {"message": "night"}}`, x.server), http.StatusCreated)
	x.actAs(t, "admin")
	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"require_approval": true}`, http.StatusOK)
	x.due(t, id(sch["id"]))
	a := x.schedule(t, id(sch["id"]))["approval"].(obj)
	if a["status"] != "pending" || a["approval_id"] == nil {
		t.Fatalf("approval = %v, want pending", a)
	}
	if app := x.approval(t, id(a["approval_id"])); id(app["requested_by"]) != store.AdminUserID {
		t.Errorf("request asked by %v, want the person the schedule runs as", app["requested_by"])
	}
}

// D7: an admin sets changes_servers false and runs the task on the
// require_approval server: a request, not a run.
func TestX1cD7ChangesServersFalseStillNeedsApproval(t *testing.T) {
	x := newApprovalAPI(t)
	x.actAs(t, "admin")
	x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/tasks/%d", x.task), `{"base_version": 1, "changes_servers": false}`, http.StatusOK)
	body := fmt.Sprintf(`{"values": {"message": "said safe"}, "server_ids": [%d], "confirm_protected": true}`, x.server)
	e := x.refused(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/runs", x.task), body, http.StatusConflict, "approval_required")
	if d, _ := e["details"].(obj); d == nil || d["approval_id"] == nil {
		t.Errorf("details = %v, want a request", e["details"])
	}
	// Without confirm_protected it is asked for first, as for any run that
	// needs approval.
	x.refused(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/runs", x.task),
		fmt.Sprintf(`{"values": {"message": "said safe"}, "server_ids": [%d]}`, x.server), http.StatusUnprocessableEntity, "confirmation_needed")
	if n := x.count(t, `SELECT count(*) FROM runs`); n != 0 {
		t.Errorf("%d runs started, want none", n)
	}

	// A schedule of the task needs approval too.
	sch := x.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", x.task),
		fmt.Sprintf(`{"name": "Nightly", "cron_expr": "@daily", "server_ids": [%d], "values": {"message": "night"}}`, x.server), http.StatusCreated)
	if a := sch["approval"].(obj); a["status"] != "pending" || sch["next_run_at"] != nil {
		t.Errorf("schedule of a changes_servers false task = %v, want approval pending", sch)
	}
}

// D7: the same through a task file pushed with changes_servers
// false and synced by an operator.
func TestX1cD7TaskFileChangesServersFalseStillNeedsApproval(t *testing.T) {
	x := newApprovalAPI(t)
	x.actAs(t, "owner")
	x.want(t, "PATCH", "/api/projects/1/repositories/1", `{"task_files": true}`, http.StatusOK)
	commitTo(t, x.pack, map[string]string{".mangest/tasks/said-safe.yml": "name: Said safe\nplaybook: playbooks/show-values.yml\nchanges_servers: false\nfields:\n  - variable: message\n    label: Message\n    kind: text\n"})
	x.actAs(t, "requester")
	x.want(t, "POST", "/api/projects/1/repositories/1/sync", `{}`, http.StatusOK)
	task := x.taskID(t, "said-safe")
	if n := x.count(t, `SELECT changes_servers FROM tasks WHERE id = ?`, task); n != 0 {
		t.Fatalf("the file task has changes_servers %d, want 0", n)
	}
	x.refused(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/runs", task),
		fmt.Sprintf(`{"values": {"message": "pushed"}, "server_ids": [%d], "confirm_protected": true}`, x.server), http.StatusConflict, "approval_required")
	if n := x.count(t, `SELECT count(*) FROM runs`); n != 0 {
		t.Errorf("%d runs started, want none", n)
	}
}

// D9: the approval carries the commit mangest had when it was asked for.
func TestX1cD9ApprovalCarriesTheCommit(t *testing.T) {
	x := newApprovalAPI(t)
	head, err := repotest.Run(x.pack, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	app := x.approval(t, x.ask(t, "which commit"))
	if app["commit"] != strings.TrimSpace(head) {
		t.Errorf("commit = %v, want %s", app["commit"], strings.TrimSpace(head))
	}
	x.actAs(t, "owner")
	sch := x.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", x.task),
		fmt.Sprintf(`{"name": "Nightly", "cron_expr": "@daily", "server_ids": [%d], "values": {"message": "night"}}`, x.server), http.StatusCreated)
	if app := x.approval(t, id(sch["approval"].(obj)["approval_id"])); app["commit"] != strings.TrimSpace(head) {
		t.Errorf("schedule request commit = %v, want %s", app["commit"], strings.TrimSpace(head))
	}
}

// receiver records each POST's event header and body.
type receiver struct {
	mu   sync.Mutex
	got  []obj
	srv  *httptest.Server
	seen chan struct{}
}

func newReceiver(t *testing.T) *receiver {
	r := &receiver{seen: make(chan struct{}, 16)}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		var body obj
		_ = json.Unmarshal(b, &body)
		body["header"] = req.Header.Get("X-Mangest-Event")
		r.mu.Lock()
		r.got = append(r.got, body)
		r.mu.Unlock()
		r.seen <- struct{}{}
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *receiver) next(t *testing.T) obj {
	t.Helper()
	select {
	case <-r.seen:
	case <-time.After(10 * time.Second):
		t.Fatal("no notice within 10 seconds")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.got[len(r.got)-1]
}

// D10: switching require_approval off, and a server leaving such an
// environment (moved or deleted), each send a notice to the webhooks with
// the event and a link only, and leave their event in the trail.
func TestX1cD10NoticesWhenTheRuleIsLoosened(t *testing.T) {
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
	// Only failed runs: a notice goes out whatever the result switches say.
	x.want(t, "POST", "/api/projects/1/webhooks", fmt.Sprintf(`{"name": "Ops", "url_credential_id": %d, "on_cancelled": false}`, id(cred["id"])), http.StatusCreated)
	link := "https://mangest.example.test/projects/1/history"

	x.actAs(t, "admin")
	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"require_approval": false}`, http.StatusOK)
	if got := rec.next(t); got["event"] != "approval.switched_off" || got["link"] != link || got["header"] != "approval.switched_off" || len(got) != 3 {
		t.Errorf("notice = %v, want the event and the link only", got)
	}
	if n := x.count(t, `SELECT count(*) FROM audit_events WHERE action = 'environment.updated' AND changes_json LIKE '%"require_approval":[true,false]%'`); n != 1 {
		t.Errorf("%d environment.updated events with require_approval [true, false], want 1", n)
	}
	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"require_approval": true}`, http.StatusOK)

	staging := x.want(t, "POST", "/api/projects/1/environments", `{"name": "Staging"}`, http.StatusCreated)
	x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/servers/%d", x.server), fmt.Sprintf(`{"environment_id": %d}`, id(staging["id"])), http.StatusOK)
	if got := rec.next(t); got["event"] != "approval.server_left" || got["link"] != link {
		t.Errorf("notice = %v, want approval.server_left", got)
	}
	spare := x.want(t, "POST", "/api/projects/1/servers", `{"name": "spare", "connection": "local", "environment_id": 1}`, http.StatusCreated)
	x.want(t, "DELETE", fmt.Sprintf("/api/projects/1/servers/%d", id(spare["id"])), "", http.StatusNoContent)
	if got := rec.next(t); got["event"] != "approval.server_left" {
		t.Errorf("notice = %v, want approval.server_left", got)
	}
	// A server moved into the environment, or the rule turned on, sends
	// nothing.
	x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/servers/%d", x.server), `{"environment_id": 1}`, http.StatusOK)
	select {
	case <-rec.seen:
		t.Errorf("a notice for a server moving in: %v", rec.got[len(rec.got)-1])
	case <-time.After(300 * time.Millisecond):
	}
}
