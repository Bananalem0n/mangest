package approvals

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mangest/internal/revisions"
	"mangest/internal/store"
)

// fixture is a project with a protected Production environment that
// requires approval, server 1 in it, task 1 at version 1, and users 1
// (Rina) and 2 (Tono). The service's clock stands still until a test moves
// it.
func fixture(t *testing.T) (*Service, *sql.DB, *time.Time) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	db := st.DB()
	const ts = "2026-12-10T04:00:00Z"
	for _, q := range []string{
		`INSERT INTO users (id, email, display_name, created_at) VALUES (2, 'tono@example.test', 'Tono', '` + ts + `')`,
		`INSERT INTO environments (id, project_id, name, protected, require_approval, position) VALUES (2, 1, 'Production', 1, 1, 1)`,
		`INSERT INTO servers (id, project_id, environment_id, name, connection, test_json, created_at) VALUES (1, 1, 2, 'prod-1', 'local', 'null', '` + ts + `')`,
		`INSERT INTO repositories (id, project_id, name, url, branch, commit_hash, inputs_commit, synced_at, created_by, created_at) VALUES (1, 1, 'ops', '/tmp/ops', 'main', '` + fixtureCommit + `', '` + fixtureCommit + `', '` + ts + `', 1, '` + ts + `')`,
		`INSERT INTO tasks (id, project_id, repository_id, playbook, slug, name, created_by, created_at, updated_by, updated_at) VALUES (1, 1, 1, 'playbooks/deploy.yml', 'deploy', 'Deploy', 1, '` + ts + `', 1, '` + ts + `')`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	now, _ := time.Parse(time.RFC3339, ts)
	clock := &now
	svc := New(db)
	svc.now = func() time.Time { return *clock }
	revs, err := revisions.New(db, t.TempDir(), filesAt{})
	if err != nil {
		t.Fatal(err)
	}
	svc.SetRevisions(revs)
	return svc, db, clock
}

const fixtureCommit = "1111111111111111111111111111111111111111"

// filesAt exports one playbook for any commit.
type filesAt struct{}

func (filesAt) Export(_ context.Context, _ int64, _ string, dest string) error {
	if err := os.Mkdir(dest, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dest, "deploy.yml"), []byte("- hosts: all\n"), 0o600)
}

// runInput is a request of a run, bound to the fixture's revision as the
// API captures one before it records the request.
func runInput() Input {
	return Input{Kind: KindRun, TaskID: 1, TaskVersion: 1, ServerIDs: []int64{1}, Values: map[string]any{"version": "1.2.3"},
		RequestedBy: 1, RequesterName: "Rina"}
}

func bind(t *testing.T, svc *Service, in Input) Input {
	t.Helper()
	ctx := context.Background()
	h, err := svc.Revisions().Capture(ctx, 1, 1, fixtureCommit)
	if err != nil {
		t.Fatal(err)
	}
	b, err := revisions.Read(ctx, svc.db, revisions.Input{ProjectID: 1, TaskID: in.TaskID, TaskVersion: in.TaskVersion, RepositoryID: 1,
		ServerIDs: in.ServerIDs, Values: in.Values, DryRun: in.DryRun, ShowDiff: in.ShowDiff}, true)
	if err != nil {
		t.Fatal(err)
	}
	in.Bound = &Bound{Binding: b, Snapshot: h}
	return in
}

func TestTwoPersonApprovalEnforcesSecondPerson(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, _, _ := fixture(t)

	envs, err := svc.RequiredEnvironments(ctx, 1, []int64{1})
	if err != nil || len(envs) != 1 || envs[0] != "Production" {
		t.Fatalf("RequiredEnvironments = %v, %v; want [Production]", envs, err)
	}

	created, err := svc.Create(ctx, 1, bind(t, svc, runInput()))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.Status != StatusPending {
		t.Fatalf("Status = %q, want pending", created.Status)
	}

	// Self-approval by user 1 must be refused with ErrSelfApproval.
	if _, err := claimReviewed(ctx, svc, created.ID, 1, "Rina", "LGTM to myself"); !errors.Is(err, ErrSelfApproval) {
		t.Fatalf("Self-approval: %v, want ErrSelfApproval", err)
	}

	// Second person (user 2) approves cleanly.
	approved, err := claimReviewed(ctx, svc, created.ID, 2, "Tono", "Verified rollout window")
	if err != nil {
		t.Fatalf("Second-person ClaimApprove: %v", err)
	}
	if approved.Status != StatusApproved || approved.DecidedBy == nil || *approved.DecidedBy != 2 {
		t.Fatalf("approved = %+v", approved)
	}
	var np *NotPendingError
	if _, err := claimReviewed(ctx, svc, created.ID, 2, "Tono", "again"); !errors.As(err, &np) || np.Status != StatusApproved {
		t.Errorf("second ClaimApprove: %v, want not pending (approved)", err)
	}
}

// D3: a request holds its kind, the task's version and whether it is a
// dry run, and expires 24 hours after it was made.
func TestRequestPinsTheTaskVersionAndExpires(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, _, _ := fixture(t)
	app, err := svc.Create(ctx, 1, runInput())
	if err != nil {
		t.Fatal(err)
	}
	if app.Kind != KindRun || app.TaskVersion == nil || *app.TaskVersion != 1 || app.CurrentTaskVersion != 1 || app.DryRun {
		t.Errorf("approval = %+v, want kind run, task_version 1, current 1, not dry", app)
	}
	if app.ScheduleID != nil || app.ScheduleName != "" {
		t.Errorf("schedule = %v %q, want null and empty", app.ScheduleID, app.ScheduleName)
	}
	if got := app.ExpiresAt.Sub(app.CreatedAt); got != 24*time.Hour {
		t.Errorf("expires_at - created_at = %v, want 24h", got)
	}
}

// D3: a pending request past expires_at is expired in every answer, and
// cannot be approved or rejected.
func TestPendingRequestExpires(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, db, clock := fixture(t)
	app, err := svc.Create(ctx, 1, runInput())
	if err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(24*time.Hour - time.Second)
	if got, _ := svc.Get(ctx, 1, app.ID); got.Status != StatusPending {
		t.Fatalf("a second before expiry: status %q, want pending", got.Status)
	}
	*clock = clock.Add(time.Second)
	got, err := svc.Get(ctx, 1, app.ID)
	if err != nil || got.Status != StatusExpired || got.DecidedBy != nil || got.DecidedAt != nil {
		t.Fatalf("at expiry: %+v, %v; want expired and undecided", got, err)
	}
	list, err := svc.List(ctx, 1, StatusExpired)
	if err != nil || len(list) != 1 || list[0].ID != app.ID {
		t.Errorf("List(expired) = %v, %v", list, err)
	}
	if list, _ := svc.List(ctx, 1, StatusPending); len(list) != 0 {
		t.Errorf("List(pending) = %v, want none", list)
	}
	var np *NotPendingError
	if _, err := claimReviewed(ctx, svc, app.ID, 2, "Tono", ""); !errors.As(err, &np) || np.Status != StatusExpired {
		t.Errorf("ClaimApprove = %v, want not pending (expired)", err)
	}
	if _, err := svc.Reject(ctx, 1, app.ID, 2, "Tono", ""); !errors.Is(err, ErrNotPending) {
		t.Errorf("Reject = %v, want ErrNotPending", err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM audit_events WHERE action = 'task.run_approval_expired' AND actor_user_id IS NULL`).Scan(&n); err != nil || n != 1 {
		t.Errorf("task.run_approval_expired events by mangest = %d, %v; want 1", n, err)
	}
}

// A retry or a double click never makes two requests: the same person,
// task version, servers, values and switches name the pending one.
func TestSameRequestIsMadeOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, _, _ := fixture(t)
	first, err := svc.Create(ctx, 1, bind(t, svc, runInput()))
	if err != nil {
		t.Fatal(err)
	}
	again, err := svc.Create(ctx, 1, bind(t, svc, runInput()))
	if err != nil || again.ID != first.ID {
		t.Errorf("same request again = %d, %v; want %d", again.ID, err, first.ID)
	}
	other := runInput()
	other.Values = map[string]any{"version": "2.0.0"}
	if diff, err := svc.Create(ctx, 1, bind(t, svc, other)); err != nil || diff.ID == first.ID {
		t.Errorf("other values = %d, %v; want a new request", diff.ID, err)
	}
	other = runInput()
	other.RequestedBy, other.RequesterName = 2, "Tono"
	if diff, err := svc.Create(ctx, 1, bind(t, svc, other)); err != nil || diff.ID == first.ID {
		t.Errorf("another person = %d, %v; want a new request", diff.ID, err)
	}
	// The capture holds of the requests that were the same are let go; the
	// snapshot stays, referenced by the pending requests.
	var holds int
	if err := svc.db.QueryRow(`SELECT count(*) FROM revision_holds`).Scan(&holds); err != nil || holds != 0 {
		t.Errorf("%d holds left, %v; want 0", holds, err)
	}
}

// docs/api-execution.md, 4.2: a request that covers no revision, such as
// one made before bound execution, can never be approved into a run.
func TestUnboundRequestIsNeverApproved(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, _, _ := fixture(t)
	app, err := svc.Create(ctx, 1, runInput())
	if err != nil {
		t.Fatal(err)
	}
	if app.Revision.Files != "none" {
		t.Errorf("files = %q, want none", app.Revision.Files)
	}
	if _, err := claimReviewed(ctx, svc, app.ID, 2, "Tono", ""); !errors.Is(err, ErrUnbound) {
		t.Fatalf("ClaimApprove = %v, want ErrUnbound", err)
	}
	if got, _ := svc.Get(ctx, 1, app.ID); got.Status != StatusPending {
		t.Errorf("status = %s, want pending", got.Status)
	}
}

// B2, drift: a request bound at one address is refused at approval once the
// server's address changed, and stays pending.
func TestApproveRefusesDrift(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, db, _ := fixture(t)
	app, err := svc.Create(ctx, 1, bind(t, svc, runInput()))
	if err != nil {
		t.Fatal(err)
	}
	if !app.Bound() || app.Revision.Files != "kept" || app.Commit != fixtureCommit {
		t.Fatalf("approval = %+v, want bound to %s with kept files", app.Revision, fixtureCommit)
	}
	for _, change := range []struct{ sql, what string }{
		{`UPDATE servers SET address = '10.0.0.9' WHERE id = 1`, "address"},
		{`UPDATE environments SET policy_version = policy_version + 1 WHERE id = 2`, "policy"},
	} {
		if _, err := db.Exec(change.sql); err != nil {
			t.Fatal(err)
		}
		var de *revisions.DriftError
		_, err := claimReviewed(ctx, svc, app.ID, 2, "Tono", "")
		if !errors.As(err, &de) || len(de.Changes) != 1 || de.Changes[0].What != change.what {
			t.Fatalf("after %s: ClaimApprove = %v, want drift %s", change.what, err, change.what)
		}
		if got, _ := svc.Get(ctx, 1, app.ID); got.Status != StatusPending {
			t.Errorf("status = %s, want pending", got.Status)
		}
		// Undo the change, as the next one is checked alone.
		if change.what == "address" {
			if _, err := db.Exec(`UPDATE servers SET address = '' WHERE id = 1`); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// O3, identity and trust: a credential's value replaced, another credential
// put in its place, or the host key confirmed again, are each drift; the
// request stays pending. No value or fingerprint is in the binding.
func TestApproveRefusesIdentityAndTrustDrift(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, db, _ := fixture(t)
	for _, q := range []string{
		`INSERT INTO credentials (id, project_id, name, kind, ciphertext, nonce, created_at, updated_at) VALUES (7, 1, 'deploy', 'ssh_key', x'00', x'00', '2026-12-10T04:00:00Z', '2026-12-10T04:00:00Z')`,
		`INSERT INTO credentials (id, project_id, name, kind, ciphertext, nonce, created_at, updated_at) VALUES (8, 1, 'other', 'ssh_key', x'00', x'00', '2026-12-10T04:00:00Z', '2026-12-10T04:00:00Z')`,
		`UPDATE servers SET ssh_credential_id = 7, host_key_type = 'ssh-ed25519', host_key_fingerprint = 'SHA256:aaa', host_key_trusted = 1, host_key_confirmed_at = '2026-12-10T04:00:00Z' WHERE id = 1`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	app, err := svc.Create(ctx, 1, bind(t, svc, runInput()))
	if err != nil {
		t.Fatal(err)
	}
	var bindingJSON string
	if err := db.QueryRow(`SELECT binding_json FROM run_approvals WHERE id = ?`, app.ID).Scan(&bindingJSON); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(bindingJSON, "SHA256:aaa") || strings.Contains(bindingJSON, "ciphertext") {
		// The fingerprint of a host key is public and bound; a secret never is.
		t.Errorf("binding_json = %s", bindingJSON)
	}
	for _, c := range []struct{ change, undo, what string }{
		{`UPDATE credentials SET value_version = 2 WHERE id = 7`, `UPDATE credentials SET value_version = 1 WHERE id = 7`, "credential_value"},
		{`UPDATE servers SET ssh_credential_id = 8 WHERE id = 1`, `UPDATE servers SET ssh_credential_id = 7 WHERE id = 1`, "credential"},
		{`UPDATE servers SET host_key_confirmed_at = '2026-12-11T04:00:00Z' WHERE id = 1`, `UPDATE servers SET host_key_confirmed_at = '2026-12-10T04:00:00Z' WHERE id = 1`, "host_key"},
		{`UPDATE servers SET in_inventory = 0, left_inventory_at = '2026-12-11T04:00:00Z' WHERE id = 1`, `UPDATE servers SET in_inventory = 1, left_inventory_at = NULL WHERE id = 1`, "removed"},
	} {
		if _, err := db.Exec(c.change); err != nil {
			t.Fatal(err)
		}
		var de *revisions.DriftError
		if _, err := claimReviewed(ctx, svc, app.ID, 2, "Tono", ""); !errors.As(err, &de) || len(de.Changes) != 1 || de.Changes[0].What != c.what {
			t.Errorf("ClaimApprove after %s = %v, want drift %s", c.what, err, c.what)
		}
		if _, err := db.Exec(c.undo); err != nil {
			t.Fatal(err)
		}
	}
	// Undone, the same request approves.
	if _, err := claimReviewed(ctx, svc, app.ID, 2, "Tono", ""); err != nil {
		t.Errorf("ClaimApprove with every change undone = %v", err)
	}
}

// B2: a request made while the repository's last sync is incomplete gets
// sync_incomplete and writes nothing.
func TestRequestNeedsACompleteSync(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, db, _ := fixture(t)
	in := bind(t, svc, runInput())
	if _, err := db.Exec(`UPDATE repositories SET commit_hash = '2222222222222222222222222222222222222222' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	var si *revisions.SyncIncompleteError
	if _, err := svc.Create(ctx, 1, in); !errors.As(err, &si) {
		t.Fatalf("Create = %v, want sync incomplete", err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM run_approvals`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d requests, %v; want none", n, err)
	}
}

// Approving a request whose task has a newer version is refused with
// the version now, and the request stays pending.
func TestApproveAfterTheTaskChangedIsRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, db, _ := fixture(t)
	app, err := svc.Create(ctx, 1, runInput())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE tasks SET version = 2 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	var tc *TaskChangedError
	if _, err := claimReviewed(ctx, svc, app.ID, 2, "Tono", ""); !errors.As(err, &tc) || tc.Version != 2 {
		t.Fatalf("ClaimApprove = %v, want task changed to version 2", err)
	}
	if got, _ := svc.Get(ctx, 1, app.ID); got.Status != StatusPending || got.CurrentTaskVersion != 2 {
		t.Errorf("after refusal: %+v, want pending with current_task_version 2", got)
	}
}

// claimReviewed approves request id as approver after opening its review,
// as approve does (docs/api-execution.md, 8.2): the claim checks the token.
func claimReviewed(ctx context.Context, svc *Service, id, approver int64, name, note string) (Approval, error) {
	app, err := svc.Get(ctx, 1, id)
	if err != nil {
		return Approval{}, err
	}
	rv, err := svc.IssueReview(ctx, app, approver, nil)
	if err != nil {
		return Approval{}, err
	}
	return svc.ClaimApprove(ctx, 1, id, approver, name, note, Review{Token: rv.Token, AcceptUnknown: true}, nil)
}
