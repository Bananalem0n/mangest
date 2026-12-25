package api

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mangest/internal/access"
	"mangest/internal/approvals"
	"mangest/internal/schedules"
)

// docs/api-execution.md, section 23: the person who
// changed a server, login, credential or host key a protected schedule runs
// with, since its last independent approval, cannot independently approve
// the fresh request that change causes. The asker of that request is still
// the person it runs as (D6); the changer is a separate conflict.

// heldFresh lets schedule schID start once, expects it held with
// inputs_changed, and returns its fresh request.
func (x *approvalAPI) heldFresh(t *testing.T, schID int64) int64 {
	t.Helper()
	runs := x.count(t, `SELECT count(*) FROM runs`)
	x.due(t, schID)
	x.waitAll(t)
	if n := x.count(t, `SELECT count(*) FROM runs`); n != runs {
		t.Fatalf("%d runs after the change, want %d", n, runs)
	}
	x.actAs(t, "owner")
	s := x.schedule(t, schID)
	if s["hold_reason"] != "inputs_changed" || s["approval"].(obj)["approval_id"] == nil {
		t.Fatalf("schedule = %v, want held with inputs_changed and a fresh request", s)
	}
	appID := id(s["approval"].(obj)["approval_id"])
	app := x.approval(t, appID)
	if app["status"] != "pending" {
		t.Fatalf("fresh request = %v, want pending", app)
	}
	if asker := id(app["requested_by"]); asker != x.people["owner"] {
		t.Errorf("the fresh request is asked by %d, want the person it runs as (D6), %d", asker, x.people["owner"])
	}
	return appID
}

// nightlyOn is nightly on server srv alone.
func (x *approvalAPI) nightlyOn(t *testing.T, srv int64) (int64, int64) {
	t.Helper()
	x.actAs(t, "owner")
	sch := x.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", x.task),
		fmt.Sprintf(`{"name": "Nightly", "cron_expr": "@daily", "server_ids": [%d], "values": {"message": "night"}}`, srv), http.StatusCreated)
	return id(sch["id"]), id(sch["approval"].(obj)["approval_id"])
}

// mayApprove is what may_decide and the review's decision say for who.
func (x *approvalAPI) mayApprove(t *testing.T, who string, appID int64) bool {
	t.Helper()
	x.actAs(t, who)
	listed := x.approval(t, appID)["may_decide"] == true
	reviewed := x.review(t, who, appID)["decision"].(obj)["may_approve"] == true
	if listed != reviewed {
		t.Errorf("%s: may_decide %v but the review's may_approve %v", who, listed, reviewed)
	}
	return listed
}

func (x *approvalAPI) eligibleFor(t *testing.T, appID int64) any {
	t.Helper()
	x.actAs(t, "owner")
	return x.approval(t, appID)["eligible_approvers"]
}

// refuseChanger: who opens the review and approves; the answer is
// changed_target_forbidden and the request stays pending.
func (x *approvalAPI) refuseChanger(t *testing.T, who string, appID int64) {
	t.Helper()
	x.actAs(t, who)
	e := x.refused(t, "POST", x.approvePath(appID), x.reviewedBody(t, appID), http.StatusConflict, "changed_target_forbidden")
	if msg, _ := e["message"].(string); !strings.Contains(msg, "someone else has to approve it") {
		t.Errorf("message = %q", msg)
	}
	x.actAs(t, "owner")
	if a := x.approval(t, appID); a["status"] != "pending" {
		t.Errorf("request after the refusal = %v, want pending", a["status"])
	}
}

// targetChanges lists the record, for a failure's message.
func (x *approvalAPI) targetChanges(t *testing.T) string {
	t.Helper()
	var rows string
	if err := x.db.DB().QueryRow(`SELECT COALESCE(group_concat(id || ' ' || COALESCE(changed_by, '-') || ' ' || via || ' ' || action || ' ' ||
		subject_type || ' ' || subject_id, '; '), '') FROM target_changes`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

// restart starts mangest again over the same data: every service that
// decides is new, so nothing is remembered but what the database holds.
func (x *approvalAPI) restart(t *testing.T) {
	t.Helper()
	cfg := x.cfg
	x.sched = schedules.New(x.db.DB())
	x.apps = approvals.New(x.db.DB())
	cfg.Schedules, cfg.Approvals = x.sched, x.apps
	x.srv = New(cfg)
	x.ts = httptest.NewServer(x.srv)
	t.Cleanup(x.ts.Close)
}

// Each writer path: the change holds the schedule, the fresh request is the
// owner's, the admin who made the change cannot approve it (approve,
// may_decide, the review's decision and the eligible count agree), and an
// unrelated person who may approve still can.
func TestChangerCannotApproveTheirOwnRetargeting(t *testing.T) {
	for _, c := range []struct {
		name string
		// setup makes the schedule, as the owner, and returns it with its
		// first request and the admin's change.
		setup func(t *testing.T, x *approvalAPI) (int64, int64, func())
		// subject is the target_changes row the change records.
		subject string
	}{
		{"server edited", func(t *testing.T, x *approvalAPI) (int64, int64, func()) {
			schID, first := x.nightly(t)
			return schID, first, func() {
				x.actAs(t, "admin")
				x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/servers/%d", x.server), `{"groups": ["moved"]}`, http.StatusOK)
			}
		}, "server"},
		{"credential value replaced", func(t *testing.T, x *approvalAPI) (int64, int64, func()) {
			x.actAs(t, "owner")
			cred := x.want(t, "POST", "/api/projects/1/credentials", `{"name": "api-token", "kind": "secret", "value": "first-v4lue-q1"}`, http.StatusCreated)
			task := x.want(t, "POST", "/api/projects/1/tasks", `{"repository_id": 1, "playbook": "playbooks/show-values.yml", "name": "Secret task",
				"changes_servers": true, "fields": [{"variable": "message", "label": "Message", "kind": "text", "required": true},
				{"variable": "api_token", "label": "API token", "kind": "credential", "credential_kind": "secret", "required": true}]}`, http.StatusCreated)
			sch := x.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", id(task["id"])),
				fmt.Sprintf(`{"name": "Secret nightly", "cron_expr": "@daily", "server_ids": [%d], "values": {"message": "m", "api_token": %d}}`,
					x.server, id(cred["id"])), http.StatusCreated)
			return id(sch["id"]), id(sch["approval"].(obj)["approval_id"]), func() {
				x.actAs(t, "admin")
				x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/credentials/%d", id(cred["id"])), `{"value": "second-v4lue-q2"}`, http.StatusOK)
			}
		}, "credential"},
		{"host key confirmed again", func(t *testing.T, x *approvalAPI) (int64, int64, func()) {
			b64, fp := madeUpHostKey("first")
			b64b, fpb := madeUpHostKey("second")
			change := standInKeyscan(t, "x ssh-ed25519 "+b64)
			x.actAs(t, "owner")
			srv := x.sshServer(t, "web-ssh", "192.0.2.10", 22, 1)
			x.confirm(t, srv, fp)
			schID, first := x.nightlyOn(t, srv)
			return schID, first, func() {
				change("x ssh-ed25519 " + b64b)
				x.actAs(t, "admin")
				x.confirm(t, srv, fpb)
			}
		}, "server"},
		// The login of a followed file's servers is the file's setting: the
		// change is the followed file's, which the binding names.
		{"followed file's settings changed", func(t *testing.T, x *approvalAPI) (int64, int64, func()) {
			_, invID, web1, _ := x.otherInventory(t, "[web]\nweb-1\n\n[all:vars]\nansible_connection=local\n")
			source := x.count(t, `SELECT id FROM inventory_sources WHERE repository_id = ?`, invID)
			schID, first := x.nightlyOn(t, web1)
			return schID, first, func() {
				x.actAs(t, "admin")
				x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/inventory-sources/%d", source), `{"ssh_user": "someone-else"}`, http.StatusOK)
			}
		}, "inventory_source"},
		{"inventory file synced by a person", func(t *testing.T, x *approvalAPI) (int64, int64, func()) {
			invRepo, invID, web1, _ := x.otherInventory(t, "[web]\nweb-1\n\n[all:vars]\nansible_connection=local\n")
			schID, first := x.nightlyOn(t, web1)
			return schID, first, func() {
				commitTo(t, invRepo, map[string]string{"inventories/lab.ini": "[web]\nweb-1\n\n[edge]\nweb-1\n\n[all:vars]\nansible_connection=local\n"})
				x.actAs(t, "admin")
				x.want(t, "POST", fmt.Sprintf("/api/projects/1/repositories/%d/sync", invID), `{}`, http.StatusOK)
			}
		}, "server"},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newApprovalAPI(t)
			schID, first, change := c.setup(t, x)
			if got := x.eligibleFor(t, first); got != float64(3) {
				t.Fatalf("eligible_approvers before the change = %v, want 3 (requester, protected, admin)", got)
			}
			x.approveAs(t, "protected", first, http.StatusOK)
			change()
			fresh := x.heldFresh(t, schID)

			if x.mayApprove(t, "admin", fresh) {
				t.Errorf("the admin who made the change may approve the fresh request")
			}
			if got := x.eligibleFor(t, fresh); got != float64(2) {
				t.Errorf("eligible_approvers = %v, want 2: the changer is left out", got)
			}
			x.refuseChanger(t, "admin", fresh)
			if !x.mayApprove(t, "requester", fresh) {
				t.Errorf("an unrelated person who may approve cannot")
			}
			out := x.approveAs(t, "protected", fresh, http.StatusOK)
			if a := out["approval"].(obj); a["independent"] != true || id(a["decided_by"]) != x.people["protected"] {
				t.Errorf("approval = %v, want an independent approval by protected", a)
			}

			// The record: the changer, by id and name, for a subject of the
			// binding; never a value.
			if n := x.count(t, `SELECT count(*) FROM target_changes WHERE changed_by = ? AND changed_by_name = 'admin' AND subject_type = ?`,
				x.people["admin"], c.subject); n == 0 {
				t.Errorf("no target change recorded for the admin on a %s", c.subject)
			}
			var rows string
			if err := x.db.DB().QueryRow(`SELECT COALESCE(group_concat(project_id || at || COALESCE(changed_by, '') || changed_by_name || action || subject_type || subject_id || via, '|'), '')
				FROM target_changes`).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(rows, "v4lue") {
				t.Errorf("target_changes holds a credential value: %s", rows)
			}
		})
	}
}

// The writes mangest makes for a person (a followed file read again after
// their sync, its settings given to its servers) keep mangest as the actor
// in the trail; the person is recorded only as the cause.
func TestChangerAuditAttributionIsKept(t *testing.T) {
	x := newApprovalAPI(t)
	invRepo, invID, web1, _ := x.otherInventory(t, "[web]\nweb-1\n\n[all:vars]\nansible_connection=local\n")
	commitTo(t, invRepo, map[string]string{"inventories/lab.ini": "[web]\nweb-1\n\n[edge]\nweb-1\n\n[all:vars]\nansible_connection=local\n"})
	x.actAs(t, "admin")
	x.want(t, "POST", fmt.Sprintf("/api/projects/1/repositories/%d/sync", invID), `{}`, http.StatusOK)
	if n := x.count(t, `SELECT count(*) FROM audit_events WHERE action = 'server.updated' AND subject_id = ? AND actor_user_id IS NULL AND actor_name = 'mangest'`, web1); n != 1 {
		t.Errorf("%d server.updated events by mangest for web-1, want 1: the trail's actor changed", n)
	}
	if n := x.count(t, `SELECT count(*) FROM audit_events WHERE action = 'server.updated' AND subject_id = ? AND actor_user_id = ?`, web1, x.people["admin"]); n != 0 {
		t.Errorf("the trail names the admin as the actor of mangest's write")
	}
	if n := x.count(t, `SELECT count(*) FROM target_changes WHERE subject_type = 'server' AND subject_id = ? AND changed_by = ? AND via = 'mangest'`,
		web1, x.people["admin"]); n != 1 {
		t.Errorf("%d target changes caused by the admin through mangest, want 1: %s", n, x.targetChanges(t))
	}
}

// Scope: a change to a server the request does not run on, or one made
// before the schedule's last independent approval, is no conflict.
func TestChangerScopeIsTheBindingAndTheWindow(t *testing.T) {
	x := newApprovalAPI(t)
	x.addPerson(t, "admin2", "admin", false)
	x.actAs(t, "admin")
	x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/servers/%d", x.server), `{"groups": ["before"]}`, http.StatusOK)
	schID, first := x.nightly(t)
	x.approveAs(t, "protected", first, http.StatusOK)
	x.actAs(t, "admin")
	spare := x.want(t, "POST", "/api/projects/1/servers", `{"name": "spare", "connection": "local"}`, http.StatusCreated)
	x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/servers/%d", id(spare["id"])), `{"groups": ["spare"]}`, http.StatusOK)
	x.actAs(t, "admin2")
	x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/servers/%d", x.server), `{"groups": ["after"]}`, http.StatusOK)
	fresh := x.heldFresh(t, schID)

	x.refuseChanger(t, "admin2", fresh)
	if !x.mayApprove(t, "admin", fresh) {
		t.Fatalf("the admin whose changes were reviewed already, or are elsewhere, may not approve")
	}
	x.approveAs(t, "admin", fresh, http.StatusOK)
}

// The window is per subject (review follow-up): a server that joins the
// schedule later brings its changes since the schedule's first request,
// though the last independent approval came after them, for it did not run
// on that server. A change before the schedule's first request still
// retargets nothing.
func TestChangerSubjectJoinsBindingLater(t *testing.T) {
	x := newApprovalAPI(t)
	x.addPerson(t, "admin2", "admin", false)
	x.actAs(t, "admin2")
	spare := id(x.want(t, "POST", "/api/projects/1/servers", `{"name": "spare", "connection": "local"}`, http.StatusCreated)["id"])
	x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/servers/%d", spare), `{"groups": ["early"]}`, http.StatusOK)
	schID, first := x.nightly(t)
	x.actAs(t, "admin")
	x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/servers/%d", spare), `{"groups": ["spare"]}`, http.StatusOK)
	x.approveAs(t, "protected", first, http.StatusOK)

	x.actAs(t, "owner")
	s := x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/schedules/%d", schID), fmt.Sprintf(`{"server_ids": [%d, %d]}`, x.server, spare), http.StatusOK)
	fresh := id(s["approval"].(obj)["approval_id"])
	if fresh == first {
		t.Fatal("adding a server made no fresh request")
	}
	if x.mayApprove(t, "admin", fresh) {
		t.Errorf("the admin who changed spare before it joined may approve: %s", x.targetChanges(t))
	}
	x.refuseChanger(t, "admin", fresh)
	if !x.mayApprove(t, "admin2", fresh) {
		t.Errorf("admin2, who changed spare only before the schedule existed, may not approve")
	}
	x.approveAs(t, "protected", fresh, http.StatusOK)
}

// A conflict is not washed out by a new request: not by the request
// expiring, another admin's request-review, an edit of the schedule, a
// restart, or trying again. Once an unrelated person approved, the next
// window starts after it.
func TestChangerConflictOutlivesNewRequestsAndRestarts(t *testing.T) {
	x := newApprovalAPI(t)
	x.addPerson(t, "admin2", "admin", false)
	schID, first := x.nightly(t)
	x.approveAs(t, "protected", first, http.StatusOK)
	x.actAs(t, "admin")
	x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/servers/%d", x.server), `{"groups": ["one"]}`, http.StatusOK)
	x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/servers/%d", x.server), `{"uses_sudo": true}`, http.StatusOK)
	fresh := x.heldFresh(t, schID)
	x.refuseChanger(t, "admin", fresh)

	// It expires; another admin asks again, later.
	if _, err := x.db.DB().Exec(`UPDATE run_approvals SET created_at = '2026-01-01T00:00:00Z', expires_at = '2026-01-02T00:00:00Z' WHERE id = ?`, fresh); err != nil {
		t.Fatal(err)
	}
	x.actAs(t, "admin2")
	s := x.want(t, "POST", fmt.Sprintf("/api/projects/1/schedules/%d/request-review", schID), `{}`, http.StatusOK)
	again := id(s["approval"].(obj)["approval_id"])
	if again == fresh {
		t.Fatal("request-review made no fresh request")
	}
	if n := x.count(t, `SELECT count(*) FROM audit_events WHERE action = 'task.run_approval_requested' AND actor_name = 'mangest' AND changes_json LIKE ?`,
		fmt.Sprintf(`%%"approval_id":[null,%d]%%`, again)); n != 1 {
		t.Errorf("the fresh request's event is not mangest's, as before")
	}
	x.refuseChanger(t, "admin", again)
	if !x.mayApprove(t, "admin2", again) {
		t.Errorf("asking for a review made admin2 a changer")
	}

	// Restarted: decided from the database alone.
	x.restart(t)
	x.refuseChanger(t, "admin", again)
	x.refuseChanger(t, "admin", again)

	// The owner edits the schedule: another fresh request, same window.
	x.actAs(t, "owner")
	s = x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/schedules/%d", schID), `{"values": {"message": "edited"}}`, http.StatusOK)
	edited := id(s["approval"].(obj)["approval_id"])
	if edited == again {
		t.Fatal("the edit made no fresh request")
	}
	x.refuseChanger(t, "admin", edited)
	x.approveAs(t, "protected", edited, http.StatusOK)

	// The next hold, caused by admin2: admin's changes were reviewed.
	x.actAs(t, "admin2")
	x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/servers/%d", x.server), `{"groups": ["two"]}`, http.StatusOK)
	next := x.heldFresh(t, schID)
	x.refuseChanger(t, "admin2", next)
	if !x.mayApprove(t, "admin", next) {
		t.Errorf("admin is still left out after an independent approval reviewed their changes")
	}
}

// Several changers are all left out. With nobody left who may approve, the
// count and the queue say so, and nothing loosens the rule.
func TestChangerSeveralAndNobodyLeft(t *testing.T) {
	x := newApprovalAPI(t)
	x.addPerson(t, "admin2", "admin", false)
	schID, first := x.nightly(t)
	x.approveAs(t, "protected", first, http.StatusOK)
	x.actAs(t, "admin")
	x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/servers/%d", x.server), `{"groups": ["one"]}`, http.StatusOK)
	x.actAs(t, "admin2")
	x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/servers/%d", x.server), `{"uses_sudo": true}`, http.StatusOK)
	fresh := x.heldFresh(t, schID)
	x.refuseChanger(t, "admin", fresh)
	x.refuseChanger(t, "admin2", fresh)
	if got := x.eligibleFor(t, fresh); got != float64(2) {
		t.Errorf("eligible_approvers = %v, want 2 (requester and protected)", got)
	}

	for _, who := range []string{"requester", "protected"} {
		if _, err := x.db.DB().Exec(`UPDATE project_members SET may_run_protected = 0 WHERE user_id = ?`, x.people[who]); err != nil {
			t.Fatal(err)
		}
	}
	if got := x.eligibleFor(t, fresh); got != float64(0) {
		t.Errorf("eligible_approvers = %v, want 0", got)
	}
	x.actAs(t, "owner")
	found := false
	for _, it := range x.want(t, "GET", "/api/projects/1/review-queue", "", http.StatusOK)["items"].([]any) {
		item := it.(obj)
		if item["approval_id"] != nil && id(item["approval_id"]) == fresh {
			found = true
			if item["eligible_approvers"] != float64(0) || !strings.Contains(item["message"].(string), "Nobody who may approve it is left") {
				t.Errorf("queue item = %v, want nobody left", item)
			}
		}
	}
	if !found {
		t.Errorf("the fresh request is not in the queue")
	}
	x.refuseChanger(t, "admin", fresh)
	x.actAs(t, "owner")
	x.refused(t, "POST", x.approvePath(fresh), x.reviewedBody(t, fresh), http.StatusConflict, "self_approval_forbidden")
	if env := x.want(t, "GET", "/api/projects/1/environments", "", http.StatusOK)["environments"].([]any)[0].(obj); env["require_approval"] != true || env["review_by"] != "second_person" {
		t.Errorf("environment = %v: the rule was loosened", env)
	}
	if _, err := x.db.DB().Exec(`UPDATE project_members SET may_run_protected = 1 WHERE user_id = ?`, x.people["protected"]); err != nil {
		t.Fatal(err)
	}
	x.approveAs(t, "protected", fresh, http.StatusOK)
}

// The race: a person opens the review while not a changer, then changes a
// target and puts it back (the binding is the same, so the token stays
// good). Approve is refused, by the API and by the claim's own transaction.
func TestChangerRefusedAtTheClaim(t *testing.T) {
	x := newApprovalAPI(t)
	x.addPerson(t, "admin2", "admin", false)
	schID, first := x.nightly(t)
	x.approveAs(t, "protected", first, http.StatusOK)
	x.actAs(t, "admin2")
	x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/servers/%d", x.server), `{"groups": ["moved"]}`, http.StatusOK)
	fresh := x.heldFresh(t, schID)
	tok := x.review(t, "admin", fresh)["review_token"].(string)
	if !x.mayApprove(t, "admin", fresh) {
		t.Fatal("admin may not approve before any change of theirs")
	}
	x.actAs(t, "admin")
	x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/servers/%d", x.server), `{"groups": ["away"]}`, http.StatusOK)
	x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/servers/%d", x.server), `{"groups": ["moved"]}`, http.StatusOK)
	x.refused(t, "POST", x.approvePath(fresh), approveBody(tok, true), http.StatusConflict, "changed_target_forbidden")

	// The claim, called as the route calls it, with a review it accepts.
	ctx := context.Background()
	tok = x.review(t, "admin", fresh)["review_token"].(string)
	person, err := x.srv.access.Person(ctx, x.people["admin"])
	if err != nil {
		t.Fatal(err)
	}
	app, err := x.apps.Get(ctx, 1, fresh)
	if err != nil {
		t.Fatal(err)
	}
	impact, err := x.srv.impactKey(ctx, scope{project: 1, person: person, role: access.Admin}, app)
	if err != nil {
		t.Fatal(err)
	}
	_, err = x.apps.ClaimApprove(ctx, 1, fresh, person.ID, person.DisplayName, "", approvals.Review{Token: tok, AcceptUnknown: true, ImpactKey: impact},
		func(ctx context.Context, tx *sql.Tx, app approvals.Approval) error {
			return x.sched.ApprovedIn(ctx, tx, 1, schID, app)
		})
	ae, _ := approvalError(err).(*apiError)
	if err == nil || ae == nil || ae.code != "changed_target_forbidden" {
		t.Errorf("the claim answered %v, want changed_target_forbidden", err)
	}
	x.actAs(t, "owner")
	if a := x.approval(t, fresh); a["status"] != "pending" {
		t.Errorf("request = %v, want pending", a["status"])
	}
}

// Self-review stays apart: where the host allows it and every environment
// says self, a changer may approve, as a self-review (independent false),
// never as a second person. With the host's lock on, they may not at all.
func TestChangerAndSelfReview(t *testing.T) {
	x := newApprovalAPI(t)
	schID, first := x.nightly(t)
	x.approveAs(t, "protected", first, http.StatusOK)
	x.actAs(t, "admin")
	x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/servers/%d", x.server), `{"groups": ["moved"]}`, http.StatusOK)
	fresh := x.heldFresh(t, schID)

	x.apps.AllowSelfReview(true) // mangest --allow-self-review
	x.actAs(t, "owner")
	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"review_by": "self"}`, http.StatusOK)
	if !x.mayApprove(t, "admin", fresh) {
		t.Fatal("a changer may not self-review where self-review is allowed")
	}
	if x.review(t, "admin", fresh)["decision"].(obj)["self_review"] != true {
		t.Errorf("the review does not say the changer's approval is a self-review")
	}
	x.apps.AllowSelfReview(false) // the host's lock, the default
	x.refuseChanger(t, "admin", fresh)

	x.apps.AllowSelfReview(true)
	out := x.approveAs(t, "admin", fresh, http.StatusOK)
	if a := out["approval"].(obj); a["independent"] != false {
		t.Errorf("approval = %v, want a self-review, not independent", a)
	}
	if n := x.count(t, `SELECT count(*) FROM audit_events WHERE action = 'task.run_approved' AND actor_user_id = ? AND changes_json LIKE '%"independent":[null,false]%'`,
		x.people["admin"]); n != 1 {
		t.Errorf("task.run_approved does not record the self-review")
	}
	// The self-review does not start a new window: once the environment
	// needs a second person, the changer is still left out.
	x.actAs(t, "owner")
	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"review_by": "second_person"}`, http.StatusOK)
	x.due(t, schID)
	x.waitAll(t)
	if s := x.schedule(t, schID); s["hold_reason"] != "independent_review_required" {
		t.Fatalf("schedule = %v, want held for an independent review", s)
	}
	x.actAs(t, "admin")
	s := x.want(t, "POST", fmt.Sprintf("/api/projects/1/schedules/%d/request-review", schID), `{}`, http.StatusOK)
	next := id(s["approval"].(obj)["approval_id"])
	x.refuseChanger(t, "admin", next)
	x.approveAs(t, "protected", next, http.StatusOK)
}
