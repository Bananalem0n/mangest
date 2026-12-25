package runs

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// Acceptance: a copy of another repository that the run did not take
// is dropped, one that failed leaves nothing, and one a stopped mangest
// left behind is removed when the runs service starts again.
func TestRepositoryCopiesAreNotLeft(t *testing.T) {
	f := newFixture(t)
	cfg := Config{DataDir: f.data, KnownHostsFile: filepath.Join(f.data, "known_hosts"), Source: failingSource{}}
	svc, err := New(f.db.DB(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CopyRepository(context.Background(), 1, "abc"); err == nil {
		t.Error("a copy whose export failed was taken")
	}
	runsDir := filepath.Join(f.data, "runs")
	left, _ := filepath.Glob(filepath.Join(runsDir, copyPrefix+"*"))
	if len(left) != 0 {
		t.Errorf("a failed copy left %v", left)
	}
	stale := filepath.Join(runsDir, copyPrefix+"stale")
	if err := os.MkdirAll(filepath.Join(stale, "files"), 0o700); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := svc.DropCopy(outside); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Errorf("DropCopy removed a folder that is not a copy: %v", err)
	}
	if _, err := New(f.db.DB(), cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a copy left by a stopped mangest is still there: %v", err)
	}
}
