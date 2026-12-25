package api

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"mangest/internal/webhooks"
)

// Tests of defects found in review and fixed; each says what went wrong
// before (docs/api-execution.md, section 22).

// callWithin is call, from another goroutine, given up after d: a call
// that never answers is a deadlock, reported instead of hanging the test.
func (x *approvalAPI) callWithin(t *testing.T, d time.Duration, method, path, body string) (int, string, bool) {
	t.Helper()
	type answer struct {
		status int
		body   string
		err    error
	}
	done := make(chan answer, 1)
	go func() {
		req, err := http.NewRequest(method, x.ts.URL+path, strings.NewReader(body))
		if err != nil {
			done <- answer{err: err}
			return
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := x.ts.Client().Do(req)
		if err != nil {
			done <- answer{err: err}
			return
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		done <- answer{status: resp.StatusCode, body: string(b), err: err}
	}()
	select {
	case a := <-done:
		if a.err != nil {
			t.Fatalf("%s %s: %v", method, path, a.err)
		}
		return a.status, a.body, true
	case <-time.After(d):
		return 0, "", false
	}
}

// A sync with task files on, while a schedule waits for
// approval of an older version of a file task, asks again for it without
// taking the repository's locks a second time: the sync answers, and the
// schedule gets a fresh request for the new version.
func TestRepairSyncReasksWithoutDeadlock(t *testing.T) {
	x := newApprovalAPI(t)
	x.actAs(t, "owner")
	x.want(t, "PATCH", "/api/projects/1/repositories/1", `{"task_files": true}`, http.StatusOK)
	filed := "name: Filed\nplaybook: playbooks/show-values.yml\nchanges_servers: true\nfields:\n  - variable: message\n    label: Message\n    kind: text\n"
	commitTo(t, x.pack, map[string]string{".mangest/tasks/filed.yml": filed})
	x.want(t, "POST", "/api/projects/1/repositories/1/sync", `{}`, http.StatusOK)
	task := x.taskID(t, "filed")
	sch := x.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", task),
		fmt.Sprintf(`{"name": "Filed nightly", "cron_expr": "@daily", "server_ids": [%d], "values": {"message": "night"}}`, x.server), http.StatusCreated)
	schID := id(sch["id"])
	first := id(sch["approval"].(obj)["approval_id"])

	commitTo(t, x.pack, map[string]string{".mangest/tasks/filed.yml": strings.Replace(filed, "show-values", "show-greeting", 1)})
	status, body, ok := x.callWithin(t, 20*time.Second, "POST", "/api/projects/1/repositories/1/sync", `{}`)
	if !ok {
		t.Fatal("the sync did not answer: it waits for the repository's locks it already holds")
	}
	if status != http.StatusOK {
		t.Fatalf("sync: %d %s, want 200", status, body)
	}
	s := x.schedule(t, schID)
	a := s["approval"].(obj)
	if a["status"] != "pending" || id(a["approval_id"]) == first || id(a["task_version"]) != 2 {
		t.Errorf("schedule after the sync = %v, want a fresh pending request for version 2", a)
	}
	if app := x.approval(t, first); app["status"] != "cancelled" {
		t.Errorf("stale request = %v, want cancelled", app["status"])
	}
	// The repository is not left locked: another sync answers.
	if _, _, ok := x.callWithin(t, 20*time.Second, "POST", "/api/projects/1/repositories/1/sync", `{}`); !ok {
		t.Fatal("a second sync did not answer: the repository was left locked")
	}
}

// A file task whose file could not be read at the
// last sync keeps its older definition with a source_error. A request for
// it would bind that older definition to the files of the newer commit, so
// it gets 409 sync_incomplete and nothing is written. Fixing the file and
// syncing lets it ask again.
func TestRepairUnreadableTaskFileIsNotBound(t *testing.T) {
	x := newApprovalAPI(t)
	x.actAs(t, "owner")
	x.want(t, "PATCH", "/api/projects/1/repositories/1", `{"task_files": true}`, http.StatusOK)
	filed := "name: Filed\nplaybook: playbooks/show-values.yml\nchanges_servers: true\nfields:\n  - variable: message\n    label: Message\n    kind: text\n"
	commitTo(t, x.pack, map[string]string{".mangest/tasks/filed.yml": filed})
	x.want(t, "POST", "/api/projects/1/repositories/1/sync", `{}`, http.StatusOK)
	task := x.taskID(t, "filed")
	run := fmt.Sprintf(`{"values": {"message": "m"}, "server_ids": [%d], "confirm_protected": true}`, x.server)

	commitTo(t, x.pack, map[string]string{".mangest/tasks/filed.yml": "name: [this is not\n"})
	x.want(t, "POST", "/api/projects/1/repositories/1/sync", `{}`, http.StatusOK)
	if n := x.count(t, `SELECT count(*) FROM tasks WHERE id = ? AND source_error <> ''`, task); n != 1 {
		t.Fatalf("the file task has no source_error after an unreadable file")
	}
	before := x.count(t, `SELECT count(*) FROM run_approvals`)
	x.actAs(t, "requester")
	x.refused(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/runs", task), run, http.StatusConflict, "sync_incomplete")
	x.actAs(t, "owner")
	x.refused(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", task),
		fmt.Sprintf(`{"name": "Filed nightly", "cron_expr": "@daily", "server_ids": [%d], "values": {"message": "night"}}`, x.server),
		http.StatusConflict, "sync_incomplete")
	if n := x.count(t, `SELECT count(*) FROM run_approvals`); n != before {
		t.Errorf("%d requests written for an unreadable task file, want none", n-before)
	}

	commitTo(t, x.pack, map[string]string{".mangest/tasks/filed.yml": filed})
	x.want(t, "POST", "/api/projects/1/repositories/1/sync", `{}`, http.StatusOK)
	x.actAs(t, "requester")
	x.refused(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/runs", task), run, http.StatusConflict, "approval_required")
}

// The run-as rights are checked again and a revocation wins: the person a one-off run runs as loses the right to run on its
// protected servers just before the last guard. Nothing reaches Ansible;
// the run ends cancelled, never handed, and the request is not used up.
func TestRepairRunAsRightsRecheckedAtTheGuard(t *testing.T) {
	x := newApprovalAPI(t)
	appID := x.ask(t, "rights go")
	x.actAs(t, "protected")
	body := x.reviewedBody(t, appID)
	x.srv.beforeHandoff = func() {
		x.srv.beforeHandoff = nil
		if _, err := x.db.DB().Exec(`UPDATE project_members SET may_run_protected = 0 WHERE project_id = 1 AND user_id = ?`, x.people["requester"]); err != nil {
			t.Error(err)
		}
	}
	x.refused(t, "POST", x.approvePath(appID), body, http.StatusConflict, "approval_inputs_changed")
	x.waitAll(t)
	if n := x.count(t, `SELECT count(*) FROM runs WHERE status = 'cancelled' AND handed_at IS NULL`); n != 1 {
		t.Errorf("%d runs stopped at the guard, want 1", n)
	}
	if n := x.count(t, `SELECT count(*) FROM runs WHERE handed_at IS NOT NULL`); n != 0 {
		t.Errorf("%d runs handed to Ansible, want none", n)
	}
	if app := x.approval(t, appID); app["status"] != "pending" {
		t.Errorf("request = %v, want still pending", app["status"])
	}
}

// The same for a schedule: its run-as person is demoted to viewer
// just before the guard of a start. That start reaches no Ansible.
func TestRepairScheduleRunAsRightsRecheckedAtTheGuard(t *testing.T) {
	x := newApprovalAPI(t)
	x.actAs(t, "admin")
	sch := x.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", x.task),
		fmt.Sprintf(`{"name": "Admin's", "cron_expr": "@daily", "server_ids": [%d], "values": {"message": "night"}}`, x.server), http.StatusCreated)
	schID := id(sch["id"])
	if id(sch["run_as_user_id"]) != x.people["admin"] {
		t.Fatalf("schedule runs as %v, want the admin who made it", sch["run_as_user_id"])
	}
	x.approveAs(t, "protected", id(sch["approval"].(obj)["approval_id"]), http.StatusOK)
	x.srv.beforeHandoff = func() {
		x.srv.beforeHandoff = nil
		if _, err := x.db.DB().Exec(`UPDATE project_members SET role = 'viewer' WHERE project_id = 1 AND user_id = ?`, x.people["admin"]); err != nil {
			t.Error(err)
		}
	}
	x.due(t, schID)
	x.waitAll(t)
	if n := x.count(t, `SELECT count(*) FROM runs WHERE handed_at IS NOT NULL`); n != 0 {
		t.Errorf("%d runs handed to Ansible after the run-as person lost the right, want none", n)
	}
	if n := x.count(t, `SELECT count(*) FROM runs WHERE status = 'cancelled' AND handed_at IS NULL`); n != 1 {
		t.Errorf("%d runs stopped at the guard, want 1", n)
	}
}

// damageSnapshot changes a file in the snapshot folder of commit, so a
// start of it fails before Ansible is handed anything.
func (x *approvalAPI) damageSnapshot(t *testing.T, commit string) {
	t.Helper()
	var token string
	if err := x.db.DB().QueryRow(`SELECT token FROM revision_snapshots WHERE commit_hash = ? AND state = 'ready'`, commit).Scan(&token); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(x.data, "revisions", token, "files", "EXTRA.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Section 13: a second fallback episode on the same
// verified revision. The fallback run of the first episode, which
// succeeded, must not be read as the outcome of the second: the second
// episode's start runs as a fallback, recorded as one.
func TestRepairSecondFallbackEpisodeRunsAsAFallback(t *testing.T) {
	x := newApprovalAPI(t)
	schID, commitA := x.verifiedAtA(t)

	// Episode 1: B promoted, fails clean, A runs once as the fallback.
	commitB := x.promoted(t, schID, markedPlaybook)
	x.damageSnapshot(t, commitB)
	x.due(t, schID)
	x.waitAll(t)
	x.due(t, schID)
	first := x.lastRun(t, schID)
	if run := x.waitRun(t, first); run["status"] != "succeeded" {
		t.Fatalf("first fallback run = %v", run)
	}
	x.waitAll(t)
	if n := x.count(t, `SELECT count(*) FROM runs WHERE id = ? AND revision_role = 'fallback'`, first); n != 1 {
		t.Fatalf("the first episode's run is not a fallback")
	}

	// Episode 2: C promoted, fails clean.
	commitC := x.promoted(t, schID, strings.Replace(markedPlaybook, "B-MARKER", "C-MARKER", 1))
	if rev := x.schedule(t, schID)["revision"].(obj); rev["in_force"].(obj)["commit"] != commitC || rev["fallback"] == nil ||
		rev["fallback"].(obj)["commit"] != commitA {
		t.Fatalf("revision = %v, want C in force with A as fallback", rev)
	}
	x.damageSnapshot(t, commitC)
	x.due(t, schID)
	x.waitAll(t)
	rev := x.schedule(t, schID)["revision"].(obj)
	if rev["in_force"].(obj)["commit"] != commitA || rev["running_fallback"] != true {
		t.Fatalf("after C failed clean: %v, want A in force for one fallback start", rev)
	}

	// The next start is the second episode's fallback start.
	x.due(t, schID)
	second := x.lastRun(t, schID)
	if second == first {
		t.Fatal("no start after C failed")
	}
	x.waitRun(t, second)
	x.waitAll(t)
	if n := x.count(t, `SELECT count(*) FROM runs WHERE id = ? AND revision_role = 'fallback' AND commit_hash = ?`, second, commitA); n != 1 {
		var role sql.NullString
		_ = x.db.DB().QueryRow(`SELECT revision_role FROM runs WHERE id = ?`, second).Scan(&role)
		t.Errorf("the second episode's start ran as %q, want fallback", role.String)
	}
}

// D12 (the default never widens who is trusted): self-review is locked off unless whoever runs mangest allows it, so a
// lone admin cannot turn it on, and an environment that already says self
// allows no self-approval.
func TestRepairSelfReviewLockedByDefault(t *testing.T) {
	x := newApprovalAPI(t)
	x.actAs(t, "owner")
	x.refused(t, "PATCH", "/api/projects/1/environments/1", `{"review_by": "self"}`, http.StatusConflict, "policy_locked")
	if n := x.count(t, `SELECT count(*) FROM environments WHERE id = 1 AND review_by = 'second_person'`); n != 1 {
		t.Errorf("review_by changed although the lock refused it")
	}
	if _, err := x.db.DB().Exec(`UPDATE environments SET review_by = 'self' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	// An environment that says self from a time a host allowed it: choosing
	// self again is refused whole, the other fields with it. A save that
	// does not choose self, as the page sends, still goes through.
	x.refused(t, "PATCH", "/api/projects/1/environments/1", `{"name": "Production", "review_by": "self"}`, http.StatusConflict, "policy_locked")
	if n := x.count(t, `SELECT count(*) FROM environments WHERE id = 1 AND name = 'Production'`); n != 0 {
		t.Errorf("a refused save changed the name")
	}
	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"name": "Production"}`, http.StatusOK)
	// Leaving self is always allowed: it only tightens the rule.
	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"review_by": "second_person"}`, http.StatusOK)
	x.refused(t, "PATCH", "/api/projects/1/environments/1", `{"review_by": "self"}`, http.StatusConflict, "policy_locked")
	if _, err := x.db.DB().Exec(`UPDATE environments SET review_by = 'self' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	// A new environment cannot be made with self either.
	if r := call(t, x.ts, "POST", "/api/projects/1/environments", `{"name": "Lab self", "review_by": "self"}`); r.status < 400 {
		t.Errorf("POST environments with review_by self answered %d %s, want a refusal", r.status, r.body)
	}
	if n := x.count(t, `SELECT count(*) FROM environments WHERE review_by = 'self' AND id <> 1`); n != 0 {
		t.Errorf("%d other environments say self", n)
	}
	own := x.ask(t, "locked by default")
	if a := x.approval(t, own); a["may_decide"] != false {
		t.Errorf("may_decide for the asker under the lock = %v", a["may_decide"])
	}
	tok := x.review(t, "requester", own)["review_token"].(string)
	x.actAs(t, "requester")
	x.refused(t, "POST", x.approvePath(own), approveBody(tok, false), http.StatusConflict, "self_approval_forbidden")
	x.approveAs(t, "admin", own, http.StatusAccepted)
	x.waitAll(t)
}

// Turning self-review on, where a host allows it, sends
// a D10-style notice to every webhook of the project, as switching
// approval off does; so does switching approval back on in an environment
// that still says self. Going back to a second person sends nothing.
func TestRepairSelfReviewOnSendsANotice(t *testing.T) {
	x := newApprovalAPI(t)
	x.apps.AllowSelfReview(true)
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
	quiet := func(what string) {
		t.Helper()
		select {
		case <-rec.seen:
			t.Errorf("a notice %s: %v", what, rec.got[len(rec.got)-1])
		case <-time.After(300 * time.Millisecond):
		}
	}

	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"review_by": "self"}`, http.StatusOK)
	if got := rec.next(t); got["event"] != "approval.self_review_on" || got["link"] != "https://mangest.example.test/projects/1/history" ||
		got["header"] != "approval.self_review_on" {
		t.Errorf("notice = %v, want approval.self_review_on", got)
	}
	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"review_by": "self"}`, http.StatusOK)
	quiet("for saving self again")

	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"require_approval": false}`, http.StatusOK)
	if got := rec.next(t); got["event"] != "approval.switched_off" {
		t.Errorf("notice = %v, want approval.switched_off", got)
	}
	// review_by is kept while the rule is off, so the rule coming back
	// brings self-review back with it: that is announced too.
	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"require_approval": true}`, http.StatusOK)
	if got := rec.next(t); got["event"] != "approval.self_review_on" {
		t.Errorf("notice = %v, want approval.self_review_on when approval comes back with self", got)
	}
	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"review_by": "second_person"}`, http.StatusOK)
	quiet("for going back to a second person")
}

// The other way in: saving task_files on reads the files
// and asks again in the same way, without a deadlock.
func TestRepairTaskFilesSwitchReasksWithoutDeadlock(t *testing.T) {
	x := newApprovalAPI(t)
	x.actAs(t, "owner")
	x.want(t, "PATCH", "/api/projects/1/repositories/1", `{"task_files": true}`, http.StatusOK)
	filed := "name: Filed\nplaybook: playbooks/show-values.yml\nchanges_servers: true\nfields:\n  - variable: message\n    label: Message\n    kind: text\n"
	commitTo(t, x.pack, map[string]string{".mangest/tasks/filed.yml": filed})
	x.want(t, "POST", "/api/projects/1/repositories/1/sync", `{}`, http.StatusOK)
	task := x.taskID(t, "filed")
	sch := x.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", task),
		fmt.Sprintf(`{"name": "Filed nightly", "cron_expr": "@daily", "server_ids": [%d], "values": {"message": "night"}}`, x.server), http.StatusCreated)
	schID := id(sch["id"])

	// The file changes in mangest's checkout; PATCH task_files reads the
	// checkout as it is.
	commitTo(t, x.pack, map[string]string{".mangest/tasks/filed.yml": strings.Replace(filed, "show-values", "show-greeting", 1)})
	synced, err := x.srv.repos.Sync(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	// As a complete sync records it, so the fresh request can bind it.
	if err := x.srv.repos.MarkInputsComplete(t.Context(), 1, synced.Commit); err != nil {
		t.Fatal(err)
	}
	status, body, ok := x.callWithin(t, 20*time.Second, "PATCH", "/api/projects/1/repositories/1", `{"task_files": true}`)
	if !ok {
		t.Fatal("PATCH task_files did not answer: it waits for the task files' lock it already holds")
	}
	if status != http.StatusOK {
		t.Fatalf("PATCH: %d %s, want 200", status, body)
	}
	if a := x.schedule(t, schID)["approval"].(obj); a["status"] != "pending" || id(a["task_version"]) != 2 {
		t.Errorf("schedule after the switch = %v, want a pending request for version 2 (PATCH said %s)", a, body)
	}
}

// Run with -race: two approvers, each with their own review, approve the same
// request at the same moment. One run starts; the other gets
// approval_not_pending.
func TestRepairTwoApproversAtOnce(t *testing.T) {
	x := newApprovalAPI(t)
	appID := x.ask(t, "two at once")
	bodies := map[string]string{}
	for _, name := range []string{"protected", "admin"} {
		x.actAs(t, name)
		bodies[name] = x.reviewedBody(t, appID)
	}
	type answer struct {
		status int
		body   string
		err    error
	}
	start := make(chan struct{})
	answers := make(chan answer, 2)
	for name, body := range bodies {
		req, err := http.NewRequest("POST", x.ts.URL+x.approvePath(appID), strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(actAsHeader, fmt.Sprint(x.people[name]))
		go func() {
			<-start
			resp, err := x.ts.Client().Do(req)
			if err != nil {
				answers <- answer{err: err}
				return
			}
			defer resp.Body.Close()
			b, err := io.ReadAll(resp.Body)
			answers <- answer{status: resp.StatusCode, body: string(b), err: err}
		}()
	}
	close(start)
	var got []answer
	for range 2 {
		select {
		case a := <-answers:
			if a.err != nil {
				t.Fatal(a.err)
			}
			got = append(got, a)
		case <-time.After(60 * time.Second):
			t.Fatal("an approve did not answer")
		}
	}
	accepted, refused := 0, 0
	for _, a := range got {
		switch {
		case a.status == http.StatusAccepted:
			accepted++
		case a.status == http.StatusConflict && strings.Contains(a.body, `"approval_not_pending"`):
			refused++
		default:
			t.Errorf("approve answered %d %s", a.status, a.body)
		}
	}
	if accepted != 1 || refused != 1 {
		t.Errorf("%d accepted and %d refused, want one each: %v", accepted, refused, got)
	}
	x.waitAll(t)
	if n := x.count(t, `SELECT count(*) FROM runs`); n != 1 {
		t.Errorf("%d runs, want exactly one", n)
	}
	if n := x.count(t, `SELECT count(*) FROM run_approvals WHERE id = ? AND status = 'approved' AND run_id IS NOT NULL`, appID); n != 1 {
		t.Errorf("the request is not approved with its one run")
	}
}

type asyncAnswer struct {
	status int
	body   string
	err    error
}

// async makes a call as the person acting now, from another goroutine.
func (x *approvalAPI) async(method, path, body string) <-chan asyncAnswer {
	out := make(chan asyncAnswer, 1)
	req, err := http.NewRequest(method, x.ts.URL+path, strings.NewReader(body))
	if err != nil {
		out <- asyncAnswer{err: err}
		return out
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(actAsHeader, fmt.Sprint(x.as.id.Load()))
	go func() {
		resp, err := x.ts.Client().Do(req)
		if err != nil {
			out <- asyncAnswer{err: err}
			return
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		out <- asyncAnswer{status: resp.StatusCode, body: string(b), err: err}
	}()
	return out
}

func wantAnswer(t *testing.T, what string, ch <-chan asyncAnswer, status int) string {
	t.Helper()
	select {
	case a := <-ch:
		if a.err != nil {
			t.Fatalf("%s: %v", what, a.err)
		}
		if a.status != status {
			t.Fatalf("%s: %d %s, want %d", what, a.status, a.body, status)
		}
		return a.body
	case <-time.After(60 * time.Second):
		t.Fatalf("%s did not answer", what)
	}
	return ""
}

// Run with -race: a
// schedule save while a person's sync is between its sync and its reads.
// The save waits for the sync's locks without holding the database, so
// another write goes straight through, and both calls succeed, the save
// binding the commit just synced. Then the other way round: a sync while a
// schedule save's capture is copying files.
func TestRepairScheduleSaveDuringASlowSync(t *testing.T) {
	x := newApprovalAPI(t)
	x.actAs(t, "owner")
	commitTo(t, x.pack, map[string]string{"B-ONLY.txt": "b"})
	release := make(chan struct{})
	entered := make(chan struct{})
	x.srv.afterRepoSync = func() {
		close(entered)
		<-release
	}
	synced := x.async("POST", "/api/projects/1/repositories/1/sync", `{}`)
	<-entered
	saved := x.async("POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", x.task),
		fmt.Sprintf(`{"name": "During the sync", "cron_expr": "@daily", "server_ids": [%d], "values": {"message": "m"}}`, x.server))
	time.Sleep(300 * time.Millisecond)
	select {
	case a := <-saved:
		t.Fatalf("the save did not wait for the sync's reads: %d %s", a.status, a.body)
	default:
	}
	start := time.Now()
	x.want(t, "POST", "/api/projects/1/environments", `{"name": "Lab"}`, http.StatusCreated)
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("a write waited %v behind the waiting save", d)
	}
	close(release)
	wantAnswer(t, "the sync", synced, http.StatusOK)
	body := wantAnswer(t, "the save", saved, http.StatusCreated)
	x.srv.afterRepoSync = nil
	if strings.Contains(body, "SQLITE_BUSY") || strings.Contains(body, "database is locked") {
		t.Errorf("the save met a busy database: %s", body)
	}
	app := x.approval(t, int64(x.count(t, `SELECT max(id) FROM run_approvals`)))
	if app["commit"] != x.commitOf(t) || app["status"] != "pending" {
		t.Errorf("the save's request = %v, want pending at the commit just synced %s", app, x.commitOf(t))
	}

	// A sync while a save's capture copies files.
	commitTo(t, x.pack, map[string]string{"C-ONLY.txt": "c"})
	x.want(t, "POST", "/api/projects/1/repositories/1/sync", `{}`, http.StatusOK)
	commitTo(t, x.pack, map[string]string{"D-ONLY.txt": "d"})
	copying := make(chan struct{})
	letGo := make(chan struct{})
	var once sync.Once
	x.revs.SetAfterExport(func() {
		once.Do(func() { close(copying) })
		<-letGo
	})
	saved = x.async("POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", x.task),
		fmt.Sprintf(`{"name": "During the copy", "cron_expr": "@daily", "server_ids": [%d], "values": {"message": "n"}}`, x.server))
	<-copying
	synced = x.async("POST", "/api/projects/1/repositories/1/sync", `{}`)
	start = time.Now()
	x.want(t, "POST", "/api/projects/1/environments", `{"name": "Lab 2"}`, http.StatusCreated)
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("a write waited %v behind the capture's copy", d)
	}
	close(letGo)
	wantAnswer(t, "the save during the copy", saved, http.StatusCreated)
	wantAnswer(t, "the sync during the copy", synced, http.StatusOK)
	x.revs.SetAfterExport(nil)
}

// Unprotected behaviour does not change: a run and a schedule on a server outside any protected environment work
// as before: no request, no snapshot, no hold, nothing bound.
func TestRepairUnprotectedRunsAndSchedulesAreUnbound(t *testing.T) {
	x := newApprovalAPI(t)
	x.actAs(t, "owner")
	lab := x.want(t, "POST", "/api/projects/1/environments", `{"name": "Lab"}`, http.StatusCreated)
	srv := x.want(t, "POST", "/api/projects/1/servers", fmt.Sprintf(`{"name": "lab-machine", "connection": "local", "environment_id": %d}`, id(lab["id"])), http.StatusCreated)
	labServer := id(srv["id"])

	x.actAs(t, "requester")
	run := x.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/runs", x.task),
		fmt.Sprintf(`{"values": {"message": "plain"}, "server_ids": [%d]}`, labServer), http.StatusAccepted)
	if got := x.waitRun(t, id(run["id"])); got["status"] != "succeeded" {
		t.Fatalf("run = %v", got)
	}

	x.actAs(t, "owner")
	sch := x.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", x.task),
		fmt.Sprintf(`{"name": "Lab nightly", "cron_expr": "@daily", "server_ids": [%d], "values": {"message": "lab"}}`, labServer), http.StatusCreated)
	// docs/api-slice-7.md: a schedule that needs no approval says not_needed.
	if a, _ := sch["approval"].(obj); a == nil || a["status"] != "not_needed" || a["approval_id"] != nil || sch["next_run_at"] == nil || sch["hold_reason"] != "" {
		t.Errorf("unprotected schedule = %v, want approval not_needed, a next start and no hold", sch)
	}
	schID := id(sch["id"])
	x.due(t, schID)
	if got := x.waitRun(t, x.lastRun(t, schID)); got["status"] != "succeeded" {
		t.Fatalf("scheduled run = %v", got)
	}
	x.waitAll(t)
	if n := x.count(t, `SELECT count(*) FROM run_approvals`); n != 0 {
		t.Errorf("%d requests for unprotected work, want none", n)
	}
	if n := x.count(t, `SELECT count(*) FROM revision_snapshots`); n != 0 {
		t.Errorf("%d snapshots for unprotected work, want none", n)
	}
	if n := x.count(t, `SELECT count(*) FROM revision_holds`); n != 0 {
		t.Errorf("%d holds left", n)
	}
	if n := x.count(t, `SELECT count(*) FROM runs WHERE approval_id IS NULL AND revision_role IS NULL AND handed_at IS NULL`); n != 2 {
		t.Errorf("%d unbound runs, want both runs unbound", n)
	}
	if s := x.schedule(t, schID); s["hold_reason"] != "" || s["next_run_at"] == nil || s["approval"].(obj)["status"] != "not_needed" ||
		s["revision"].(obj)["in_force"] != nil {
		t.Errorf("schedule after its start = %v, want unchanged rules", s)
	}
}

// An approver's departure alone does not undo an approval: the person who approved a schedule leaves the
// project and their account is disabled. The schedule still runs the
// approved revision, and the approval and its event still name them.
func TestRepairApproverLeavingKeepsTheApproval(t *testing.T) {
	x := newApprovalAPI(t)
	schID := x.approvedNightly(t)
	approver := x.people["protected"]
	if _, err := x.db.DB().Exec(`DELETE FROM project_members WHERE project_id = 1 AND user_id = ?`, approver); err != nil {
		t.Fatal(err)
	}
	if _, err := x.db.DB().Exec(`UPDATE users SET disabled_at = '2026-12-17T00:00:00Z' WHERE id = ?`, approver); err != nil {
		t.Fatal(err)
	}
	x.due(t, schID)
	if got := x.waitRun(t, x.lastRun(t, schID)); got["status"] != "succeeded" {
		t.Fatalf("run after the approver left = %v", got)
	}
	x.waitAll(t)
	s := x.schedule(t, schID)
	if a := s["approval"].(obj); a["status"] != "approved" || id(a["decided_by"]) != approver || s["hold_reason"] != "" {
		t.Errorf("schedule = %v, want still approved by the person who left", s)
	}
	if n := x.count(t, `SELECT count(*) FROM audit_events WHERE action = 'task.run_approved' AND actor_user_id = ?`, approver); n != 1 {
		t.Errorf("%d approval events by the person who left, want the one kept", n)
	}
}

// recorder keeps every response body the test client reads.
type recorder struct {
	base   http.RoundTripper
	mu     sync.Mutex
	bodies []string
}

func (r *recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := r.base.RoundTrip(req)
	if err != nil {
		return resp, err
	}
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.bodies = append(r.bodies, req.Method+" "+req.URL.Path+" "+string(b))
	r.mu.Unlock()
	resp.Body = io.NopCloser(bytes.NewReader(b))
	return resp, nil
}

// No answer holds a secret, a hash of one or an internal fingerprint: a bound run and a bound schedule
// with a secret credential value. Every answer the API gave on the way is
// scanned for the secret, mangest's data folder, binding internals and any
// 64-character hex string.
func TestRepairNoResponseHoldsSecretsOrDigests(t *testing.T) {
	x := newApprovalAPI(t)
	client := x.ts.Client()
	rec := &recorder{base: client.Transport}
	client.Transport = rec
	t.Cleanup(func() { client.Transport = rec.base })
	const secret = "s3cr3t-REPAIR-8f2-value"

	x.actAs(t, "owner")
	cred := x.want(t, "POST", "/api/projects/1/credentials", fmt.Sprintf(`{"name": "api-token", "kind": "secret", "value": %q}`, secret), http.StatusCreated)
	task := x.want(t, "POST", "/api/projects/1/tasks", `{"repository_id": 1, "playbook": "playbooks/show-values.yml", "name": "Secret task",
		"changes_servers": true, "fields": [{"variable": "message", "label": "Message", "kind": "text", "required": true},
		{"variable": "api_token", "label": "API token", "kind": "credential", "credential_kind": "secret", "required": true}]}`, http.StatusCreated)
	taskID := id(task["id"])
	values := fmt.Sprintf(`{"message": "scan", "api_token": %d}`, id(cred["id"]))

	x.actAs(t, "requester")
	e := x.refused(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/runs", taskID),
		fmt.Sprintf(`{"values": %s, "server_ids": [%d], "confirm_protected": true}`, values, x.server), http.StatusConflict, "approval_required")
	appID := id(e["details"].(obj)["approval_id"])
	out := x.approveAs(t, "protected", appID, http.StatusAccepted)
	runID := id(out["run"].(obj)["id"])
	x.waitRun(t, runID)

	x.actAs(t, "owner")
	sch := x.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", taskID),
		fmt.Sprintf(`{"name": "Secret nightly", "cron_expr": "@daily", "server_ids": [%d], "values": %s}`, x.server, values), http.StatusCreated)
	schID := id(sch["id"])
	x.approveAs(t, "protected", id(sch["approval"].(obj)["approval_id"]), http.StatusOK)
	x.due(t, schID)
	schedRun := x.lastRun(t, schID)
	x.waitRun(t, schedRun)
	x.waitAll(t)

	for _, who := range []string{"owner", "protected", "viewer"} {
		x.actAs(t, who)
		for _, path := range []string{
			"/api/projects/1/approvals", "/api/projects/1/approvals?status=approved",
			"/api/projects/1/review-queue", "/api/projects/1/schedules", "/api/projects/1/runs",
			fmt.Sprintf("/api/projects/1/runs/%d", runID), fmt.Sprintf("/api/projects/1/runs/%d/evidence", runID),
			fmt.Sprintf("/api/projects/1/runs/%d/evidence", schedRun), fmt.Sprintf("/api/projects/1/approvals/%d/review", appID),
			"/api/projects/1/events", fmt.Sprintf("/api/projects/1/runs/%d/output?format=text", runID),
		} {
			call(t, x.ts, "GET", path, "")
		}
	}

	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.bodies) < 20 {
		t.Fatalf("only %d answers recorded", len(rec.bodies))
	}
	hex64 := regexp.MustCompile(`[0-9a-f]{64}`)
	for _, b := range rec.bodies {
		for _, bad := range []string{secret, x.data, "binding_json", "binding_key", "live_binding_key"} {
			if strings.Contains(b, bad) {
				t.Errorf("an answer holds %q: %.300s", bad, b)
			}
		}
		if h := hex64.FindString(b); h != "" {
			t.Errorf("an answer holds a 64-character hex string %s: %.300s", h, b)
		}
	}
}

// neverAsked makes the nightly schedule while env 1 needs no approval,
// then switches the rule on: the schedule needs approval and was never
// asked for.
func (x *approvalAPI) neverAsked(t *testing.T) int64 {
	t.Helper()
	x.actAs(t, "owner")
	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"require_approval": false}`, http.StatusOK)
	sch := x.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", x.task),
		fmt.Sprintf(`{"name": "Nightly", "cron_expr": "@daily", "server_ids": [%d], "values": {"message": "night"}}`, x.server), http.StatusCreated)
	if a, _ := sch["approval"].(obj); a == nil || a["approval_id"] != nil {
		t.Fatalf("the schedule asked for approval while none was needed: %v", sch)
	}
	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"require_approval": true}`, http.StatusOK)
	if n := x.count(t, `SELECT count(*) FROM task_schedules WHERE id = ? AND approval_id IS NULL`, id(sch["id"])); n != 1 {
		t.Fatalf("the rule switched on made a request")
	}
	return id(sch["id"])
}

// A pause or a new name captures nothing, so it
// never makes a request, even for a schedule that needs approval and was
// never asked for. A pause is the emergency stop: it always saves.
func TestRepairPauseAndRenameNeverAsk(t *testing.T) {
	x := newApprovalAPI(t)
	schID := x.neverAsked(t)
	before := x.count(t, `SELECT count(*) FROM run_approvals`)
	path := fmt.Sprintf("/api/projects/1/schedules/%d", schID)
	if s := x.want(t, "PATCH", path, `{"name": "Renamed"}`, http.StatusOK); s["name"] != "Renamed" {
		t.Errorf("rename = %v", s)
	}
	s := x.want(t, "PATCH", path, `{"enabled": false}`, http.StatusOK)
	if s["enabled"] != false || s["next_run_at"] != nil {
		t.Errorf("pause = %v, want off with no next start", s)
	}
	if n := x.count(t, `SELECT count(*) FROM run_approvals`); n != before {
		t.Errorf("%d requests made by a pause or a rename, want none", n-before)
	}
	// Turning it on again does ask.
	s = x.want(t, "PATCH", path, `{"enabled": true}`, http.StatusOK)
	if a := s["approval"].(obj); a["status"] != "pending" || a["approval_id"] == nil || s["next_run_at"] != nil {
		t.Errorf("turned on again = %v, want a pending request and no next start", s)
	}
}

// A cleared approval is never shown as approved.
// The rule switched off clears the revision in force; switched on again,
// nothing is approved for the schedule, and a pause says the same.
func TestRepairClearedApprovalIsNotShownApproved(t *testing.T) {
	x := newApprovalAPI(t)
	schID := x.approvedNightly(t)
	x.actAs(t, "owner")
	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"require_approval": false}`, http.StatusOK)
	if s := x.schedule(t, schID); s["approval"].(obj)["status"] != "not_needed" || s["revision"].(obj)["in_force"] != nil {
		t.Fatalf("rule off: %v, want not_needed with nothing in force", s)
	}
	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"require_approval": true}`, http.StatusOK)
	s := x.schedule(t, schID)
	if a := s["approval"].(obj); a["status"] == "approved" || a["approval_id"] != nil || s["revision"].(obj)["in_force"] != nil {
		t.Errorf("rule on again: %v, want nothing shown approved", s)
	}

	paused := x.approvedNightly(t)
	x.actAs(t, "owner")
	x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/schedules/%d", paused), `{"enabled": false}`, http.StatusOK)
	if a := x.schedule(t, paused)["approval"].(obj); a["status"] == "approved" {
		t.Errorf("paused: approval = %v, want nothing shown approved after the pause cleared it", a)
	}
}

// Request-review asks again only for a schedule
// that cannot start as it is. One running its approved revision, or one
// that needs no approval, is refused with nothing changed.
func TestRepairRequestReviewRefusesARunningSchedule(t *testing.T) {
	x := newApprovalAPI(t)
	schID := x.approvedNightly(t)
	x.actAs(t, "admin")
	before := jsonText(x.schedule(t, schID))
	requests := x.count(t, `SELECT count(*) FROM run_approvals`)
	x.refused(t, "POST", fmt.Sprintf("/api/projects/1/schedules/%d/request-review", schID), `{}`, http.StatusConflict, "schedule_not_held")
	if after := jsonText(x.schedule(t, schID)); after != before {
		t.Errorf("a refused request-review changed the schedule:\n%s\n%s", before, after)
	}

	lab := x.want(t, "POST", "/api/projects/1/environments", `{"name": "Lab"}`, http.StatusCreated)
	srv := x.want(t, "POST", "/api/projects/1/servers", fmt.Sprintf(`{"name": "lab-machine", "connection": "local", "environment_id": %d}`, id(lab["id"])), http.StatusCreated)
	x.actAs(t, "owner")
	plain := x.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", x.task),
		fmt.Sprintf(`{"name": "Lab nightly", "cron_expr": "@daily", "server_ids": [%d], "values": {"message": "lab"}}`, id(srv["id"])), http.StatusCreated)
	x.actAs(t, "admin")
	x.refused(t, "POST", fmt.Sprintf("/api/projects/1/schedules/%d/request-review", id(plain["id"])), `{}`, http.StatusConflict, "approval_not_needed")
	if s := x.schedule(t, id(plain["id"])); s["next_run_at"] == nil || s["approval"].(obj)["status"] != "not_needed" || s["hold_reason"] != "" {
		t.Errorf("unprotected schedule after a refused request-review = %v, want unchanged", s)
	}
	if n := x.count(t, `SELECT count(*) FROM run_approvals`); n != requests {
		t.Errorf("%d requests made by refused request-reviews, want none", n-requests)
	}
}

// A request-review whose capture fails changes
// nothing: a recovery or legacy hold keeps its reason and its request.
// Once the sync is complete, the same call makes a fresh request and the
// hold becomes awaiting_approval, in one transaction.
func TestRepairRequestReviewKeepsTheHoldWhenNoRequestIsMade(t *testing.T) {
	for _, reason := range []string{"uncertain_state", "run_stopped", "legacy_approval"} {
		t.Run(reason, func(t *testing.T) {
			x := newApprovalAPI(t)
			schID := x.approvedNightly(t)
			if _, err := x.db.DB().Exec(`UPDATE task_schedules SET hold_reason = ?, in_force_approval_id = NULL, next_run_at = NULL WHERE id = ?`,
				reason, schID); err != nil {
				t.Fatal(err)
			}
			if _, err := x.db.DB().Exec(`UPDATE repositories SET inputs_commit = '' WHERE id = 1`); err != nil {
				t.Fatal(err)
			}
			x.actAs(t, "admin")
			before := jsonText(x.schedule(t, schID))
			requests := x.count(t, `SELECT count(*) FROM run_approvals`)
			path := fmt.Sprintf("/api/projects/1/schedules/%d/request-review", schID)
			x.refused(t, "POST", path, `{}`, http.StatusConflict, "sync_incomplete")
			if after := jsonText(x.schedule(t, schID)); after != before {
				t.Errorf("a request-review with no request changed the schedule:\n%s\n%s", before, after)
			}
			if n := x.count(t, `SELECT count(*) FROM run_approvals`); n != requests {
				t.Errorf("%d requests made, want none", n-requests)
			}

			if _, err := x.db.DB().Exec(`UPDATE repositories SET inputs_commit = commit_hash WHERE id = 1`); err != nil {
				t.Fatal(err)
			}
			s := x.want(t, "POST", path, `{}`, http.StatusOK)
			if a := s["approval"].(obj); s["hold_reason"] != "awaiting_approval" || a["status"] != "pending" || a["approval_id"] == nil {
				t.Errorf("after a request-review that asked = %v, want awaiting a pending request", s)
			}
		})
	}
}

// otherInventory connects a second repository whose followed file lists
// web-1 in the guarded environment, and returns the repository, web-1 and
// the commit mangest has of it.
func (x *approvalAPI) otherInventory(t *testing.T, lab string) (string, int64, int64, string) {
	t.Helper()
	invRepo := copyRepo(t, filepath.Join("..", "..", "examples", "sample-repo-3"), map[string]string{"inventories/lab.ini": lab})
	x.actAs(t, "owner")
	inv := x.want(t, "POST", "/api/projects/1/repositories", connectBody("inv", invRepo), http.StatusCreated)
	invID := id(inv["id"])
	x.want(t, "POST", "/api/projects/1/inventory-sources", fmt.Sprintf(`{"repository_id": %d, "path": "inventories/lab.ini", "environment_id": 1}`, invID), http.StatusCreated)
	web1 := int64(x.count(t, `SELECT id FROM servers WHERE name = 'web-1' AND in_inventory = 1`))
	var commit string
	if err := x.db.DB().QueryRow(`SELECT commit_hash FROM repositories WHERE id = ?`, invID).Scan(&commit); err != nil {
		t.Fatal(err)
	}
	return invRepo, invID, web1, commit
}

// A request on a server of
// a followed file in another repository binds that repository's commit
// and snapshot. A change of that file after the request never reaches the
// approved run, which reads the file from the snapshot.
func TestRepairBoundInventoryFromAnotherRepository(t *testing.T) {
	x := newApprovalAPI(t)
	lab := "[web]\nweb-1\n\n[all:vars]\nansible_connection=local\n"
	invRepo, invID, web1, invA := x.otherInventory(t, lab)

	x.actAs(t, "requester")
	e := x.refused(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/runs", x.task),
		fmt.Sprintf(`{"values": {"message": "from A"}, "server_ids": [%d], "confirm_protected": true}`, web1), http.StatusConflict, "approval_required")
	appID := id(e["details"].(obj)["approval_id"])
	x.actAs(t, "owner")
	other, _ := x.approval(t, appID)["revision"].(obj)["other_inventory"].(obj)
	if other == nil || id(other["repository_id"]) != invID || other["commit"] != invA || other["path"] != "inventories/lab.ini" {
		t.Fatalf("other_inventory = %v, want repository %d at %s", other, invID, invA)
	}

	commitTo(t, invRepo, map[string]string{"inventories/lab.ini": lab + "level=from-B\n"})
	x.want(t, "POST", fmt.Sprintf("/api/projects/1/repositories/%d/sync", invID), `{}`, http.StatusOK)
	out := x.approveAs(t, "admin", appID, http.StatusAccepted)
	runID := id(out["run"].(obj)["id"])
	run := x.waitRun(t, runID)
	if run["status"] != "succeeded" || id(run["inventory_repository_id"]) != invID || run["inventory_commit"] != invA {
		t.Fatalf("run = %v, want succeeded with repository %d's inventory at %s", run, invID, invA)
	}
	b, err := os.ReadFile(filepath.Join(x.runs.ArtifactsDir(runID), "web-1.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "from-B") || !strings.Contains(string(b), "from A") {
		t.Errorf("the run wrote %q: it read the other repository's newer file", b)
	}
}

// The other repository's inventory snapshot is checked like
// the main one. A changed file in it stops the run before Ansible.
func TestRepairDamagedOtherInventorySnapshotRunsNothing(t *testing.T) {
	x := newApprovalAPI(t)
	_, _, web1, invA := x.otherInventory(t, "[web]\nweb-1\n\n[all:vars]\nansible_connection=local\n")
	x.actAs(t, "requester")
	e := x.refused(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/runs", x.task),
		fmt.Sprintf(`{"values": {"message": "from A"}, "server_ids": [%d], "confirm_protected": true}`, web1), http.StatusConflict, "approval_required")
	appID := id(e["details"].(obj)["approval_id"])
	x.damageSnapshot(t, invA)
	x.actAs(t, "admin")
	x.refused(t, "POST", x.approvePath(appID), x.reviewedBody(t, appID), http.StatusConflict, "revision_unavailable")
	x.waitAll(t)
	if n := x.count(t, `SELECT count(*) FROM runs WHERE handed_at IS NOT NULL`); n != 0 {
		t.Errorf("%d runs handed to Ansible with a damaged inventory snapshot, want none", n)
	}
	if n := x.count(t, `SELECT count(*) FROM revision_snapshots WHERE commit_hash = ? AND state = 'damaged'`, invA); n != 1 {
		t.Errorf("the other repository's snapshot is not marked damaged")
	}
}
