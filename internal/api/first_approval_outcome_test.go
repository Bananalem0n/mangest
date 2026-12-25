package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// docs/api-execution.md, 13 and 22: a first approval, or
// a fresh one after a hold, that is not verified yet and whose start does
// not succeed after it was handed to Ansible holds the schedule, like a
// candidate's. Zero recorded changes is no evidence that nothing changed.

// changeNothingThenFail reports no change, then fails, after the handoff.
const changeNothingThenFail = `- name: Change nothing, then fail
  hosts: all
  gather_facts: false
  tasks:
    - name: A command that reports no change
      ansible.builtin.command: "true"
      changed_when: false
    - name: Then fail
      ansible.builtin.fail:
        msg: the first approval failed
`

// heldUncertain fails the test unless schID is held for recovery with
// uncertain_state, nothing in force and no fallback; just held, with no next
// start either (a later skipped start moves the next one on, and skips it).
func (x *approvalAPI) heldUncertain(t *testing.T, schID int64, when string, justHeld bool) {
	t.Helper()
	s := x.schedule(t, schID)
	rev := s["revision"].(obj)
	if s["hold_reason"] != "uncertain_state" || s["approval"].(obj)["status"] != "held" || (justHeld && s["next_run_at"] != nil) ||
		rev["in_force"] != nil || rev["fallback"] != nil || rev["running_fallback"] == true ||
		!strings.Contains(fmt.Sprint(s["hold_message"]), "Check the servers") {
		t.Errorf("%s: schedule = %v, want held uncertain_state with nothing in force", when, s)
	}
}

func TestFirstApprovalFailedAfterHandoffHolds(t *testing.T) {
	x := newApprovalAPI(t)
	x.pushPlaybook(t, changeNothingThenFail)
	schID, appID := x.nightly(t)
	x.approveAs(t, "protected", appID, http.StatusOK)
	if v := x.schedule(t, schID)["revision"].(obj)["in_force"].(obj)["verified"]; v != false {
		t.Fatalf("a first approval before any start: verified = %v, want false", v)
	}
	x.due(t, schID)
	first := x.lastRun(t, schID)
	if run := x.waitRun(t, first); run["status"] != "failed" {
		t.Fatalf("first run = %v, want failed", run)
	}
	x.waitAll(t)
	if n := x.count(t, `SELECT count(*) FROM runs WHERE id = ? AND handed_at IS NOT NULL AND revision_role = 'approved'`, first); n != 1 {
		t.Fatalf("the first run was not handed as the approved revision")
	}
	x.heldUncertain(t, schID, "after the failed first start", true)
	if n := x.count(t, `SELECT count(*) FROM audit_events WHERE action = 'task.schedule_held' AND actor_user_id IS NULL
		AND actor_name = 'mangest' AND changes_json LIKE '%uncertain_state%'`); n != 1 {
		t.Errorf("%d held events by mangest for uncertain_state, want 1", n)
	}
	if n := x.count(t, `SELECT count(*) FROM audit_events WHERE action = 'task.schedule_fell_back'`); n != 0 {
		t.Errorf("%d fell-back events, want none", n)
	}

	// No rerun at the next start or at a restart; and nothing is asked for
	// by itself.
	runs := x.count(t, `SELECT count(*) FROM runs`)
	x.due(t, schID)
	x.waitAll(t)
	if err := x.sched.ApplyAllOutcomes(t.Context()); err != nil {
		t.Fatal(err)
	}
	x.due(t, schID)
	x.waitAll(t)
	if n := x.count(t, `SELECT count(*) FROM runs`); n != runs {
		t.Errorf("%d runs, want %d: a held first approval ran again", n, runs)
	}
	x.heldUncertain(t, schID, "after later starts and a restart", false)
	if n := x.count(t, `SELECT count(*) FROM run_approvals WHERE schedule_id = ? AND status = 'pending'`, schID); n != 0 {
		t.Errorf("%d pending requests: an uncertain hold waits for an admin to ask", n)
	}
	if a := x.approval(t, appID); a["status"] != "approved" {
		t.Errorf("the approval = %v, want kept approved for the audit, though no longer in force", a)
	}

	// Only an admin's request-review ends it. A fresh approval after the hold
	// that fails after the handoff holds again.
	x.actAs(t, "admin")
	s := x.want(t, "POST", fmt.Sprintf("/api/projects/1/schedules/%d/request-review", schID), `{}`, http.StatusOK)
	if s["hold_reason"] != "awaiting_approval" {
		t.Fatalf("after request-review = %v, want awaiting a fresh review", s)
	}
	fresh := id(s["approval"].(obj)["approval_id"])
	x.approveAs(t, "protected", fresh, http.StatusOK)
	x.due(t, schID)
	second := x.lastRun(t, schID)
	if second == first {
		t.Fatal("the fresh approval did not start")
	}
	if run := x.waitRun(t, second); run["status"] != "failed" {
		t.Fatalf("fresh run = %v, want failed", run)
	}
	x.waitAll(t)
	x.heldUncertain(t, schID, "after the failed fresh start", true)
	runs = x.count(t, `SELECT count(*) FROM runs`)
	x.due(t, schID)
	x.waitAll(t)
	if n := x.count(t, `SELECT count(*) FROM runs`); n != runs {
		t.Errorf("a held fresh approval ran again")
	}

	// Pausing and turning it on again is an admin asking again (6.3): a
	// fresh request, never the failed approval put back, and nothing runs.
	x.actAs(t, "owner")
	path := fmt.Sprintf("/api/projects/1/schedules/%d", schID)
	x.want(t, "PATCH", path, `{"enabled": false}`, http.StatusOK)
	x.want(t, "PATCH", path, `{"enabled": true}`, http.StatusOK)
	x.due(t, schID)
	x.waitAll(t)
	if n := x.count(t, `SELECT count(*) FROM runs`); n != runs {
		t.Errorf("a resumed schedule ran its failed approval again")
	}
	s = x.schedule(t, schID)
	if s["hold_reason"] != "awaiting_approval" || s["revision"].(obj)["in_force"] != nil || s["next_run_at"] != nil ||
		id(s["approval"].(obj)["approval_id"]) == fresh {
		t.Errorf("after a resume = %v, want a fresh request with nothing in force", s)
	}
}

// The intermittent failure of TestFirstApprovalFailedAfterHandoffHolds: a
// run's end is committed before the runs service calls onFinished, which
// takes the schedule's outcome into account in a transaction of its own
// (Server.New). In between, the run reads as failed and nothing as running,
// all waitAll looked for, while the schedule is not held yet. Here that
// outcome is held back, so the window stays open until released: waitAll
// must not count the run as ended before the service is done with it.
func TestWaitAllWaitsUntilARunsEndIsTakenIntoAccount(t *testing.T) {
	x := newApprovalAPI(t)
	x.pushPlaybook(t, changeNothingThenFail)
	schID, appID := x.nightly(t)
	x.approveAs(t, "protected", appID, http.StatusOK)
	// The schedule's part of the callback Server.New sets, held back.
	ending := make(chan int64, 1)
	taken := make(chan error, 1)
	release := make(chan struct{})
	var once sync.Once
	let := func() { once.Do(func() { close(release) }) }
	t.Cleanup(let) // before newApprovalAPI's waitAll
	x.runs.SetOnFinished(func(id int64) {
		ending <- id
		<-release
		taken <- x.sched.ApplyRunOutcome(context.Background(), id)
	})
	x.due(t, schID)
	first := x.lastRun(t, schID)
	if got := <-ending; got != first {
		t.Fatalf("run %d ended, want %d", got, first)
	}
	if run := x.want(t, "GET", fmt.Sprintf("/api/projects/1/runs/%d", first), "", http.StatusOK); run["status"] != "failed" {
		t.Fatalf("the run = %v, want failed", run)
	}
	if s := x.schedule(t, schID); s["hold_reason"] != "" || s["approval"].(obj)["status"] != "approved" {
		t.Fatalf("schedule = %v, want the run's end not taken into account yet", s)
	}
	if x.ended(t) {
		t.Errorf("waitAll counts the run as ended while its end is still being taken into account")
	}
	let()
	x.waitAll(t)
	select {
	case err := <-taken:
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("waitAll returned before the run's end was taken into account")
	}
	x.heldUncertain(t, schID, "after waitAll", true)
}

// Every way the latest start of an approval not verified yet can end,
// taken into account at mangest's start (ApplyAllOutcomes) and again at the
// next start: only a handed failure and a person's stop hold. A clean
// failure before the handoff keeps the revision in force for the next
// start, as before; a success verifies it.
func TestFirstApprovalOutcomeTable(t *testing.T) {
	for _, c := range []struct {
		name, status, message string
		handed                bool
		wantHold              string
	}{
		{"failed after the handoff", "failed", "One server failed.", true, "uncertain_state"},
		{"timed out after the handoff", "timed_out", "", true, "uncertain_state"},
		{"restarted after the handoff", "failed", "mangest restarted", true, "uncertain_state"},
		{"stopped by a person after the handoff", "cancelled", "Cancelled by a person.", true, "run_stopped"},
		{"stopped by a person before the handoff", "cancelled", "Cancelled by a person.", false, "run_stopped"},
		{"refused at the last guard", "cancelled", handoffRefusedMessage, false, ""},
		{"failed before the handoff", "failed", "the playbook is missing", false, ""},
		{"succeeded", "succeeded", "", true, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newApprovalAPI(t)
			schID, appID := x.nightly(t)
			x.approveAs(t, "protected", appID, http.StatusOK)
			x.due(t, schID)
			x.waitRun(t, x.lastRun(t, schID))
			x.waitAll(t)
			// That start, recorded instead as each way it can end, with the
			// approval not verified yet.
			runID := x.lastRun(t, schID)
			var handed any
			if c.handed {
				handed = "2026-12-17T00:00:00Z"
			}
			if _, err := x.db.DB().Exec(`UPDATE runs SET status = ?, message = ?, handed_at = ? WHERE id = ? AND revision_role = 'approved'`,
				c.status, c.message, handed, runID); err != nil {
				t.Fatal(err)
			}
			if _, err := x.db.DB().Exec(`UPDATE task_schedules SET in_force_verified = 0 WHERE id = ?`, schID); err != nil {
				t.Fatal(err)
			}
			if err := x.sched.ApplyAllOutcomes(t.Context()); err != nil {
				t.Fatal(err)
			}
			s := x.schedule(t, schID)
			if s["hold_reason"] != c.wantHold {
				t.Errorf("hold_reason = %v, want %q", s["hold_reason"], c.wantHold)
			}
			in, _ := s["revision"].(obj)["in_force"].(obj)
			if c.wantHold != "" {
				if in != nil || s["next_run_at"] != nil {
					t.Errorf("schedule = %v, want held with nothing in force", s)
				}
				if n := x.count(t, `SELECT count(*) FROM audit_events WHERE action = 'task.schedule_held' AND actor_name = 'mangest' AND changes_json LIKE ?`,
					"%"+c.wantHold+"%"); n != 1 {
					t.Errorf("%d held events for %s, want 1", n, c.wantHold)
				}
			} else if in == nil || id(in["approval_id"]) != appID || in["verified"] != (c.status == "succeeded") || s["next_run_at"] == nil {
				t.Errorf("schedule = %v, want the approval still in force, verified %t", s, c.status == "succeeded")
			}
			before := jsonText(s)
			if err := x.sched.ApplyAllOutcomes(t.Context()); err != nil {
				t.Fatal(err)
			}
			if after := jsonText(x.schedule(t, schID)); after != before {
				t.Errorf("a second look changed the schedule:\n%s\n%s", before, after)
			}
			// The next start: a held schedule runs nothing; otherwise it runs.
			n := x.count(t, `SELECT count(*) FROM runs`)
			x.due(t, schID)
			x.waitAll(t)
			want := n
			if c.wantHold == "" {
				want = n + 1
			}
			if got := x.count(t, `SELECT count(*) FROM runs`); got != want {
				t.Errorf("%d runs after the next start, want %d", got, want)
			}
		})
	}
}

// An approval not verified yet whose earlier start is still running does
// not start again: if that start then fails after the handoff, a second
// start would be the schedule's latest and hide it.
func TestFirstApprovalNotStartedTwiceWhileItsOutcomeIsUnknown(t *testing.T) {
	x := newApprovalAPI(t)
	schID, appID := x.nightly(t)
	x.approveAs(t, "protected", appID, http.StatusOK)
	x.due(t, schID)
	x.waitRun(t, x.lastRun(t, schID))
	x.waitAll(t)
	earlier := x.lastRun(t, schID)
	if _, err := x.db.DB().Exec(`UPDATE runs SET status = 'running' WHERE id = ?`, earlier); err != nil {
		t.Fatal(err)
	}
	if _, err := x.db.DB().Exec(`UPDATE task_schedules SET in_force_verified = 0 WHERE id = ?`, schID); err != nil {
		t.Fatal(err)
	}
	n := x.count(t, `SELECT count(*) FROM runs`)
	x.due(t, schID)
	if got := x.count(t, `SELECT count(*) FROM runs`); got != n {
		t.Errorf("a second start of the unverified approval ran while the first was running")
	}
	if r := fmt.Sprint(x.schedule(t, schID)["last_skip_reason"]); !strings.Contains(r, "still running") {
		t.Errorf("last_skip_reason = %q", r)
	}
	if _, err := x.db.DB().Exec(`UPDATE runs SET status = 'succeeded' WHERE id = ?`, earlier); err != nil {
		t.Fatal(err)
	}
}
