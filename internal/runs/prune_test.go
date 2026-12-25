package runs

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPruneDropsOldLogsAndArtifactsOnly(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	insert := func(status string, finished *time.Time) int64 {
		t.Helper()
		var fin any
		if finished != nil {
			fin = finished.UTC().Format(time.RFC3339)
		}
		res, err := f.db.DB().ExecContext(ctx, `INSERT INTO runs (repository_id, playbook, arguments_json, dry_run,
			tags_json, skip_tags_json, timeout_seconds, status, reason, message, notes_json, commit_hash,
			used_last_commit, ansible_version, started_by, started_at, finished_at, exit_code)
			VALUES (?, 'playbooks/ping.yml', '{}', 0, '[]', '[]', 1800, ?, NULL, '', '[]', ?, 0, '2.21.0', 'admin',
			'2026-01-01T00:00:00Z', ?, NULL)`, f.repo.ID, status, f.scan.Commit, fin)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		if err := os.MkdirAll(f.svc.ArtifactsDir(id), 0o700); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{f.svc.OutputPath(id), filepath.Join(f.svc.ArtifactsDir(id), "a.txt")} {
			if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	now := time.Now()
	old, mid, recent := now.Add(-100*24*time.Hour), now.Add(-40*24*time.Hour), now.Add(-time.Hour)
	oldID := insert("succeeded", &old)
	midID := insert("failed", &mid)
	recentID := insert("succeeded", &recent)
	runningID := insert("running", nil)

	// A link a playbook left in place of the artifacts folder is removed,
	// and what it pointed at is not touched.
	outside := filepath.Join(t.TempDir(), "keep.txt")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(f.svc.ArtifactsDir(midID)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(outside), f.svc.ArtifactsDir(midID)); err != nil {
		t.Fatal(err)
	}

	n, err := f.svc.Prune(ctx, 90*24*time.Hour, 30*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("pruned %d runs, want 2", n)
	}
	exists := func(p string) bool { _, err := os.Lstat(p); return err == nil }
	for _, c := range []struct {
		path string
		want bool
	}{
		{f.svc.OutputPath(oldID), false},
		{f.svc.ArtifactsDir(oldID), false},
		{f.svc.OutputPath(midID), true},
		{f.svc.ArtifactsDir(midID), false},
		{outside, true},
		{f.svc.OutputPath(recentID), true},
		{f.svc.ArtifactsDir(recentID), true},
		{f.svc.OutputPath(runningID), true},
		{f.svc.ArtifactsDir(runningID), true},
	} {
		if got := exists(c.path); got != c.want {
			t.Errorf("%s exists = %v, want %v", c.path, got, c.want)
		}
	}
	// The record stays and its output now reads as empty.
	if _, err := f.svc.Get(ctx, oldID); err != nil {
		t.Fatalf("record of pruned run: %v", err)
	}
	if out, err := f.svc.OpenOutput(ctx, oldID); err != nil || out != nil {
		t.Fatalf("output of pruned run = %v, %v; want nil, nil", out, err)
	}

	if n, err := f.svc.Prune(ctx, 0, 0); n != 0 || err != nil {
		t.Fatalf("Prune(0, 0) = %d, %v; want 0, nil", n, err)
	}
}
