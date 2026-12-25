package api

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"mangest/internal/repos/repotest"
)

// Stage S1 (docs/api-execution.md): an approval of revision A runs A,
// or refuses without ever running anything else, for one-off runs and for
// schedules. The marker is what the fixture's playbook writes into the
// run's artifacts: B's playbook writes B-MARKER, A's never does.

const markedPlaybook = `- name: Write the values each server was given
  hosts: all
  gather_facts: false
  tasks:
    - name: Write the marker and the values into the run's artifacts
      ansible.builtin.copy:
        content: "B-MARKER {{ message | default('') }}\n"
        dest: "{{ mangest_artifacts_dir }}/{{ inventory_hostname }}.txt"
        mode: "0600"
      delegate_to: localhost
`

// commitOf is the commit mangest has for the fixture's repository now.
func (x *approvalAPI) commitOf(t *testing.T) string {
	t.Helper()
	var c string
	if err := x.db.DB().QueryRow(`SELECT commit_hash FROM repositories WHERE id = 1`).Scan(&c); err != nil {
		t.Fatal(err)
	}
	return c
}

// pushB commits B to the fixture's remote, and syncs it as the owner.
func (x *approvalAPI) pushB(t *testing.T) string {
	t.Helper()
	commitTo(t, x.pack, map[string]string{"playbooks/show-values.yml": markedPlaybook, "B-ONLY.txt": "b"})
	x.actAs(t, "owner")
	x.want(t, "POST", "/api/projects/1/repositories/1/sync", `{}`, http.StatusOK)
	return x.commitOf(t)
}

// marker is what run id wrote for this machine.
func (x *approvalAPI) marker(t *testing.T, runID int64) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(x.runs.ArtifactsDir(runID), "this-machine.txt"))
	if err != nil {
		t.Fatalf("run %d wrote no marker: %v", runID, err)
	}
	return string(b)
}

func (x *approvalAPI) runCommit(t *testing.T, runID int64) string {
	t.Helper()
	var c string
	if err := x.db.DB().QueryRow(`SELECT commit_hash FROM runs WHERE id = ?`, runID).Scan(&c); err != nil {
		t.Fatal(err)
	}
	return c
}

func refsOf(t *testing.T, dir string) string {
	t.Helper()
	out, err := repotest.Run(dir, "for-each-ref")
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// One-off: asked at A, B pushed and synced, approved: the run is
// A, by its commit and by what it did; nothing is fetched; and the request
// keeps its snapshot only until its run started.
func TestBoundOneOffRunsTheApprovedCommit(t *testing.T) {
	x := newApprovalAPI(t)
	commitA := x.commitOf(t)
	appID := x.ask(t, "approved at A")
	if app := x.approval(t, appID); app["commit"] != commitA || app["revision"].(obj)["files"] != "kept" {
		t.Fatalf("request = %v, want bound to %s with its files kept", app, commitA)
	}
	// Guard: the API returns no binding key, digest or other 64-character
	// hex string besides commit ids.
	for _, path := range []string{"/api/projects/1/approvals", "/api/projects/1/schedules"} {
		body := jsonText(x.want(t, "GET", path, "", http.StatusOK))
		if strings.Contains(body, "binding_key") || strings.Contains(body, "digest") || strings.Contains(body, "binding_json") {
			t.Errorf("%s answers internal binding fields: %s", path, body)
		}
		for _, hex := range regexp.MustCompile(`[0-9a-f]{64}`).FindAllString(body, -1) {
			t.Errorf("%s answers a 64-character hex string %s", path, hex)
		}
	}
	commitB := x.pushB(t)
	if commitB == commitA {
		t.Fatal("the sync did not move the commit")
	}
	remoteRefs := refsOf(t, x.pack)
	checkout := x.srv.repos.CheckoutDir(1)
	checkoutRefs := refsOf(t, checkout)
	config, err := os.ReadFile(filepath.Join(checkout, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	var syncedBefore string
	_ = x.db.DB().QueryRow(`SELECT synced_at FROM repositories WHERE id = 1`).Scan(&syncedBefore)

	out := x.approveAs(t, "admin", appID, http.StatusAccepted)
	runID := id(out["run"].(obj)["id"])
	run := x.waitRun(t, runID)
	if run["status"] != "succeeded" {
		t.Fatalf("run = %v, want succeeded", run)
	}
	if got := x.runCommit(t, runID); got != commitA {
		t.Errorf("run commit = %s, want the approved %s", got, commitA)
	}
	if m := x.marker(t, runID); strings.Contains(m, "B-MARKER") || !strings.Contains(m, "approved at A") {
		t.Errorf("the run wrote %q: it ran B's playbook, or not A's", m)
	}
	if n := x.count(t, `SELECT count(*) FROM runs WHERE id = ? AND approval_id = ? AND revision_role = 'approved' AND handed_at IS NOT NULL`, runID, appID); n != 1 {
		t.Errorf("the run is not recorded as handed under its approval")
	}
	// No fetch, no write to the checkout or the remote.
	var syncedAfter string
	_ = x.db.DB().QueryRow(`SELECT synced_at FROM repositories WHERE id = 1`).Scan(&syncedAfter)
	if syncedAfter != syncedBefore {
		t.Errorf("the bound launch synced: synced_at %s -> %s", syncedBefore, syncedAfter)
	}
	if got := refsOf(t, x.pack); got != remoteRefs {
		t.Errorf("the fixture remote's refs changed")
	}
	if got := refsOf(t, checkout); got != checkoutRefs {
		t.Errorf("mangest's checkout's refs changed")
	}
	if got, _ := os.ReadFile(filepath.Join(checkout, ".git", "config")); string(got) != string(config) {
		t.Errorf("mangest's checkout's .git/config changed")
	}
	// Owner ruling 3: once the run started, nothing references A's
	// snapshot, and its folder is gone.
	if n := x.count(t, `SELECT count(*) FROM revision_snapshots WHERE commit_hash = ? AND state = 'released'`, commitA); n != 1 {
		t.Errorf("A's snapshot is not released after its run started")
	}
	if left, _ := filepath.Glob(filepath.Join(x.data, "revisions", "*")); len(left) != 0 {
		t.Errorf("revisions folder = %v, want empty", left)
	}
}

// Rewritten history: A is gone from the remote and from mangest's
// checkout after a sync; the approved run still runs A, from its snapshot.
func TestBoundOneOffSurvivesRewrittenHistory(t *testing.T) {
	x := newApprovalAPI(t)
	commitA := x.commitOf(t)
	appID := x.ask(t, "before the rewrite")
	if err := os.RemoveAll(filepath.Join(x.pack, ".git")); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, x.pack, map[string]string{"playbooks/show-values.yml": markedPlaybook})
	for _, args := range [][]string{{"init", "--quiet", "--initial-branch=main"}, {"add", "--all"}, {"commit", "--quiet", "-m", "rewritten"}} {
		if _, err := repotest.Run(x.pack, args...); err != nil {
			t.Fatal(err)
		}
	}
	x.actAs(t, "owner")
	x.want(t, "POST", "/api/projects/1/repositories/1/sync", `{}`, http.StatusOK)
	if x.commitOf(t) == commitA {
		t.Fatal("the sync kept A")
	}
	if _, err := repotest.Run(x.srv.repos.CheckoutDir(1), "cat-file", "-e", commitA+"^{commit}"); err == nil {
		t.Log("mangest's checkout still has A; the snapshot is used all the same")
	}
	out := x.approveAs(t, "admin", appID, http.StatusAccepted)
	runID := id(out["run"].(obj)["id"])
	if run := x.waitRun(t, runID); run["status"] != "succeeded" {
		t.Fatalf("run = %v, want succeeded", run)
	}
	if got := x.runCommit(t, runID); got != commitA {
		t.Errorf("run commit = %s, want %s", got, commitA)
	}
	if m := x.marker(t, runID); strings.Contains(m, "B-MARKER") {
		t.Errorf("the run wrote %q: it ran the rewritten history", m)
	}
}

// Schedules: approved at A, B pushed and synced: each start runs A
// and B waits as a candidate; once a second person approves the candidate,
// the next start runs B. Approving a superseded candidate is refused.
func TestBoundScheduleRunsTheApprovedCommit(t *testing.T) {
	x := newApprovalAPI(t)
	commitA := x.commitOf(t)
	schID, appID := x.nightly(t)
	x.approveAs(t, "protected", appID, http.StatusOK)
	commitB := x.pushB(t)

	x.due(t, schID)
	s := x.schedule(t, schID)
	if s["last_run_id"] == nil {
		t.Fatalf("schedule = %v, want a start", s)
	}
	runA := id(s["last_run_id"])
	if run := x.waitRun(t, runA); run["status"] != "succeeded" {
		t.Fatalf("run = %v", run)
	}
	if got := x.runCommit(t, runA); got != commitA {
		t.Errorf("scheduled run commit = %s, want the approved %s", got, commitA)
	}
	if m := x.marker(t, runA); strings.Contains(m, "B-MARKER") {
		t.Errorf("the scheduled run wrote %q: B ran without approval", m)
	}
	if a := s["approval"].(obj); a["status"] != "approved" || s["next_run_at"] == nil || s["newer_content"] != true {
		t.Errorf("schedule = %v, want approved with a next start and newer content", s)
	}
	cand, _ := s["revision"].(obj)["candidate"].(obj)
	if cand == nil || cand["commit"] != commitB {
		t.Fatalf("revision = %v, want a candidate at B", s["revision"])
	}
	candID := id(cand["approval_id"])

	// A later sync with nothing new keeps the one candidate.
	x.actAs(t, "owner")
	x.want(t, "POST", "/api/projects/1/repositories/1/sync", `{}`, http.StatusOK)
	x.due(t, schID)
	x.waitAll(t)
	if n := x.count(t, `SELECT count(*) FROM run_approvals WHERE role = 'candidate' AND status = 'pending'`); n != 1 {
		t.Errorf("%d pending candidates, want 1", n)
	}
	if n := x.count(t, `SELECT count(*) FROM runs WHERE commit_hash <> ?`, commitA); n != 0 {
		t.Errorf("%d runs not of A before the candidate was approved", n)
	}

	x.approveAs(t, "protected", candID, http.StatusOK)
	x.waitAll(t)
	x.due(t, schID)
	s = x.schedule(t, schID)
	runB := id(s["last_run_id"])
	if runB == runA {
		t.Fatalf("no start after the promotion: %v", s)
	}
	x.waitRun(t, runB)
	// The run's status is final before the runs service calls onFinished,
	// whose ApplyRunOutcome clears A as the fallback and releases it
	// (Server.New); waitAll returns once that has returned.
	x.waitAll(t)
	if got := x.runCommit(t, runB); got != commitB {
		t.Errorf("run after promotion = %s, want %s", got, commitB)
	}
	if m := x.marker(t, runB); !strings.Contains(m, "B-MARKER") {
		t.Errorf("the run after promotion wrote %q, want B's marker", m)
	}
	if n := x.count(t, `SELECT count(*) FROM audit_events WHERE action = 'task.schedule_promoted'`); n != 1 {
		t.Errorf("%d promotion events, want 1", n)
	}
	// A is released once nothing references it.
	if n := x.count(t, `SELECT count(*) FROM revision_snapshots WHERE commit_hash = ? AND state = 'ready'`, commitA); n != 0 {
		t.Errorf("A's snapshot is still kept after the promotion")
	}
}

// Changed targets: an address, a group, a login user, a become setting
// (docs/api-execution.md, section 5) changed after the request: approve
// gets approval_inputs_changed and nothing runs; a schedule holds with
// inputs_changed and a fresh request, and nothing runs.
func TestBoundDriftNeverRuns(t *testing.T) {
	for _, c := range []struct{ name, patch, what string }{
		{"groups", `{"groups": ["web", "moved"]}`, "groups"},
		{"become", `{"uses_sudo": true}`, "become"},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newApprovalAPI(t)
			appID := x.ask(t, "before the change")
			schID, schApp := x.nightly(t)
			x.approveAs(t, "protected", schApp, http.StatusOK)
			x.actAs(t, "owner")
			x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/servers/%d", x.server), c.patch, http.StatusOK)

			x.actAs(t, "admin")
			e := x.refused(t, "POST", fmt.Sprintf("/api/projects/1/approvals/%d/approve", appID), x.reviewedBody(t, appID), http.StatusConflict, "approval_inputs_changed")
			changes, _ := e["details"].(obj)["changes"].([]any)
			if len(changes) != 1 || changes[0].(obj)["what"] != c.what {
				t.Errorf("changes = %v, want %s", changes, c.what)
			}
			if fmt.Sprint(e) != "" && strings.Contains(fmt.Sprint(e), "binding_key") {
				t.Errorf("the answer names the binding key: %v", e)
			}
			if app := x.approval(t, appID); app["status"] != "pending" {
				t.Errorf("request = %v, want pending", app["status"])
			}
			x.due(t, schID)
			if n := x.count(t, `SELECT count(*) FROM runs`); n != 0 {
				t.Fatalf("%d runs after the change, want none", n)
			}
			s := x.schedule(t, schID)
			if s["hold_reason"] != "inputs_changed" || s["next_run_at"] != nil || s["approval"].(obj)["status"] != "held" {
				t.Errorf("schedule = %v, want held with inputs_changed", s)
			}
			if s["revision"].(obj)["in_force"] != nil {
				t.Errorf("revision in force = %v, want cleared", s["revision"])
			}
			if n := x.count(t, `SELECT count(*) FROM run_approvals WHERE schedule_id = ? AND status = 'pending'`, schID); n != 1 {
				t.Errorf("%d pending requests for the held schedule, want a fresh one", n)
			}
		})
	}
}

// M9, the last guard: a pause, or a server change, at a hook just before
// Ansible would start, leaves no Ansible process: the run ends cancelled
// with the guard's message, and is never handed.
func TestBoundLastGuard(t *testing.T) {
	t.Run("schedule paused at the handoff", func(t *testing.T) {
		x := newApprovalAPI(t)
		schID, appID := x.nightly(t)
		x.approveAs(t, "protected", appID, http.StatusOK)
		x.srv.beforeHandoff = func() {
			if _, err := x.db.DB().Exec(`UPDATE task_schedules SET enabled = 0 WHERE id = ?`, schID); err != nil {
				t.Error(err)
			}
		}
		defer func() { x.srv.beforeHandoff = nil }()
		x.due(t, schID)
		x.waitAll(t)
		var runID int64
		var status, message string
		if err := x.db.DB().QueryRow(`SELECT id, status, message FROM runs`).Scan(&runID, &status, &message); err != nil {
			t.Fatalf("no run recorded: %v", err)
		}
		if status != "cancelled" || message != handoffRefusedMessage {
			t.Errorf("run = %s %q, want cancelled by the guard", status, message)
		}
		if n := x.count(t, `SELECT count(*) FROM runs WHERE handed_at IS NOT NULL`); n != 0 {
			t.Errorf("a refused run is recorded as handed")
		}
		if _, err := os.Stat(filepath.Join(x.runs.ArtifactsDir(runID), "this-machine.txt")); !os.IsNotExist(err) {
			t.Errorf("Ansible ran: %v", err)
		}
	})
	t.Run("server changed at the handoff of a one-off run", func(t *testing.T) {
		x := newApprovalAPI(t)
		appID := x.ask(t, "guarded")
		x.srv.beforeHandoff = func() {
			if _, err := x.db.DB().Exec(`UPDATE servers SET uses_sudo = 1 WHERE id = ?`, x.server); err != nil {
				t.Error(err)
			}
		}
		defer func() { x.srv.beforeHandoff = nil }()
		x.actAs(t, "admin")
		e := x.refused(t, "POST", fmt.Sprintf("/api/projects/1/approvals/%d/approve", appID), x.reviewedBody(t, appID), http.StatusConflict, "approval_inputs_changed")
		if e["details"].(obj)["run_id"] == nil {
			t.Errorf("details = %v, want the refused run's id", e["details"])
		}
		x.waitAll(t)
		if n := x.count(t, `SELECT count(*) FROM runs WHERE status = 'cancelled' AND handed_at IS NULL`); n != 1 {
			t.Errorf("%d runs cancelled at the guard, want 1", n)
		}
		if n := x.count(t, `SELECT count(*) FROM runs WHERE status <> 'cancelled' OR handed_at IS NOT NULL`); n != 0 {
			t.Errorf("%d runs went past the guard", n)
		}
		if app := x.approval(t, appID); app["status"] != "pending" || app["run_id"] != nil {
			t.Errorf("request = %v %v, want pending with no run", app["status"], app["run_id"])
		}
	})
}

// H5: approved at A, the rule switched off: the next start runs what the
// repository has, unbound, and A is cleared and its files deleted;
// switched on again, nothing runs until a fresh approval. A never runs
// again.
func TestBoundRuleOffAndOnNeverRevives(t *testing.T) {
	x := newApprovalAPI(t)
	commitA := x.commitOf(t)
	schID, appID := x.nightly(t)
	x.approveAs(t, "protected", appID, http.StatusOK)
	commitB := x.pushB(t)
	x.actAs(t, "owner")
	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"require_approval": false}`, http.StatusOK)
	x.due(t, schID)
	x.waitAll(t)
	if n := x.count(t, `SELECT count(*) FROM runs WHERE commit_hash = ?`, commitB); n != 1 {
		t.Fatalf("%d runs of B with the rule off, want 1", n)
	}
	if n := x.count(t, `SELECT count(*) FROM task_schedules WHERE id = ? AND in_force_approval_id IS NULL`, schID); n != 1 {
		t.Errorf("the revision in force was not cleared with the rule off")
	}
	if n := x.count(t, `SELECT count(*) FROM revision_snapshots WHERE commit_hash = ? AND state = 'ready'`, commitA); n != 0 {
		t.Errorf("A's snapshot is kept with nothing referencing it")
	}
	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"require_approval": true}`, http.StatusOK)
	x.due(t, schID)
	x.waitAll(t)
	if n := x.count(t, `SELECT count(*) FROM runs`); n != 1 {
		t.Errorf("%d runs after the rule came back, want still 1", n)
	}
	if n := x.count(t, `SELECT count(*) FROM runs WHERE commit_hash = ?`, commitA); n != 0 {
		t.Errorf("A ran again after the rule came back")
	}
	s := x.schedule(t, schID)
	if s["next_run_at"] != nil || s["approval"].(obj)["status"] != "pending" {
		t.Errorf("schedule = %v, want waiting for a fresh approval", s)
	}
}

// B1: approved, then the schedule's values edited: the revision is
// cleared and the next start does not run until a second person approves
// the new values. Turning it off and on again does the same.
func TestBoundEditAndReenableClear(t *testing.T) {
	x := newApprovalAPI(t)
	schID, appID := x.nightly(t)
	x.approveAs(t, "protected", appID, http.StatusOK)
	x.actAs(t, "owner")
	s := x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/schedules/%d", schID), `{"values": {"message": "new values"}}`, http.StatusOK)
	if s["revision"].(obj)["in_force"] != nil || s["next_run_at"] != nil {
		t.Errorf("edited = %v, want the revision cleared and no next start", s)
	}
	x.due(t, schID)
	if n := x.count(t, `SELECT count(*) FROM runs`); n != 0 {
		t.Fatalf("%d runs after the edit, want none", n)
	}
	newApp := id(s["approval"].(obj)["approval_id"])
	x.approveAs(t, "protected", newApp, http.StatusOK)
	x.actAs(t, "owner")
	x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/schedules/%d", schID), `{"enabled": false}`, http.StatusOK)
	s = x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/schedules/%d", schID), `{"enabled": true}`, http.StatusOK)
	if s["revision"].(obj)["in_force"] != nil || s["next_run_at"] != nil || s["approval"].(obj)["status"] != "pending" {
		t.Errorf("re-enabled = %v, want a fresh pending request", s)
	}
	x.due(t, schID)
	if n := x.count(t, `SELECT count(*) FROM runs`); n != 0 {
		t.Errorf("%d runs after re-enabling, want none", n)
	}
	// B1 behind the API: the schedule row changed by SQL holds the start.
	x.approveAs(t, "protected", id(s["approval"].(obj)["approval_id"]), http.StatusOK)
	if _, err := x.db.DB().Exec(`UPDATE task_schedules SET values_json = '{"message":"behind"}' WHERE id = ?`, schID); err != nil {
		t.Fatal(err)
	}
	x.due(t, schID)
	if n := x.count(t, `SELECT count(*) FROM runs`); n != 0 {
		t.Errorf("%d runs with values changed behind the API, want none", n)
	}
	if got := x.schedule(t, schID)["hold_reason"]; got != "inputs_changed" {
		t.Errorf("hold_reason = %v, want inputs_changed", got)
	}
}

// B2: a request while the last sync is incomplete gets sync_incomplete and
// writes nothing.
func TestBoundRequestNeedsACompleteSync(t *testing.T) {
	x := newApprovalAPI(t)
	if _, err := x.db.DB().Exec(`UPDATE repositories SET inputs_commit = '' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	x.actAs(t, "requester")
	x.refused(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/runs", x.task),
		fmt.Sprintf(`{"values": {"message": "m"}, "server_ids": [%d], "confirm_protected": true}`, x.server), http.StatusConflict, "sync_incomplete")
	if n := x.count(t, `SELECT count(*) FROM run_approvals`); n != 0 {
		t.Errorf("%d requests written, want none", n)
	}
	x.actAs(t, "owner")
	x.want(t, "POST", "/api/projects/1/repositories/1/sync", `{}`, http.StatusOK)
	x.ask(t, "after a complete sync")
}

// B2: a request made while a person's sync is between its sync and its
// follow-up reads waits for them, and binds the new commit.
func TestBoundRequestWaitsForTheSyncsReads(t *testing.T) {
	x := newApprovalAPI(t)
	commitTo(t, x.pack, map[string]string{"B-ONLY.txt": "b"})
	done := make(chan int64, 1)
	x.srv.afterRepoSync = func() {
		x.srv.afterRepoSync = nil
		go func() { done <- x.ask(t, "during the sync") }()
		select {
		case <-done:
			t.Error("the request did not wait for the sync's reads")
		case <-time.After(300 * time.Millisecond):
		}
	}
	x.actAs(t, "owner")
	x.want(t, "POST", "/api/projects/1/repositories/1/sync", `{}`, http.StatusOK)
	appID := <-done
	x.actAs(t, "owner")
	if app := x.approval(t, appID); app["commit"] != x.commitOf(t) {
		t.Errorf("request commit = %v, want the new commit %s", app["commit"], x.commitOf(t))
	}
}

// B3: while a capture's export is blocked, a write elsewhere goes through:
// no database write transaction is held across the copy.
func TestBoundCaptureHoldsNoWriteTransaction(t *testing.T) {
	x := newApprovalAPI(t)
	commitTo(t, x.pack, map[string]string{"B-ONLY.txt": "b"})
	x.actAs(t, "owner")
	x.want(t, "POST", "/api/projects/1/repositories/1/sync", `{}`, http.StatusOK)
	release := make(chan struct{})
	entered := make(chan struct{})
	x.revs.SetAfterExport(func() {
		close(entered)
		<-release
	})
	saved := make(chan obj, 1)
	go func() {
		saved <- x.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", x.task),
			fmt.Sprintf(`{"name": "During", "cron_expr": "@daily", "server_ids": [%d], "values": {"message": "m"}}`, x.server), http.StatusCreated)
	}()
	<-entered
	start := time.Now()
	x.want(t, "POST", "/api/projects/1/environments", `{"name": "Lab"}`, http.StatusCreated)
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("a write waited %v behind the capture's copy", d)
	}
	close(release)
	x.revs.SetAfterExport(nil)
	if s := <-saved; s["approval"].(obj)["status"] != "pending" {
		t.Errorf("schedule = %v, want saved with a pending request", s)
	}
}

// Safe inventory: servers from a followed file of the repository. B changes
// only a variable of the file, which no binding holds: the run approved at
// A reads A's file, so B's variable never reaches it. B changes a host's
// address: the binding drifts, and approve is refused with nothing run.
func TestBoundFollowedInventory(t *testing.T) {
	lab := "[web]\nweb-1\n\n[all:vars]\nansible_connection=local\n"
	setup := func(t *testing.T) (*approvalAPI, int64, string) {
		x := newApprovalAPI(t)
		x.actAs(t, "owner")
		commitTo(t, x.pack, map[string]string{"inventories/lab.ini": lab})
		x.want(t, "POST", "/api/projects/1/repositories/1/sync", `{}`, http.StatusOK)
		x.want(t, "POST", "/api/projects/1/inventory-sources", `{"repository_id": 1, "path": "inventories/lab.ini", "environment_id": 1}`, http.StatusCreated)
		web1 := int64(x.count(t, `SELECT id FROM servers WHERE name = 'web-1' AND in_inventory = 1`))
		x.actAs(t, "requester")
		e := x.refused(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/runs", x.task),
			fmt.Sprintf(`{"values": {"message": "from A"}, "server_ids": [%d], "confirm_protected": true}`, web1), http.StatusConflict, "approval_required")
		return x, id(e["details"].(obj)["approval_id"]), x.commitOf(t)
	}
	t.Run("a variable changed at B never reaches the run", func(t *testing.T) {
		x, appID, commitA := setup(t)
		commitTo(t, x.pack, map[string]string{"inventories/lab.ini": lab + "level=from-B\n"})
		x.actAs(t, "owner")
		x.want(t, "POST", "/api/projects/1/repositories/1/sync", `{}`, http.StatusOK)
		out := x.approveAs(t, "admin", appID, http.StatusAccepted)
		runID := id(out["run"].(obj)["id"])
		if run := x.waitRun(t, runID); run["status"] != "succeeded" {
			t.Fatalf("run = %v", run)
		}
		if got := x.runCommit(t, runID); got != commitA {
			t.Errorf("run commit = %s, want %s", got, commitA)
		}
		b, err := os.ReadFile(filepath.Join(x.runs.ArtifactsDir(runID), "web-1.txt"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "from-B") || !strings.Contains(string(b), "from A") {
			t.Errorf("the run wrote %q: it read B's inventory", b)
		}
	})
	t.Run("an address changed at B refuses", func(t *testing.T) {
		x, appID, _ := setup(t)
		commitTo(t, x.pack, map[string]string{"inventories/lab.ini": strings.Replace(lab, "web-1\n", "web-1 ansible_host=192.0.2.99\n", 1)})
		x.actAs(t, "owner")
		x.want(t, "POST", "/api/projects/1/repositories/1/sync", `{}`, http.StatusOK)
		x.actAs(t, "admin")
		e := x.refused(t, "POST", fmt.Sprintf("/api/projects/1/approvals/%d/approve", appID), x.reviewedBody(t, appID), http.StatusConflict, "approval_inputs_changed")
		changes, _ := e["details"].(obj)["changes"].([]any)
		if len(changes) != 1 || changes[0].(obj)["what"] != "address" {
			t.Errorf("changes = %v, want address", changes)
		}
		if strings.Contains(jsonText(e), "192.0.2.99") {
			t.Errorf("the refusal shows the new address: %v", e)
		}
		if n := x.count(t, `SELECT count(*) FROM runs`); n != 0 {
			t.Errorf("%d runs, want none", n)
		}
	})
	t.Run("an unreadable followed file at the last sync refuses the request", func(t *testing.T) {
		x, _, _ := setup(t)
		commitTo(t, x.pack, nil, "inventories/lab.ini")
		x.actAs(t, "owner")
		x.want(t, "POST", "/api/projects/1/repositories/1/sync", `{}`, http.StatusOK)
		web1 := int64(x.count(t, `SELECT id FROM servers WHERE name = 'web-1'`))
		x.actAs(t, "requester")
		x.refused(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/runs", x.task),
			fmt.Sprintf(`{"values": {"message": "m"}, "server_ids": [%d], "confirm_protected": true}`, web1), http.StatusConflict, "sync_incomplete")
	})
}

// Owner ruling 1A: the events of what the upgrade did are recorded once,
// at the first start, as mangest; nothing is caught up.
func TestBoundLegacyEventsOnce(t *testing.T) {
	x := newApprovalAPI(t)
	schID, _ := x.nightly(t)
	if _, err := x.db.DB().Exec(`UPDATE task_schedules SET hold_reason = 'legacy_approval', legacy_hold = 1, next_run_at = NULL WHERE id = ?`, schID); err != nil {
		t.Fatal(err)
	}
	if _, err := x.db.DB().Exec(`UPDATE run_approvals SET status = 'cancelled', legacy_cancel = 1`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, _, err := x.sched.RecordLegacy(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if n := x.count(t, `SELECT count(*) FROM audit_events WHERE action = 'task.schedule_held' AND actor_name = 'mangest'`); n != 1 {
		t.Errorf("%d held events, want 1", n)
	}
	if n := x.count(t, `SELECT count(*) FROM audit_events WHERE action = 'task.run_approval_cancelled' AND actor_name = 'mangest'`); n != 1 {
		t.Errorf("%d cancelled events, want 1", n)
	}
	x.due(t, schID)
	if n := x.count(t, `SELECT count(*) FROM runs`); n != 0 {
		t.Errorf("%d runs of a legacy-held schedule", n)
	}
	s := x.schedule(t, schID)
	if s["approval"].(obj)["status"] != "held" || s["hold_reason"] != "legacy_approval" {
		t.Errorf("schedule = %v, want held for the legacy approval", s)
	}
	// An admin asks for a fresh review; approved, it starts again.
	x.actAs(t, "admin")
	s = x.want(t, "POST", fmt.Sprintf("/api/projects/1/schedules/%d/request-review", schID), `{}`, http.StatusOK)
	if s["hold_reason"] != "awaiting_approval" || s["approval"].(obj)["status"] != "pending" {
		t.Fatalf("after request-review = %v, want a pending fresh request", s)
	}
	x.approveAs(t, "protected", id(s["approval"].(obj)["approval_id"]), http.StatusOK)
	x.due(t, schID)
	x.waitAll(t)
	if n := x.count(t, `SELECT count(*) FROM runs WHERE handed_at IS NOT NULL`); n != 1 {
		t.Errorf("%d bound runs after the fresh approval, want 1", n)
	}
}
