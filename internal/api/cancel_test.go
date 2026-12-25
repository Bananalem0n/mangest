package api

import (
	"net/http"
	"testing"
)

// Cancel answers 202 with the run, still running; the run then ends
// cancelled. Cancel on a run that ended answers run_not_running.
func TestCancelRun(t *testing.T) {
	a := newRunsAPI(t)
	run := started(t, a.start(t, a.waitBody("[1]")))

	r := call(t, a.ts, "POST", "/api/runs/1/cancel", "")
	if r.status != http.StatusAccepted {
		t.Fatalf("cancel: %d %s, want 202", r.status, r.body)
	}
	if got := decodeRun(t, r.body); got.ID != run.ID || got.Status != "running" {
		t.Errorf("cancel answered %s, want the run, still running", r.body)
	}
	ended := a.wait(t, run.ID)
	if ended.Status != "cancelled" || ended.Reason == nil || *ended.Reason != "cancelled" || ended.Message == "" ||
		ended.FinishedAt == nil || len(ended.Results) != 1 {
		t.Errorf("run %+v, want it cancelled", ended)
	}

	wantError(t, call(t, a.ts, "POST", "/api/runs/1/cancel", ""), http.StatusConflict, "run_not_running")
	wantError(t, call(t, a.ts, "POST", "/api/runs/99/cancel", ""), http.StatusNotFound, "run_not_found")
	wantError(t, call(t, a.ts, "POST", "/api/runs/x/cancel", ""), http.StatusNotFound, "run_not_found")
	wantError(t, call(t, a.ts, "GET", "/api/runs/1/cancel", ""), http.StatusMethodNotAllowed, "method_not_allowed")

	// The server takes a new run.
	next := a.wait(t, started(t, a.start(t, `{"repository_id": 1, "playbook": "playbooks/ping.yml", "server_ids": [1]}`)).ID)
	if next.Status != "succeeded" {
		t.Errorf("the next run %+v, want it succeeded", next)
	}
}
