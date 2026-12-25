package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	"mangest/internal/ansible"
	"mangest/internal/runs"
)

// Acceptance: with the stop of what an earlier mangest left running made
// to fail, the run stays running, its server answers server_busy, and
// health lists the run in stuck_runs with status degraded. Cancel tries
// again at once, and ends the run once the stop works.
func TestStuckRunInHealthAndCancel(t *testing.T) {
	var fail atomic.Bool
	var calls atomic.Int32
	fail.Store(true)
	a := newRunsAPIWith(t, func(c *runs.Config) {
		c.StopLeft = func(id ansible.Identity) (ansible.Identity, bool, error) {
			calls.Add(1)
			if fail.Load() {
				return id, true, errors.New("the processes are still running")
			}
			return id, true, nil
		}
	})
	ctx := context.Background()
	res, err := a.db.DB().ExecContext(ctx, `INSERT INTO runs (repository_id, playbook, arguments_json, dry_run,
		tags_json, skip_tags_json, timeout_seconds, status, reason, message, notes_json, commit_hash,
		used_last_commit, ansible_version, started_by, started_at, finished_at, exit_code)
		VALUES (1, 'playbooks/ping.yml', '{}', 0, '[]', '[]', 1800, 'running', NULL, '', '[]', 'abc', 0, '2.21.0',
		'admin', '2026-12-06T00:00:00Z', NULL, NULL)`)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	if _, err := a.db.DB().ExecContext(ctx, `INSERT INTO run_servers (run_id, position, server_id, server_name)
		VALUES (?, 0, 1, 'this-machine')`, id); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(ansible.Identity{Pid: 4242, Pgid: 4242, Started: "1.000000", Boot: "b"})
	if err := os.MkdirAll(a.runs.Dir(id), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.runs.Dir(id), "ansible.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := a.runs.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	if ended, err := a.runs.Recover(ctx); err != nil || len(ended) != 0 {
		t.Fatalf("Recover = %v, %v; want nothing ended", ended, err)
	}

	h, _ := getHealth(t, a.ts.URL)
	if h.Status != "degraded" || !slices.Equal(h.StuckRuns, []int64{id}) {
		t.Errorf("health %+v, want status degraded and stuck_runs [%d]", h, id)
	}
	path := fmt.Sprintf("/api/runs/%d", id)
	if run := decodeRun(t, call(t, a.ts, "GET", path, "").body); run.Status != "running" {
		t.Errorf("run %+v, want it still running", run)
	}
	wantError(t, a.start(t, `{"repository_id": 1, "playbook": "playbooks/ping.yml", "server_ids": [1]}`),
		http.StatusConflict, "server_busy")

	before := calls.Load()
	r := call(t, a.ts, "POST", path+"/cancel", "")
	if r.status != http.StatusAccepted || decodeRun(t, r.body).Status != "running" {
		t.Errorf("cancel: %d %s, want 202 with the run, still running", r.status, r.body)
	}
	if calls.Load() != before+1 {
		t.Errorf("cancel tried %d times, want once", calls.Load()-before)
	}

	fail.Store(false)
	r = call(t, a.ts, "POST", path+"/cancel", "")
	if r.status != http.StatusAccepted {
		t.Fatalf("cancel: %d %s, want 202", r.status, r.body)
	}
	if run := decodeRun(t, r.body); run.Status != "failed" || run.Reason == nil || *run.Reason != "restarted" {
		t.Errorf("cancel answered %s, want the run failed with reason restarted", r.body)
	}
	if h, _ := getHealth(t, a.ts.URL); len(h.StuckRuns) != 0 {
		t.Errorf("health %+v, want no stuck run", h)
	}
	wantError(t, call(t, a.ts, "POST", path+"/cancel", ""), http.StatusConflict, "run_not_running")
}
