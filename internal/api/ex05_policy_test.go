package api

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Stage S2 and the rest of S1 (docs/api-execution.md): the review
// token approve needs, revocation, the environment's while_review_pending,
// promotion with a verified fallback and the outcome table of section 13,
// self-review apart from a second person's approval, and the count of
// people who could approve.

// review opens the review of request appID as name.
func (x *approvalAPI) review(t *testing.T, name string, appID int64) obj {
	t.Helper()
	x.actAs(t, name)
	return x.want(t, "GET", fmt.Sprintf("/api/projects/1/approvals/%d/review", appID), "", http.StatusOK)
}

// approveBody is the body of an approve with token.
func approveBody(token string, acceptUnknown bool) string {
	return fmt.Sprintf(`{"review_token": %q, "accept_unknown": %t}`, token, acceptUnknown)
}

func (x *approvalAPI) approvePath(appID int64) string {
	return fmt.Sprintf("/api/projects/1/approvals/%d/approve", appID)
}

// candidateOf is the schedule's pending candidate's id.
func (x *approvalAPI) candidateOf(t *testing.T, schID int64) int64 {
	t.Helper()
	x.actAs(t, "owner")
	cand, _ := x.schedule(t, schID)["revision"].(obj)["candidate"].(obj)
	if cand == nil {
		t.Fatalf("schedule %d has no candidate: %v", schID, x.schedule(t, schID))
	}
	return id(cand["approval_id"])
}

// lastRun is the schedule's last run id, 0 for none.
func (x *approvalAPI) lastRun(t *testing.T, schID int64) int64 {
	t.Helper()
	x.actAs(t, "owner")
	if v := x.schedule(t, schID)["last_run_id"]; v != nil {
		return id(v)
	}
	return 0
}

// pushPlaybook commits playbook as the task's playbook and syncs it.
func (x *approvalAPI) pushPlaybook(t *testing.T, playbook string) string {
	t.Helper()
	commitTo(t, x.pack, map[string]string{"playbooks/show-values.yml": playbook})
	x.actAs(t, "owner")
	x.want(t, "POST", "/api/projects/1/repositories/1/sync", `{}`, http.StatusOK)
	return x.commitOf(t)
}

// verifiedAtA approves a nightly schedule at the fixture's commit A and runs
// it once, so A is verified. It returns the schedule and A.
func (x *approvalAPI) verifiedAtA(t *testing.T) (int64, string) {
	t.Helper()
	commitA := x.commitOf(t)
	schID, appID := x.nightly(t)
	x.approveAs(t, "protected", appID, http.StatusOK)
	x.due(t, schID)
	if run := x.waitRun(t, x.lastRun(t, schID)); run["status"] != "succeeded" {
		t.Fatalf("first run = %v", run)
	}
	x.waitAll(t)
	if v := x.schedule(t, schID)["revision"].(obj)["in_force"].(obj)["verified"]; v != true {
		t.Fatalf("in force after a succeeded run: verified = %v, want true", v)
	}
	return schID, commitA
}

// promoted makes B with playbook the schedule's revision in force by a
// second person's approval of its candidate, after one start of A.
func (x *approvalAPI) promoted(t *testing.T, schID int64, playbook string) string {
	t.Helper()
	commitB := x.pushPlaybook(t, playbook)
	x.due(t, schID)
	x.waitAll(t)
	cand := x.candidateOf(t, schID)
	tok := x.review(t, "protected", cand)["review_token"].(string)
	x.want(t, "POST", x.approvePath(cand), approveBody(tok, true), http.StatusOK)
	return commitB
}

// S1, M8: approve needs a review token from the approver's own review. A
// missing one decides nothing; another person's is stale. Who may open a
// review is who may see the request's servers.
func TestReviewTokenGuardsApprove(t *testing.T) {
	x := newApprovalAPI(t)
	appID := x.ask(t, "token")
	x.actAs(t, "admin")
	e := x.refused(t, "POST", x.approvePath(appID), `{}`, http.StatusUnprocessableEntity, "validation_error")
	if e["details"].(obj)["field"] != "review_token" {
		t.Errorf("details = %v, want field review_token", e["details"])
	}
	if a := x.approval(t, appID); a["status"] != "pending" {
		t.Errorf("after an approve with no token: %v, want pending", a["status"])
	}
	if n := x.count(t, `SELECT count(*) FROM runs`); n != 0 {
		t.Fatalf("%d runs after an approve with no token", n)
	}
	for _, who := range []string{"viewer", "operator"} {
		x.actAs(t, who)
		x.refused(t, "GET", fmt.Sprintf("/api/projects/1/approvals/%d/review", appID), "", http.StatusForbidden, "forbidden")
	}
	asker := x.review(t, "requester", appID)
	rv := x.review(t, "admin", appID)
	tok, _ := rv["review_token"].(string)
	if !strings.HasPrefix(tok, "r_") || tok == asker["review_token"] {
		t.Errorf("review_token = %q, want a fresh r_ token", tok)
	}
	body := jsonText(rv)
	for _, bad := range []string{"binding_key", "binding_json", "digest", "ssh_key_path", "/k/"} {
		if strings.Contains(body, bad) {
			t.Errorf("the review shows %q: %s", bad, body)
		}
	}
	for _, hex := range regexp.MustCompile(`[0-9a-f]{64}`).FindAllString(body, -1) {
		t.Errorf("the review shows a 64-character hex string %s", hex)
	}
	if rv["baseline"] != nil || len(rv["unknown"].([]any)) != 0 || !strings.Contains(rv["not_evaluated"].(string), "did not run Ansible") {
		t.Errorf("review = %v, want no baseline, no unknown, and the not-evaluated sentence", rv)
	}
	targets, _ := rv["targets"].([]any)
	if len(targets) != 1 || targets[0].(obj)["name"] != "this-machine" {
		t.Errorf("targets = %v, want this-machine", rv["targets"])
	}
	// Another person's token is stale; the answer carries a fresh one.
	x.actAs(t, "admin")
	e = x.refused(t, "POST", x.approvePath(appID), approveBody(asker["review_token"].(string), false), http.StatusConflict, "review_stale")
	fresh, _ := e["details"].(obj)["review_token"].(string)
	if !strings.HasPrefix(fresh, "r_") {
		t.Fatalf("review_stale details = %v, want a fresh token", e["details"])
	}
	out := x.want(t, "POST", x.approvePath(appID), approveBody(fresh, false), http.StatusAccepted)
	if run := x.waitRun(t, id(out["run"].(obj)["id"])); run["status"] != "succeeded" {
		t.Errorf("run = %v", run)
	}
	// A used token is gone with its decision.
	if n := x.count(t, `SELECT count(*) FROM approval_reviews WHERE approval_id = ?`, appID); n != 0 {
		t.Errorf("%d review tokens kept after the decision", n)
	}
}

// M8: a sync that changes nothing bound keeps a review fresh; a bound change
// and an expired token make it stale, and nothing is decided.
func TestReviewStaleOnlyForBoundChanges(t *testing.T) {
	x := newApprovalAPI(t)
	appID := x.ask(t, "unrelated sync")
	tok := x.review(t, "admin", appID)["review_token"].(string)
	commitTo(t, x.pack, map[string]string{"NOTES.md": "nothing bound"})
	x.actAs(t, "owner")
	x.want(t, "POST", "/api/projects/1/repositories/1/sync", `{}`, http.StatusOK)
	x.actAs(t, "admin")
	out := x.want(t, "POST", x.approvePath(appID), approveBody(tok, false), http.StatusAccepted)
	x.waitRun(t, id(out["run"].(obj)["id"]))

	appID = x.ask(t, "bound change")
	tok = x.review(t, "admin", appID)["review_token"].(string)
	x.actAs(t, "owner")
	x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/servers/%d", x.server), `{"uses_sudo": true}`, http.StatusOK)
	x.actAs(t, "admin")
	x.refused(t, "POST", x.approvePath(appID), approveBody(tok, false), http.StatusConflict, "review_stale")
	if a := x.approval(t, appID); a["status"] != "pending" {
		t.Errorf("after a stale review: %v, want pending", a["status"])
	}
	// Reviewed again, the change is the request's own drift.
	tok = x.review(t, "admin", appID)["review_token"].(string)
	if x.review(t, "admin", appID)["actual"].(obj)["binding_matches_candidate"] != false {
		t.Errorf("the review does not say the live servers differ from the request")
	}
	x.actAs(t, "admin")
	x.refused(t, "POST", x.approvePath(appID), approveBody(tok, false), http.StatusConflict, "approval_inputs_changed")

	x.actAs(t, "owner")
	x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/servers/%d", x.server), `{"uses_sudo": false}`, http.StatusOK)
	tok = x.review(t, "admin", appID)["review_token"].(string)
	if _, err := x.db.DB().Exec(`UPDATE approval_reviews SET expires_at = '2026-01-01T00:00:00Z'`); err != nil {
		t.Fatal(err)
	}
	x.actAs(t, "admin")
	x.refused(t, "POST", x.approvePath(appID), approveBody(tok, false), http.StatusConflict, "review_stale")
	if n := x.count(t, `SELECT count(*) FROM runs`); n != 1 {
		t.Errorf("%d runs, want only the first approval's", n)
	}
}

// A candidate is reviewed beside the approved revision in force. Stage S1
// required accept_unknown for every candidate, since nothing was compared;
// stage S3 compares the files, so a plain playbook change has nothing
// unknown (a real unknown is TestImpactUnknownMustBeAccepted). A baseline
// that moved since the review makes it stale.
func TestCandidateReviewNeedsAcceptUnknown(t *testing.T) {
	x := newApprovalAPI(t)
	schID, appID := x.nightly(t)
	x.approveAs(t, "protected", appID, http.StatusOK)
	x.pushB(t)
	x.due(t, schID)
	x.waitAll(t)
	cand := x.candidateOf(t, schID)
	rv := x.review(t, "protected", cand)
	if b, _ := rv["baseline"].(obj); b == nil || id(b["approval_id"]) != appID {
		t.Errorf("baseline = %v, want the approval in force %d", rv["baseline"], appID)
	}
	if u := rv["unknown"].([]any); len(u) != 0 || rv["comparison"].(obj)["compared"] != true {
		t.Errorf("unknown = %v, comparison = %v, want compared with nothing unknown", u, rv["comparison"])
	}
	x.actAs(t, "protected")
	if _, err := x.db.DB().Exec(`UPDATE task_schedules SET in_force_approval_id = NULL WHERE id = ?`, schID); err != nil {
		t.Fatal(err)
	}
	x.refused(t, "POST", x.approvePath(cand), approveBody(rv["review_token"].(string), true), http.StatusConflict, "review_stale")
	if _, err := x.db.DB().Exec(`UPDATE task_schedules SET in_force_approval_id = ? WHERE id = ?`, appID, schID); err != nil {
		t.Fatal(err)
	}
	tok := x.review(t, "protected", cand)["review_token"].(string)
	x.actAs(t, "protected")
	x.want(t, "POST", x.approvePath(cand), approveBody(tok, false), http.StatusOK)
}

// S2, 8.3: an admin revokes an approved request. A pending one is rejected,
// not revoked. The schedule running it holds; nothing runs under it again,
// and it can never be approved again.
func TestRevoke(t *testing.T) {
	x := newApprovalAPI(t)
	pending := x.ask(t, "still pending")
	x.actAs(t, "admin")
	x.refused(t, "POST", fmt.Sprintf("/api/projects/1/approvals/%d/revoke", pending), `{"note": "no"}`, http.StatusConflict, "approval_not_pending")

	commitA := x.commitOf(t)
	schID, appID := x.nightly(t)
	x.approveAs(t, "protected", appID, http.StatusOK)
	path := fmt.Sprintf("/api/projects/1/approvals/%d/revoke", appID)
	x.actAs(t, "protected")
	x.refused(t, "POST", path, `{"note": "x"}`, http.StatusForbidden, "forbidden")
	x.actAs(t, "admin")
	x.refused(t, "POST", path, `{}`, http.StatusUnprocessableEntity, "validation_error")
	x.refused(t, "POST", path, `{"note": "   "}`, http.StatusUnprocessableEntity, "validation_error")
	out := x.want(t, "POST", path, `{"note": "wrong servers"}`, http.StatusOK)
	a := out["approval"].(obj)
	if a["status"] != "revoked" || id(a["revoked_by"]) != x.people["admin"] || a["revoke_note"] != "wrong servers" || len(out["started_runs"].([]any)) != 0 {
		t.Errorf("revoke = %v", out)
	}
	s := x.schedule(t, schID)
	if s["hold_reason"] != "revoked" || s["approval"].(obj)["status"] != "held" || s["revision"].(obj)["in_force"] != nil || s["next_run_at"] != nil {
		t.Errorf("schedule = %v, want held for the revocation", s)
	}
	x.due(t, schID)
	if n := x.count(t, `SELECT count(*) FROM runs`); n != 0 {
		t.Errorf("%d runs after the revocation", n)
	}
	x.actAs(t, "admin")
	x.refused(t, "POST", path, `{"note": "again"}`, http.StatusConflict, "approval_not_pending")
	tok := x.review(t, "admin", appID)["review_token"].(string)
	x.actAs(t, "admin")
	e := x.refused(t, "POST", x.approvePath(appID), approveBody(tok, true), http.StatusConflict, "approval_not_pending")
	if e["details"].(obj)["status"] != "revoked" {
		t.Errorf("details = %v, want status revoked", e["details"])
	}
	if list := x.want(t, "GET", "/api/projects/1/approvals?status=revoked", "", http.StatusOK)["approvals"].([]any); len(list) != 1 {
		t.Errorf("revoked list = %v", list)
	}
	if n := x.count(t, `SELECT count(*) FROM audit_events WHERE action = 'task.run_approval_revoked' AND actor_user_id = ?`, x.people["admin"]); n != 1 {
		t.Errorf("%d revoke events, want 1", n)
	}
	if n := x.count(t, `SELECT count(*) FROM revision_snapshots WHERE commit_hash = ? AND state = 'ready'`, commitA); n != 1 {
		// The pending one-off request still holds A.
		t.Errorf("A's snapshot: %d ready, want the pending request's 1", n)
	}
	// A fresh review starts it again.
	s = x.want(t, "POST", fmt.Sprintf("/api/projects/1/schedules/%d/request-review", schID), `{}`, http.StatusOK)
	x.approveAs(t, "protected", id(s["approval"].(obj)["approval_id"]), http.StatusOK)
	x.due(t, schID)
	x.waitAll(t)
	if n := x.count(t, `SELECT count(*) FROM runs WHERE handed_at IS NOT NULL`); n != 1 {
		t.Errorf("%d runs after the fresh approval, want 1", n)
	}
}

// M9: a revocation that commits before the last guard stops the start; a
// run already handed is listed, not killed.
func TestRevokeAtTheGuardAndAfter(t *testing.T) {
	x := newApprovalAPI(t)
	schID, appID := x.nightly(t)
	x.approveAs(t, "protected", appID, http.StatusOK)
	x.srv.beforeHandoff = func() {
		x.srv.beforeHandoff = nil
		x.actAs(t, "admin")
		x.want(t, "POST", fmt.Sprintf("/api/projects/1/approvals/%d/revoke", appID), `{"note": "stop it"}`, http.StatusOK)
	}
	x.due(t, schID)
	x.waitAll(t)
	var status, message string
	if err := x.db.DB().QueryRow(`SELECT status, message FROM runs`).Scan(&status, &message); err != nil {
		t.Fatal(err)
	}
	if status != "cancelled" || message != handoffRefusedMessage {
		t.Errorf("run = %s %q, want cancelled by the guard", status, message)
	}
	if n := x.count(t, `SELECT count(*) FROM runs WHERE handed_at IS NOT NULL`); n != 0 {
		t.Errorf("a run went past the guard after the revocation")
	}

	// After the guard: the run is handed; a revocation lists it and leaves it.
	y := newApprovalAPI(t)
	oneOff := y.ask(t, "handed")
	out := y.approveAs(t, "admin", oneOff, http.StatusAccepted)
	runID := id(out["run"].(obj)["id"])
	y.waitRun(t, runID)
	// The run is shown as still running, as one Ansible has not finished.
	if _, err := y.db.DB().Exec(`UPDATE runs SET status = 'running' WHERE id = ?`, runID); err != nil {
		t.Fatal(err)
	}
	y.actAs(t, "admin")
	rv := y.want(t, "POST", fmt.Sprintf("/api/projects/1/approvals/%d/revoke", oneOff), `{"note": "late"}`, http.StatusOK)
	started, _ := rv["started_runs"].([]any)
	if len(started) != 1 || id(started[0].(obj)["run_id"]) != runID || started[0].(obj)["status"] != "running" {
		t.Errorf("started_runs = %v, want run %d running", rv["started_runs"], runID)
	}
	if n := y.count(t, `SELECT count(*) FROM runs WHERE id = ? AND status = 'running'`, runID); n != 1 {
		t.Errorf("the revocation changed the handed run")
	}
	if _, err := y.db.DB().Exec(`UPDATE runs SET status = 'succeeded' WHERE id = ?`, runID); err != nil {
		t.Fatal(err)
	}
}

// Stage S2: while_review_pending is per environment, needs
// require_approval, and suspend skips a start while newer content waits.
// Moving back to continue revives nothing.
func TestSuspendWhileReviewPending(t *testing.T) {
	x := newApprovalAPI(t)
	x.actAs(t, "owner")
	lab := x.want(t, "POST", "/api/projects/1/environments", `{"name": "Lab"}`, http.StatusCreated)
	x.refused(t, "PATCH", fmt.Sprintf("/api/projects/1/environments/%d", id(lab["id"])), `{"while_review_pending": "suspend"}`,
		http.StatusUnprocessableEntity, "validation_error")
	x.refused(t, "PATCH", "/api/projects/1/environments/1", `{"while_review_pending": "later"}`, http.StatusUnprocessableEntity, "validation_error")
	env := x.want(t, "PATCH", "/api/projects/1/environments/1", `{"while_review_pending": "suspend"}`, http.StatusOK)
	if env["while_review_pending"] != "suspend" || env["review_by"] != "second_person" {
		t.Errorf("environment = %v", env)
	}
	commitA := x.commitOf(t)
	schID, appID := x.nightly(t)
	x.approveAs(t, "protected", appID, http.StatusOK)
	x.due(t, schID)
	x.waitAll(t)
	if n := x.count(t, `SELECT count(*) FROM runs WHERE commit_hash = ?`, commitA); n != 1 {
		t.Fatalf("%d runs of A with nothing newer, want 1", n)
	}
	x.pushB(t)
	x.due(t, schID)
	x.waitAll(t)
	if n := x.count(t, `SELECT count(*) FROM runs`); n != 1 {
		t.Errorf("%d runs while newer content waits under suspend, want still 1", n)
	}
	s := x.schedule(t, schID)
	if s["hold_reason"] != "" || s["next_run_at"] == nil || !strings.Contains(fmt.Sprint(s["last_skip_reason"]), "newer content") {
		t.Errorf("schedule = %v, want skipped for newer content, not held", s)
	}
	x.candidateOf(t, schID)
	// Back to continue: a policy change, so the approval in force no longer
	// matches; nothing is revived, A does not run.
	x.actAs(t, "owner")
	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"while_review_pending": "continue"}`, http.StatusOK)
	x.due(t, schID)
	x.waitAll(t)
	if n := x.count(t, `SELECT count(*) FROM runs`); n != 1 {
		t.Errorf("%d runs after moving back to continue, want still 1", n)
	}
	if got := x.schedule(t, schID)["hold_reason"]; got != "inputs_changed" {
		t.Errorf("hold_reason = %v, want inputs_changed", got)
	}
}

// A promoted candidate keeps the verified revision as its
// fallback. A candidate that failed before Ansible was handed anything is
// followed, at the next occurrence and not at once, by one start of the
// fallback; when that succeeds the fallback is in force again.
func TestFallbackAfterACleanCandidateFailure(t *testing.T) {
	x := newApprovalAPI(t)
	schID, commitA := x.verifiedAtA(t)
	commitB := x.promoted(t, schID, markedPlaybook)
	rev := x.schedule(t, schID)["revision"].(obj)
	if in := rev["in_force"].(obj); in["commit"] != commitB || in["verified"] != false {
		t.Errorf("in force = %v, want B unverified", in)
	}
	if fb, _ := rev["fallback"].(obj); fb == nil || fb["commit"] != commitA {
		t.Fatalf("fallback = %v, want A", rev["fallback"])
	}
	// B's copy is damaged: its start fails before Ansible is handed anything.
	var token string
	if err := x.db.DB().QueryRow(`SELECT token FROM revision_snapshots WHERE commit_hash = ? AND state = 'ready'`, commitB).Scan(&token); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(x.data, "revisions", token, "files", "EXTRA.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := x.count(t, `SELECT count(*) FROM runs`)
	x.due(t, schID)
	x.waitAll(t)
	if n := x.count(t, `SELECT count(*) FROM runs WHERE commit_hash = ? AND handed_at IS NULL AND status = 'failed'`, commitB); n != 1 {
		t.Fatalf("%d unhanded failed runs of B, want 1", n)
	}
	if n := x.count(t, `SELECT count(*) FROM runs`); n != before+1 {
		t.Errorf("%d runs, want only B's failed start: the fallback waits for the next occurrence", n)
	}
	s := x.schedule(t, schID)
	rev = s["revision"].(obj)
	if in := rev["in_force"].(obj); in["commit"] != commitA || rev["running_fallback"] != true || s["hold_reason"] != "" || s["next_run_at"] == nil {
		t.Errorf("schedule = %v, want A in force for one fallback start", s)
	}
	if !strings.Contains(fmt.Sprint(rev["note"]), "does not undo") {
		t.Errorf("revision note = %v, want the no-rollback sentence", rev["note"])
	}
	if n := x.count(t, `SELECT count(*) FROM audit_events WHERE action = 'task.schedule_fell_back'`); n != 1 {
		t.Errorf("%d fell-back events, want 1", n)
	}
	x.due(t, schID)
	fallbackRun := x.lastRun(t, schID)
	if run := x.waitRun(t, fallbackRun); run["status"] != "succeeded" {
		t.Fatalf("fallback run = %v", run)
	}
	x.waitAll(t)
	if n := x.count(t, `SELECT count(*) FROM runs WHERE id = ? AND revision_role = 'fallback' AND commit_hash = ?`, fallbackRun, commitA); n != 1 {
		t.Errorf("the fallback run is not recorded as A's fallback")
	}
	s = x.schedule(t, schID)
	rev = s["revision"].(obj)
	if in := rev["in_force"].(obj); in["commit"] != commitA || in["verified"] != true || rev["running_fallback"] != false || rev["fallback"] != nil {
		t.Errorf("after the fallback succeeded: %v, want A in force, verified", rev)
	}
}

// A promoted candidate's first success verifies it and releases the
// fallback; its folder goes.
func TestPromotedCandidateVerifiedReleasesTheFallback(t *testing.T) {
	x := newApprovalAPI(t)
	schID, commitA := x.verifiedAtA(t)
	x.promoted(t, schID, markedPlaybook)
	x.due(t, schID)
	if run := x.waitRun(t, x.lastRun(t, schID)); run["status"] != "succeeded" {
		t.Fatalf("candidate run = %v", run)
	}
	x.waitAll(t)
	rev := x.schedule(t, schID)["revision"].(obj)
	if rev["in_force"].(obj)["verified"] != true || rev["fallback"] != nil {
		t.Errorf("revision = %v, want verified with no fallback", rev)
	}
	if n := x.count(t, `SELECT count(*) FROM revision_snapshots WHERE commit_hash = ? AND state = 'ready'`, commitA); n != 0 {
		t.Errorf("A's snapshot is kept after the candidate was verified")
	}
}

// H4: a candidate handed to Ansible that then failed, after a command that
// reports no change, holds the schedule as uncertain. No fallback runs.
func TestCandidateFailedAfterHandoffHolds(t *testing.T) {
	x := newApprovalAPI(t)
	schID, _ := x.verifiedAtA(t)
	x.promoted(t, schID, `- name: Change nothing, then fail
  hosts: all
  gather_facts: false
  tasks:
    - name: A command that reports no change
      ansible.builtin.command: "true"
      changed_when: false
    - name: Then fail
      ansible.builtin.fail:
        msg: B failed
`)
	x.due(t, schID)
	candRun := x.lastRun(t, schID)
	if run := x.waitRun(t, candRun); run["status"] != "failed" {
		t.Fatalf("candidate run = %v, want failed", run)
	}
	x.waitAll(t)
	s := x.schedule(t, schID)
	if s["hold_reason"] != "uncertain_state" || s["approval"].(obj)["status"] != "held" || s["next_run_at"] != nil ||
		s["revision"].(obj)["in_force"] != nil || !strings.Contains(fmt.Sprint(s["hold_message"]), "Check the servers") {
		t.Errorf("schedule = %v, want held uncertain_state", s)
	}
	n := x.count(t, `SELECT count(*) FROM runs`)
	x.due(t, schID)
	x.waitAll(t)
	if got := x.count(t, `SELECT count(*) FROM runs`); got != n {
		t.Errorf("a start after the uncertain hold ran something")
	}
	if c := x.count(t, `SELECT count(*) FROM run_approvals WHERE schedule_id = ? AND status = 'pending'`, schID); c != 0 {
		t.Errorf("%d pending requests: an uncertain hold waits for an admin to ask for a review", c)
	}
}

// Section 13: a person who stops a candidate's run holds the schedule with
// run_stopped, an emergency stop and not a failure.
func TestCandidateStoppedByAPersonHolds(t *testing.T) {
	x := newApprovalAPI(t)
	schID, _ := x.verifiedAtA(t)
	x.promoted(t, schID, `- name: Take a while
  hosts: all
  gather_facts: false
  tasks:
    - name: Wait
      ansible.builtin.command: sleep 60
      changed_when: false
`)
	x.due(t, schID)
	runID := x.lastRun(t, schID)
	deadline := time.Now().Add(time.Minute)
	for x.count(t, `SELECT count(*) FROM runs WHERE id = ? AND handed_at IS NOT NULL`, runID) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the candidate run was never handed")
		}
		time.Sleep(50 * time.Millisecond)
	}
	x.actAs(t, "owner")
	x.want(t, "POST", fmt.Sprintf("/api/projects/1/runs/%d/cancel", runID), `{}`, http.StatusAccepted)
	if run := x.waitRun(t, runID); run["status"] != "cancelled" {
		t.Fatalf("run = %v", run)
	}
	x.waitAll(t)
	if s := x.schedule(t, schID); s["hold_reason"] != "run_stopped" || s["next_run_at"] != nil {
		t.Errorf("schedule = %v, want held run_stopped", s)
	}
}

// A promoted candidate whose earlier start is still running does not start
// again: its outcome is not known yet.
func TestCandidateNotStartedTwiceWhileItsOutcomeIsUnknown(t *testing.T) {
	x := newApprovalAPI(t)
	schID, _ := x.verifiedAtA(t)
	x.promoted(t, schID, markedPlaybook)
	inForce := id(x.schedule(t, schID)["revision"].(obj)["in_force"].(obj)["approval_id"])
	var earlier int64
	_ = x.db.DB().QueryRow(`SELECT max(id) FROM runs`).Scan(&earlier)
	if _, err := x.db.DB().Exec(`UPDATE runs SET status = 'running', approval_id = ?, revision_role = 'candidate' WHERE id = ?`, inForce, earlier); err != nil {
		t.Fatal(err)
	}
	n := x.count(t, `SELECT count(*) FROM runs`)
	x.due(t, schID)
	if got := x.count(t, `SELECT count(*) FROM runs`); got != n {
		t.Errorf("a second start of the unverified candidate ran while the first was running")
	}
	if r := fmt.Sprint(x.schedule(t, schID)["last_skip_reason"]); !strings.Contains(r, "still running") {
		t.Errorf("last_skip_reason = %q", r)
	}
	if _, err := x.db.DB().Exec(`UPDATE runs SET status = 'succeeded' WHERE id = ?`, earlier); err != nil {
		t.Fatal(err)
	}
}

// Self-review is apart from a second person's approval: allowed only where
// every environment of the run says review_by self, recorded as not
// independent, and held as soon as an environment needs a second person
// again. review_by needs require_approval.
func TestSelfReview(t *testing.T) {
	x := newApprovalAPI(t)
	x.apps.AllowSelfReview(true) // mangest --allow-self-review
	own := x.ask(t, "own")
	tok := x.review(t, "requester", own)["review_token"].(string)
	x.actAs(t, "requester")
	x.refused(t, "POST", x.approvePath(own), approveBody(tok, false), http.StatusConflict, "self_approval_forbidden")
	if a := x.approval(t, own); a["may_decide"] != false {
		t.Errorf("may_decide for the asker under second_person = %v", a["may_decide"])
	}

	x.actAs(t, "owner")
	lab := x.want(t, "POST", "/api/projects/1/environments", `{"name": "Lab"}`, http.StatusCreated)
	x.refused(t, "PATCH", fmt.Sprintf("/api/projects/1/environments/%d", id(lab["id"])), `{"review_by": "self"}`, http.StatusUnprocessableEntity, "validation_error")
	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"review_by": "self"}`, http.StatusOK)
	x.actAs(t, "requester")
	if a := x.approval(t, own); a["may_decide"] != true {
		t.Errorf("may_decide for the asker under self = %v", a["may_decide"])
	}
	tok = x.review(t, "requester", own)["review_token"].(string)
	x.actAs(t, "requester")
	out := x.want(t, "POST", x.approvePath(own), approveBody(tok, false), http.StatusAccepted)
	if a := out["approval"].(obj); a["independent"] != false || id(a["decided_by"]) != x.people["requester"] {
		t.Errorf("approval = %v, want a self-review, not independent", a)
	}
	x.waitRun(t, id(out["run"].(obj)["id"]))
	viewerCannot := x.ask(t, "viewer cannot")
	x.actAs(t, "viewer")
	x.refused(t, "POST", x.approvePath(viewerCannot), approveBody("r_x", false), http.StatusForbidden, "forbidden")

	// The guard: the environment needs a second person again just before
	// Ansible starts: nothing runs.
	guarded := x.ask(t, "guarded")
	tok = x.review(t, "requester", guarded)["review_token"].(string)
	x.srv.beforeHandoff = func() {
		x.srv.beforeHandoff = nil
		if _, err := x.db.DB().Exec(`UPDATE environments SET review_by = 'second_person' WHERE id = 1`); err != nil {
			t.Error(err)
		}
	}
	x.actAs(t, "requester")
	x.refused(t, "POST", x.approvePath(guarded), approveBody(tok, false), http.StatusConflict, "approval_inputs_changed")
	x.waitAll(t)
	if n := x.count(t, `SELECT count(*) FROM runs WHERE status = 'cancelled' AND handed_at IS NULL`); n != 1 {
		t.Errorf("%d runs stopped at the guard, want 1", n)
	}

	// A schedule self-reviewed holds once its environment needs a second
	// person: a self-review never stands in for one.
	x.actAs(t, "owner")
	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"review_by": "self"}`, http.StatusOK)
	schID, appID := x.nightly(t)
	tok = x.review(t, "owner", appID)["review_token"].(string)
	x.actAs(t, "owner")
	x.want(t, "POST", x.approvePath(appID), approveBody(tok, false), http.StatusOK)
	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"review_by": "second_person"}`, http.StatusOK)
	n := x.count(t, `SELECT count(*) FROM runs`)
	x.due(t, schID)
	x.waitAll(t)
	if got := x.count(t, `SELECT count(*) FROM runs`); got != n {
		t.Errorf("a self-reviewed schedule ran in an environment that needs a second person")
	}
	if s := x.schedule(t, schID); s["hold_reason"] != "independent_review_required" || s["approval"].(obj)["status"] != "held" {
		t.Errorf("schedule = %v, want held for an independent review", s)
	}
}

// Self-review needs every environment of the run to say self: a server in an
// environment that needs a second person keeps D12 for the whole request.
func TestSelfReviewNeedsEveryEnvironment(t *testing.T) {
	x := newApprovalAPI(t)
	x.apps.AllowSelfReview(true) // mangest --allow-self-review
	x.actAs(t, "owner")
	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"review_by": "self"}`, http.StatusOK)
	prod := x.want(t, "POST", "/api/projects/1/environments", `{"name": "Prod", "protected": true, "require_approval": true}`, http.StatusCreated)
	other := x.want(t, "POST", "/api/projects/1/servers", fmt.Sprintf(`{"name": "other-machine", "connection": "local", "environment_id": %d}`, id(prod["id"])), http.StatusCreated)
	x.actAs(t, "requester")
	e := x.refused(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/runs", x.task),
		fmt.Sprintf(`{"values": {"message": "both"}, "server_ids": [%d, %d], "confirm_protected": true}`, x.server, id(other["id"])),
		http.StatusConflict, "approval_required")
	appID := id(e["details"].(obj)["approval_id"])
	tok := x.review(t, "requester", appID)["review_token"].(string)
	x.actAs(t, "requester")
	x.refused(t, "POST", x.approvePath(appID), approveBody(tok, false), http.StatusConflict, "self_approval_forbidden")
}

// Owner 2B, S2: eligible_approvers counts who could approve now. When it is
// 0, nothing loosens the rule. The review queue lists requests and held
// schedules; details only to who may see the servers.
func TestEligibleApproversAndQueue(t *testing.T) {
	x := newApprovalAPI(t)
	appID := x.ask(t, "who can")
	if a := x.approval(t, appID); a["eligible_approvers"] != float64(2) {
		t.Errorf("eligible_approvers = %v, want 2 (protected and admin)", a["eligible_approvers"])
	}
	schID, _ := x.nightly(t)
	if _, err := x.db.DB().Exec(`UPDATE task_schedules SET hold_reason = 'legacy_approval', approval_id = NULL WHERE id = ?`, schID); err != nil {
		t.Fatal(err)
	}
	x.actAs(t, "viewer")
	x.refused(t, "GET", "/api/projects/1/review-queue", "", http.StatusForbidden, "forbidden")
	x.actAs(t, "operator")
	q := x.want(t, "GET", "/api/projects/1/review-queue", "", http.StatusOK)
	if strings.Contains(jsonText(q), "this-machine") {
		t.Errorf("the queue shows server names to an operator who may not see them: %v", q)
	}
	kinds := map[string]obj{}
	for _, it := range q["items"].([]any) {
		kinds[it.(obj)["kind"].(string)] = it.(obj)
	}
	if r := kinds["request"]; r == nil || r["may_see_details"] != false || r["eligible_approvers"] != float64(2) || r["summary"] == "" {
		t.Errorf("request item = %v", r)
	}
	if h := kinds["held_schedule"]; h == nil || h["reason"] != "legacy_approval" || id(h["schedule_id"]) != schID {
		t.Errorf("held item = %v", h)
	}
	x.actAs(t, "protected")
	if q := x.want(t, "GET", "/api/projects/1/review-queue", "", http.StatusOK); !strings.Contains(jsonText(q), "this-machine") {
		t.Errorf("the queue does not show the servers to who may see them: %v", q)
	}
	// Nobody left who may approve: the count says 0, and the rule stays.
	if _, err := x.db.DB().Exec(`UPDATE users SET disabled_at = '2026-12-17T00:00:00Z' WHERE id = ?`, x.people["admin"]); err != nil {
		t.Fatal(err)
	}
	if _, err := x.db.DB().Exec(`UPDATE project_members SET may_run_protected = 0 WHERE user_id = ?`, x.people["protected"]); err != nil {
		t.Fatal(err)
	}
	x.actAs(t, "owner")
	if a := x.approval(t, appID); a["eligible_approvers"] != float64(0) {
		t.Errorf("eligible_approvers = %v, want 0", a["eligible_approvers"])
	}
	tok := x.review(t, "owner", appID)["review_token"].(string)
	x.actAs(t, "owner")
	x.refused(t, "POST", x.approvePath(appID), approveBody(tok, false), http.StatusConflict, "self_approval_forbidden")
	if env := x.want(t, "GET", "/api/projects/1/environments", "", http.StatusOK)["environments"].([]any)[0].(obj); env["require_approval"] != true || env["review_by"] != "second_person" {
		t.Errorf("environment = %v: the rule was loosened", env)
	}
}

// Section 13, every row the end-to-end tests above do not reach, taken into
// account at mangest's start (ApplyAllOutcomes): a candidate's last start is
// recorded as each way it can end. Guard: written after the code.
func TestOutcomeTableAtStart(t *testing.T) {
	for _, c := range []struct {
		name, status, message string
		handed                bool
		wantHold              string
		wantFallback          bool
	}{
		{"timed out after the handoff", "timed_out", "", true, "uncertain_state", false},
		{"restarted after the handoff", "failed", "mangest restarted", true, "uncertain_state", false},
		{"stopped by a person after the handoff", "cancelled", "Cancelled by a person.", true, "run_stopped", false},
		{"stopped by a person before the handoff", "cancelled", "Cancelled by a person.", false, "run_stopped", false},
		{"refused at the last guard", "cancelled", handoffRefusedMessage, false, "", true},
		{"failed before the handoff", "failed", "the playbook is missing", false, "", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newApprovalAPI(t)
			schID, commitA := x.verifiedAtA(t)
			x.promoted(t, schID, markedPlaybook)
			inForce := id(x.schedule(t, schID)["revision"].(obj)["in_force"].(obj)["approval_id"])
			// The schedule's latest start (A's, before the promotion), recorded
			// instead as the candidate's last start. Only the latest start
			// counts, so an older run would be ignored.
			var runID int64
			_ = x.db.DB().QueryRow(`SELECT max(id) FROM runs`).Scan(&runID)
			var handed any
			if c.handed {
				handed = "2026-12-17T00:00:00Z"
			}
			if _, err := x.db.DB().Exec(`UPDATE runs SET approval_id = ?, revision_role = 'candidate', status = ?, message = ?, handed_at = ? WHERE id = ?`,
				inForce, c.status, c.message, handed, runID); err != nil {
				t.Fatal(err)
			}
			if err := x.sched.ApplyAllOutcomes(t.Context()); err != nil {
				t.Fatal(err)
			}
			s := x.schedule(t, schID)
			rev := s["revision"].(obj)
			if s["hold_reason"] != c.wantHold {
				t.Errorf("hold_reason = %v, want %q", s["hold_reason"], c.wantHold)
			}
			if c.wantFallback {
				if in, _ := rev["in_force"].(obj); in == nil || in["commit"] != commitA || rev["running_fallback"] != true || s["next_run_at"] == nil {
					t.Errorf("revision = %v, want A put back for one start", rev)
				}
			} else if rev["in_force"] != nil || s["next_run_at"] != nil {
				t.Errorf("schedule = %v, want held with nothing in force", s)
			}
			// Taken once: a second look changes nothing.
			before := jsonText(s)
			if err := x.sched.ApplyAllOutcomes(t.Context()); err != nil {
				t.Fatal(err)
			}
			if after := jsonText(x.schedule(t, schID)); after != before {
				t.Errorf("a second look changed the schedule:\n%s\n%s", before, after)
			}
		})
	}
}

// O1: a run of a verified revision that fails holds nothing (open for the
// owner); revoking only the fallback drops it and holds nothing either.
func TestVerifiedFailureAndFallbackRevocationHoldNothing(t *testing.T) {
	x := newApprovalAPI(t)
	schID, _ := x.verifiedAtA(t)
	var runID int64
	_ = x.db.DB().QueryRow(`SELECT max(id) FROM runs`).Scan(&runID)
	if _, err := x.db.DB().Exec(`UPDATE runs SET status = 'failed' WHERE id = ?`, runID); err != nil {
		t.Fatal(err)
	}
	if err := x.sched.ApplyAllOutcomes(t.Context()); err != nil {
		t.Fatal(err)
	}
	if s := x.schedule(t, schID); s["hold_reason"] != "" || s["revision"].(obj)["in_force"] == nil {
		t.Errorf("schedule = %v, want a verified revision kept after a failure (O1)", s)
	}
	x.promoted(t, schID, markedPlaybook)
	fb := id(x.schedule(t, schID)["revision"].(obj)["fallback"].(obj)["approval_id"])
	x.actAs(t, "admin")
	x.want(t, "POST", fmt.Sprintf("/api/projects/1/approvals/%d/revoke", fb), `{"note": "not this one"}`, http.StatusOK)
	s := x.schedule(t, schID)
	if s["hold_reason"] != "" || s["revision"].(obj)["fallback"] != nil || s["revision"].(obj)["in_force"] == nil || s["next_run_at"] == nil {
		t.Errorf("schedule = %v, want the fallback dropped and the candidate still in force", s)
	}
}

// The host-side lock (on unless mangest --allow-self-review): no API call
// turns self-review on, and an environment that already says self, from a
// time the host allowed it, allows none.
func TestNoSelfReviewLock(t *testing.T) {
	x := newApprovalAPI(t)
	x.apps.AllowSelfReview(true)
	x.actAs(t, "owner")
	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"review_by": "self"}`, http.StatusOK)
	x.apps.AllowSelfReview(false)
	x.refused(t, "PATCH", "/api/projects/1/environments/1", `{"review_by": "self"}`, http.StatusConflict, "policy_locked")
	own := x.ask(t, "locked")
	if a := x.approval(t, own); a["may_decide"] != false {
		t.Errorf("may_decide for the asker under the lock = %v", a["may_decide"])
	}
	rv := x.review(t, "requester", own)
	if d := rv["decision"].(obj); d["may_approve"] != false || d["self_review"] != false {
		t.Errorf("review decision for the asker under the lock = %v", d)
	}
	tok := rv["review_token"].(string)
	// Neither the asker nor the saver of the task version may decide under
	// the lock, and the eligible count is exactly the people who may.
	var saver int64
	if err := x.db.DB().QueryRow(`SELECT COALESCE(tv.saved_by, 0) FROM run_approvals ra
		JOIN task_versions tv ON tv.task_id = ra.task_id AND tv.version = ra.task_version WHERE ra.id = ?`, own).Scan(&saver); err != nil {
		t.Fatal(err)
	}
	mayDecide := func() (int64, map[string]bool) {
		who := map[string]bool{}
		for name := range x.people {
			x.actAs(t, name)
			if a := x.approval(t, own); a["may_decide"] == true {
				who[name] = true
			}
		}
		x.actAs(t, "owner")
		return id(x.approval(t, own)["eligible_approvers"]), who
	}
	locked, lockedWho := mayDecide()
	for name, pid := range x.people {
		if (pid == x.people["requester"] || pid == saver) && lockedWho[name] {
			t.Errorf("%s may decide their own request under the lock", name)
		}
	}
	if int(locked) != len(lockedWho) {
		t.Errorf("eligible approvers = %d under the lock, but %d people may decide: %v", locked, len(lockedWho), lockedWho)
	}
	x.apps.AllowSelfReview(true)
	open, openWho := mayDecide()
	x.apps.AllowSelfReview(false)
	if !openWho["requester"] || open <= locked {
		t.Errorf("without the lock: eligible %d (locked %d), may decide %v; want the asker allowed only then", open, locked, openWho)
	}
	x.actAs(t, "requester")
	x.refused(t, "POST", x.approvePath(own), approveBody(tok, false), http.StatusConflict, "self_approval_forbidden")
	// A second person still approves.
	x.approveAs(t, "admin", own, http.StatusAccepted)
}
