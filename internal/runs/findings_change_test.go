package runs

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"mangest/internal/repos"
	"mangest/internal/store"
)

type changeCall struct {
	project     int64
	task        int64
	notMet      int
	checkFailed int
	unknown     int
	servers     int
}

type changeRig struct {
	svc   *Service
	st    *store.Store
	calls []changeCall
	next  int64
}

func newChangeRig(t *testing.T) *changeRig {
	t.Helper()
	ctx := context.Background()
	data := t.TempDir()
	st, err := store.Open(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	rs, err := repos.New(st.DB(), repos.Config{DataDir: data})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := New(st.DB(), Config{
		DataDir:        data,
		KnownHostsFile: filepath.Join(data, "known_hosts"),
		Source:         rs,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.wg.Wait)

	const ts = "2026-12-21T00:00:00Z"
	for _, q := range []string{
		`INSERT INTO repositories (id, project_id, name, url, branch, commit_hash, synced_at, created_by, created_at) VALUES (1, 1, 'ops', '/tmp/ops', 'main', 'abc', '` + ts + `', 1, '` + ts + `')`,
		`INSERT INTO tasks (id, project_id, repository_id, playbook, slug, name, created_at, updated_at) VALUES (1, 1, 1, 'check.yml', 'check', 'Check', '` + ts + `', '` + ts + `')`,
		`INSERT INTO servers (id, project_id, environment_id, name, connection, test_json, created_at) VALUES (1, 1, 1, 'srv-1', 'local', 'null', '` + ts + `')`,
		`INSERT INTO servers (id, project_id, environment_id, name, connection, test_json, created_at) VALUES (2, 1, 1, 'srv-2', 'local', 'null', '` + ts + `')`,
	} {
		if _, err := st.DB().ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}

	cr := &changeRig{svc: svc, st: st}
	svc.SetOnStandardChanged(func(project, task int64, notMet, checkFailed, unknown, servers int) {
		cr.calls = append(cr.calls, changeCall{
			project:     project,
			task:        task,
			notMet:      notMet,
			checkFailed: checkFailed,
			unknown:     unknown,
			servers:     servers,
		})
	})
	return cr
}

func (r *changeRig) addRun(t *testing.T, dryRun bool) int64 {
	t.Helper()
	r.next++
	id := r.next
	dry := 0
	if dryRun {
		dry = 1
	}
	const ts = "2026-12-21T01:00:00Z"
	if _, err := r.st.DB().Exec(`INSERT INTO runs
		(id, project_id, repository_id, task_id, task_version, playbook, arguments_json, dry_run, tags_json, skip_tags_json, timeout_seconds, status, message, notes_json, commit_hash, used_last_commit, ansible_version, started_by, started_at, finished_at, confirmed_protected, task_name)
		VALUES (?, 1, 1, 1, 1, 'check.yml', '{}', ?, '[]', '[]', 600, 'succeeded', '', '[]', 'abc', 0, '2.21.4', 'Alex', ?, ?, 0, 'Check')`,
		id, dry, ts, ts); err != nil {
		t.Fatal(err)
	}
	return id
}

func (r *changeRig) addAccepted(t *testing.T, runID, serverID int64, dryRun bool, outcomes ...string) {
	t.Helper()
	dry := 0
	if dryRun {
		dry = 1
	}
	const ts = "2026-12-21T01:00:00Z"
	res, err := r.st.DB().Exec(`INSERT INTO evidence_reports
		(project_id, run_id, task_id, task_version, commit_hash, server_id, server_name, dry_run, observed_at, status, reason, detail, check_id, check_revision, platform, sha256, size_bytes)
		VALUES (1, ?, 1, 1, 'abc', ?, ?, ?, ?, 'accepted', '', '', 'cis-check', 1, '{}', 'deadbeef', 100)`,
		runID, serverID, fmt.Sprintf("srv-%d", serverID), dry, ts)
	if err != nil {
		t.Fatal(err)
	}
	repID, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	for i, oc := range outcomes {
		if _, err := r.st.DB().Exec(`INSERT INTO control_observations (report_id, control_id, outcome, observed, expected)
			VALUES (?, ?, ?, '', '')`, repID, fmt.Sprintf("ctrl-%d", i+1), oc); err != nil {
			t.Fatal(err)
		}
	}
}

func (r *changeRig) addBadReport(t *testing.T, runID, serverID int64, status, reason string) {
	t.Helper()
	const ts = "2026-12-21T01:00:00Z"
	if _, err := r.st.DB().Exec(`INSERT INTO evidence_reports
		(project_id, run_id, task_id, task_version, commit_hash, server_id, server_name, dry_run, observed_at, status, reason, detail, check_id, check_revision, platform, sha256, size_bytes)
		VALUES (1, ?, 1, 1, 'abc', ?, ?, 0, ?, ?, ?, '', '', NULL, '{}', '', 0)`,
		runID, serverID, fmt.Sprintf("srv-%d", serverID), ts, status, reason); err != nil {
		t.Fatal(err)
	}
}

func (r *changeRig) check(t *testing.T, runID int64) {
	t.Helper()
	if err := r.svc.notifyStandardChanged(context.Background(), runID); err != nil {
		t.Fatalf("notifyStandardChanged(%d): %v", runID, err)
	}
}

func TestStandardChangedEightCases(t *testing.T) {
	ctx := context.Background()

	// Case 1: first report with nothing not met -> no call.
	r1 := newChangeRig(t)
	run1 := r1.addRun(t, false)
	r1.addAccepted(t, run1, 1, false, OutcomeMet, OutcomeNotApplicable)
	r1.check(t, run1)
	if len(r1.calls) != 0 {
		t.Fatalf("case 1: got %+v, want no call", r1.calls)
	}

	// Case 2: first report with something not met -> call.
	// Case 3: same counts again -> no call.
	// Case 4: more not met -> call.
	// Case 5: fewer not met -> call.
	// Case 6: all met after some were not -> call with zeroes.
	r := newChangeRig(t)
	c2 := r.addRun(t, false)
	r.addAccepted(t, c2, 1, false, OutcomeNotMet, OutcomeUnknown)
	r.check(t, c2)
	want := changeCall{project: 1, task: 1, notMet: 1, checkFailed: 0, unknown: 1, servers: 1}
	if len(r.calls) != 1 || r.calls[0] != want {
		t.Fatalf("case 2: got %+v, want [%+v]", r.calls, want)
	}

	c3 := r.addRun(t, false)
	r.addAccepted(t, c3, 1, false, OutcomeNotMet, OutcomeUnknown, OutcomeMet)
	r.check(t, c3)
	if len(r.calls) != 1 {
		t.Fatalf("case 3: got %d calls, want 1", len(r.calls))
	}

	// Case 7: refused or missing report -> no call, and does not become previous.
	c7a := r.addRun(t, false)
	r.addBadReport(t, c7a, 1, ReportStatusRejected, ReasonNotValidJSON)
	r.check(t, c7a)
	if len(r.calls) != 1 {
		t.Fatalf("case 7 (rejected): got %d calls, want 1", len(r.calls))
	}
	c7b := r.addRun(t, false)
	r.addBadReport(t, c7b, 1, ReportStatusMissing, "")
	r.check(t, c7b)
	if len(r.calls) != 1 {
		t.Fatalf("case 7 (missing): got %d calls, want 1", len(r.calls))
	}
	// Repeat same counts as c2/c3: must compare against c3, not c7a/c7b, so no call.
	c7c := r.addRun(t, false)
	r.addAccepted(t, c7c, 1, false, OutcomeNotMet, OutcomeUnknown)
	r.check(t, c7c)
	if len(r.calls) != 1 {
		t.Fatalf("case 7 (after rejected/missing): got %d calls, want 1", len(r.calls))
	}

	c4 := r.addRun(t, false)
	r.addAccepted(t, c4, 1, false, OutcomeNotMet, OutcomeNotMet, OutcomeCheckFailed, OutcomeUnknown)
	r.check(t, c4)
	want = changeCall{project: 1, task: 1, notMet: 2, checkFailed: 1, unknown: 1, servers: 1}
	if len(r.calls) != 2 || r.calls[1] != want {
		t.Fatalf("case 4: got %+v, want %+v", r.calls, want)
	}

	c5 := r.addRun(t, false)
	r.addAccepted(t, c5, 1, false, OutcomeNotMet)
	r.check(t, c5)
	want = changeCall{project: 1, task: 1, notMet: 1, checkFailed: 0, unknown: 0, servers: 1}
	if len(r.calls) != 3 || r.calls[2] != want {
		t.Fatalf("case 5: got %+v, want %+v", r.calls, want)
	}

	c6 := r.addRun(t, false)
	r.addAccepted(t, c6, 1, false, OutcomeMet)
	r.check(t, c6)
	want = changeCall{project: 1, task: 1, notMet: 0, checkFailed: 0, unknown: 0, servers: 1}
	if len(r.calls) != 4 || r.calls[3] != want {
		t.Fatalf("case 6: got %+v, want %+v", r.calls, want)
	}

	// Case 8: dry run uses the same rules.
	c8a := r.addRun(t, true)
	r.addAccepted(t, c8a, 1, true, OutcomeNotMet)
	r.check(t, c8a)
	want = changeCall{project: 1, task: 1, notMet: 1, checkFailed: 0, unknown: 0, servers: 1}
	if len(r.calls) != 5 || r.calls[4] != want {
		t.Fatalf("case 8 (changed): got %+v, want %+v", r.calls, want)
	}
	c8b := r.addRun(t, true)
	r.addAccepted(t, c8b, 1, true, OutcomeNotMet)
	r.check(t, c8b)
	if len(r.calls) != 5 {
		t.Fatalf("case 8 (unchanged): got %d calls, want 5", len(r.calls))
	}
	_ = ctx
}

func TestStandardChangedMultiServerRefusedAndException(t *testing.T) {
	r := newChangeRig(t)

	// Two servers changing in one run give one call with summed counts.
	run1 := r.addRun(t, false)
	r.addAccepted(t, run1, 1, false, OutcomeNotMet, OutcomeNotMet)
	r.addAccepted(t, run1, 2, false, OutcomeNotMet, OutcomeUnknown)
	r.check(t, run1)
	want := changeCall{project: 1, task: 1, notMet: 3, checkFailed: 0, unknown: 1, servers: 2}
	if len(r.calls) != 1 || r.calls[0] != want {
		t.Fatalf("two servers changed: got %+v, want [%+v]", r.calls, want)
	}

	// A run with a refused report on server 1 and an unchanged server 2 gives no call.
	run2 := r.addRun(t, false)
	r.addBadReport(t, run2, 1, ReportStatusRejected, ReasonTooLarge)
	r.addAccepted(t, run2, 2, false, OutcomeNotMet, OutcomeUnknown)
	r.check(t, run2)
	if len(r.calls) != 1 {
		t.Fatalf("refused + unchanged: got %d calls, want 1", len(r.calls))
	}

	// An active exception does not alter the stored not_met count.
	if _, err := r.st.DB().Exec(`INSERT INTO control_exceptions
		(project_id, task_id, control_id, server_id, reason, owner_user_id, expires_at, created_by, created_at)
		VALUES (1, 1, 'ctrl-1', 1, 'accepted', 1, '2027-06-01T00:00:00Z', 1, '2026-12-21T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	run3 := r.addRun(t, false)
	r.addAccepted(t, run3, 1, false, OutcomeNotMet)
	r.check(t, run3)
	want = changeCall{project: 1, task: 1, notMet: 1, checkFailed: 0, unknown: 0, servers: 1}
	if len(r.calls) != 2 || r.calls[1] != want {
		t.Fatalf("with exception: got %+v, want %+v", r.calls, want)
	}
}
