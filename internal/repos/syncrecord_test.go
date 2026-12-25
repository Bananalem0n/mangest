package repos

import (
	"context"
	"errors"
	"testing"
	"time"

	"mangest/internal/repos/repotest"
)

// copyOf is r without the record of a failed sync: the copy of the
// repository mangest has.
func copyOf(r Repository) Repository {
	r.SyncStatus, r.SyncError, r.SyncDetail, r.SyncFailedAt = "", "", "", nil
	return r
}

// A failed sync still answers its *GitError, and is kept on the record with
// git's text, while the record still names the last good copy. The next
// good sync clears it.
func TestFailedSyncIsRecorded(t *testing.T) {
	f := newFixture(t, 0)
	src := repotest.NewSource(t, "main")
	src.Git(t, "branch", "feature")
	r := f.connect(t, input("ops", src.Dir, "feature"))
	if r.SyncStatus != SyncOK || r.SyncError != "" || r.SyncDetail != "" || r.SyncFailedAt != nil {
		t.Fatalf("a new repository has a sync failure: %+v", r)
	}
	src.Git(t, "branch", "--quiet", "--delete", "feature")
	_, err := f.svc.Sync(context.Background(), r.ID)
	ge := wantGitError(t, err, OpSync)

	got, err := f.svc.Get(context.Background(), 1, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.SyncStatus != SyncFailed || got.SyncError != ge.Message || got.SyncDetail != ge.Output || got.SyncDetail == "" {
		t.Errorf("record %+v, want the failure %q / %q", got, ge.Message, ge.Output)
	}
	if got.SyncFailedAt == nil || time.Since(*got.SyncFailedAt) > time.Minute {
		t.Errorf("sync_failed_at %v", got.SyncFailedAt)
	}
	if got.Commit != r.Commit || !got.SyncedAt.Equal(r.SyncedAt) {
		t.Errorf("a failed sync moved commit or synced_at: %+v, was %+v", got, r)
	}

	src.Git(t, "branch", "feature")
	synced, err := f.svc.Sync(context.Background(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, err = f.svc.Get(context.Background(), 1, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range []Repository{synced, got} {
		if rec.SyncStatus != SyncOK || rec.SyncError != "" || rec.SyncDetail != "" || rec.SyncFailedAt != nil {
			t.Errorf("a good sync left the failure: %+v", rec)
		}
	}
}

// A repository a followed inventory file needs cannot be deleted.
func TestDeleteRefusesARepositoryInUse(t *testing.T) {
	f := newFixture(t, 0)
	src := repotest.NewSource(t, "main")
	r := f.connect(t, input("ops", src.Dir, ""))
	ctx := context.Background()
	if _, err := f.svc.db.ExecContext(ctx, `INSERT INTO inventory_sources
		(project_id, repository_id, path, environment_id, created_by, created_at)
		VALUES (1, ?, 'inventories/lab.ini', (SELECT id FROM environments WHERE project_id = 1 LIMIT 1), 1, '2026-12-07T00:00:00Z')`,
		r.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Delete(ctx, 1, r.ID); !errors.Is(err, ErrInUse) {
		t.Fatalf("delete: %v, want ErrInUse", err)
	}
	if _, err := f.svc.Get(ctx, 1, r.ID); err != nil {
		t.Errorf("the repository is gone: %v", err)
	}
	if commit, _ := f.checkoutHead(t, r.ID); commit != r.Commit {
		t.Errorf("checkout at %q after a refused delete", commit)
	}
	if _, err := f.svc.db.ExecContext(ctx, `DELETE FROM inventory_sources`); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Delete(ctx, 1, r.ID); err != nil {
		t.Fatalf("delete once nothing follows the file: %v", err)
	}
}
