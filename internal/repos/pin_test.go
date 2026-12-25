package repos

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"mangest/internal/repos/repotest"
)

// A Pin holds off every other sync, scan, export and delete of its
// repository, so what is synced, scanned and exported through it is one
// commit even when the source moves on meanwhile.
func TestPinHoldsOneCommit(t *testing.T) {
	f := newFixture(t, 0)
	src := repotest.NewSource(t, "main")
	r := f.connect(t, input("ops", src.Dir, ""))
	other := f.connect(t, input("other", repotest.NewSource(t, "main").Dir, ""))
	ctx := context.Background()

	pin, err := f.svc.Pin(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	synced, err := pin.Sync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	src.Commit(t, "second")
	short := func() context.Context {
		c, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		t.Cleanup(cancel)
		return c
	}
	if _, err := f.svc.Sync(short(), r.ID); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("sync while pinned: %v, want it to wait", err)
	}
	if _, err := f.svc.Scan(short(), r.ID); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("scan while pinned: %v, want it to wait", err)
	}
	if err := f.svc.Delete(short(), 1, r.ID); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("delete while pinned: %v, want it to wait", err)
	}
	// Another repository is not held up.
	if _, err := f.svc.Scan(short(), other.ID); err != nil {
		t.Errorf("scan of another repository: %v", err)
	}
	sc, err := pin.Scan(ctx)
	if err != nil || sc.Commit != synced.Commit {
		t.Errorf("scan through the pin: commit %s, %v; want %s", sc.Commit, err, synced.Commit)
	}
	dest := filepath.Join(t.TempDir(), "files")
	if err := pin.Export(ctx, r.ID, synced.Commit, dest); err != nil {
		t.Errorf("export through the pin: %v", err)
	}
	if err := pin.Export(ctx, other.ID, synced.Commit, filepath.Join(t.TempDir(), "x")); err == nil {
		t.Error("the pin exported another repository")
	}

	pin.Release()
	pin.Release()
	if _, err := pin.Scan(ctx); !errors.Is(err, ErrPinReleased) {
		t.Errorf("scan through a released pin: %v", err)
	}
	moved, err := f.svc.Sync(ctx, r.ID)
	if err != nil || moved.Commit == synced.Commit || moved.Commit != src.Head(t) {
		t.Errorf("sync after the release: %+v, %v; want commit %s", moved, err, src.Head(t))
	}
}
