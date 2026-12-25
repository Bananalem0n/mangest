//go:build darwin

package repos

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"testing"

	"mangest/internal/repos/repotest"
)

// Review: once a delete has removed the record, the repository is
// deleted, even if its old checkout cannot be removed: Delete says so
// with a *LeftoverError, the event is recorded, and the next start
// removes the copy. A file the owner marked unchangeable (macOS's uchg
// flag) is one that cannot be removed.
func TestDeleteLeavesAnUnremovableCopyForTheNextStart(t *testing.T) {
	f := newFixture(t, 0)
	src := repotest.NewSource(t, "main")
	r := f.connect(t, input("ops", src.Dir, ""))
	stuck := filepath.Join(f.svc.CheckoutDir(r.ID), "first.txt")
	if err := syscall.Chflags(stuck, 0x2); err != nil { // UF_IMMUTABLE
		t.Fatal(err)
	}
	aside := filepath.Join(f.data, "repos", deletePrefix+strconv.FormatInt(r.ID, 10))
	t.Cleanup(func() { _ = syscall.Chflags(filepath.Join(aside, "first.txt"), 0) })

	err := f.svc.Delete(context.Background(), 1, r.ID)
	var left *LeftoverError
	if !errors.As(err, &left) || left.ID != r.ID || left.Path != aside {
		t.Fatalf("error %v (%T), want a *LeftoverError for %s", err, err, aside)
	}
	if _, err := f.svc.Get(context.Background(), 1, r.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("get after delete: %v", err)
	}
	if got := f.actions(t); !slices.Equal(got, []string{"repository.connected", "repository.deleted"}) {
		t.Errorf("events %v after delete", got)
	}
	if names := f.reposEntries(t); !slices.Equal(names, []string{filepath.Base(aside)}) {
		t.Errorf("repos folder holds %v after delete", names)
	}

	if err := syscall.Chflags(filepath.Join(aside, "first.txt"), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := New(f.svc.db, Config{DataDir: f.data}); err != nil {
		t.Fatal(err)
	}
	if names := f.reposEntries(t); len(names) != 0 {
		t.Errorf("repos folder holds %v after the start", names)
	}
	if _, err := os.Lstat(aside); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("old copy still there: %v", err)
	}
}
