package revisions

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mangest/internal/store"
)

// fakeRepo writes a fixed tree for each commit, as git's export would,
// .git excluded, and counts the exports.
type fakeRepo struct {
	files   map[string]map[string]string
	exports atomic.Int32
	gate    chan struct{}
}

func (f *fakeRepo) Export(ctx context.Context, repo int64, commit, dest string) error {
	f.exports.Add(1)
	if f.gate != nil {
		<-f.gate
	}
	if err := os.Mkdir(dest, 0o700); err != nil {
		return err
	}
	for name, text := range f.files[commit] {
		p := filepath.Join(dest, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			return err
		}
	}
	return nil
}

const commitA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

const commitB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

func newStore(t *testing.T, src Exporter) (*Store, *sql.DB, string) {
	t.Helper()
	data := t.TempDir()
	st, err := store.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s, err := New(st.DB(), data, src)
	if err != nil {
		t.Fatal(err)
	}
	return s, st.DB(), data
}

func count(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func entries(t *testing.T, dir string) []string {
	t.Helper()
	list, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range list {
		out = append(out, e.Name())
	}
	return out
}

func TestCaptureSharesOneSnapshotPerCommit(t *testing.T) {
	src := &fakeRepo{files: map[string]map[string]string{commitA: {"site.yml": "A", "roles/x/tasks/main.yml": "x"}}}
	s, db, data := newStore(t, src)
	ctx := context.Background()
	h1, err := s.Capture(ctx, 1, 7, commitA)
	if err != nil {
		t.Fatal(err)
	}
	h2, err := s.Capture(ctx, 1, 7, commitA)
	if err != nil {
		t.Fatal(err)
	}
	if h1.SnapshotID != h2.SnapshotID {
		t.Errorf("two captures of one commit made snapshots %d and %d", h1.SnapshotID, h2.SnapshotID)
	}
	if n := src.exports.Load(); n != 1 {
		t.Errorf("%d exports, want 1", n)
	}
	sn, err := s.Get(ctx, h1.SnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.Dir(sn.Token), ".git")); !os.IsNotExist(err) {
		t.Errorf("the snapshot has a .git: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(s.Dir(sn.Token), "site.yml")); err != nil || string(b) != "A" {
		t.Errorf("site.yml = %q, %v", b, err)
	}
	if got := entries(t, filepath.Join(data, "revisions")); len(got) != 1 || got[0] != sn.Token {
		t.Errorf("revisions folder = %v, want only %s", got, sn.Token)
	}
	if n := count(t, db, `SELECT count(*) FROM revision_holds WHERE kind = 'capture'`); n != 2 {
		t.Errorf("%d capture holds, want 2", n)
	}
}

// Two requests snapshot the same commit at once; the loser's
// folder is deleted and both hold the winner.
func TestCaptureRaceLoserDeletesItsFolder(t *testing.T) {
	src := &fakeRepo{files: map[string]map[string]string{commitA: {"site.yml": "A"}}, gate: make(chan struct{})}
	s, db, data := newStore(t, src)
	ctx := context.Background()
	var wg sync.WaitGroup
	holds := make([]Hold, 2)
	errs := make([]error, 2)
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			holds[i], errs[i] = s.Capture(ctx, 1, 7, commitA)
		}()
	}
	for src.exports.Load() < 2 {
		time.Sleep(time.Millisecond)
	}
	close(src.gate)
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if holds[0].SnapshotID != holds[1].SnapshotID {
		t.Errorf("snapshots %d and %d, want one", holds[0].SnapshotID, holds[1].SnapshotID)
	}
	if n := count(t, db, `SELECT count(*) FROM revision_snapshots`); n != 1 {
		t.Errorf("%d snapshot rows, want 1", n)
	}
	if got := entries(t, filepath.Join(data, "revisions")); len(got) != 1 {
		t.Errorf("revisions folder = %v, want one folder", got)
	}
}

// Owner ruling 3: a snapshot goes promptly after its last reference, and
// never while referenced; its folder only after released is committed.
func TestReleaseOnlyWhenUnreferenced(t *testing.T) {
	src := &fakeRepo{files: map[string]map[string]string{commitA: {"site.yml": "A"}}}
	s, db, _ := newStore(t, src)
	ctx := context.Background()
	h1, err := s.Capture(ctx, 1, 7, commitA)
	if err != nil {
		t.Fatal(err)
	}
	h2, err := s.Capture(ctx, 1, 7, commitA)
	if err != nil {
		t.Fatal(err)
	}
	sn, _ := s.Get(ctx, h1.SnapshotID)
	if err := s.Drop(ctx, h1.Claim); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, sn.ID); got.State != StateReady {
		t.Fatalf("state = %s while still held, want ready", got.State)
	}
	if _, err := os.Stat(s.Dir(sn.Token)); err != nil {
		t.Fatalf("the folder went while held: %v", err)
	}
	if err := s.Drop(ctx, h2.Claim); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, sn.ID); got.State != StateReleased {
		t.Errorf("state = %s after the last hold, want released", got.State)
	}
	if _, err := os.Stat(filepath.Join(s.root, sn.Token)); !os.IsNotExist(err) {
		t.Errorf("the folder is still there: %v", err)
	}
	if n := count(t, db, `SELECT count(*) FROM audit_events WHERE action = 'project.revision_released'`); n != 1 {
		t.Errorf("%d release events, want 1", n)
	}
	if n := count(t, db, `SELECT count(*) FROM audit_events WHERE action = 'project.revision_released' AND changes_json LIKE '%`+sn.Digest+`%'`); n != 0 {
		t.Error("the release event holds the digest")
	}
}

// Crash leftovers are cleaned at mangest's start; a sweep at any other time
// leaves a folder that may be a capture in progress.
func TestSweepAtStart(t *testing.T) {
	src := &fakeRepo{files: map[string]map[string]string{commitA: {"site.yml": "A"}}}
	s, db, data := newStore(t, src)
	ctx := context.Background()
	h, err := s.Capture(ctx, 1, 7, commitA)
	if err != nil {
		t.Fatal(err)
	}
	sn, _ := s.Get(ctx, h.SnapshotID)
	root := filepath.Join(data, "revisions")
	for _, d := range []string{".new-0123", "ffffffffffffffffffffffffffffffff"} {
		if err := os.MkdirAll(filepath.Join(root, d, "files"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Sweep(ctx, false); err != nil {
		t.Fatal(err)
	}
	if got := entries(t, root); len(got) != 3 {
		t.Errorf("a sweep outside a start removed %v", got)
	}
	if err := s.Sweep(ctx, true); err != nil {
		t.Fatal(err)
	}
	if got := entries(t, root); len(got) != 0 {
		t.Errorf("after the start sweep, revisions = %v, want empty: the capture hold was a crash leftover", got)
	}
	if got, _ := s.Get(ctx, sn.ID); got.State != StateReleased {
		t.Errorf("state = %s, want released", got.State)
	}
	if n := count(t, db, `SELECT count(*) FROM revision_holds`); n != 0 {
		t.Errorf("%d holds left", n)
	}
}

// Prompt reclamation: mangest stopped after a
// run was handed to Ansible but before its launch let go of the snapshot.
// No launch survives a restart, so the start sweep drops the handed hold
// too, and the snapshot goes once nothing else references it.
func TestSweepAtStartDropsHandedLaunchHolds(t *testing.T) {
	src := &fakeRepo{files: map[string]map[string]string{commitA: {"site.yml": "A"}}}
	s, db, data := newStore(t, src)
	ctx := context.Background()
	h, err := s.Capture(ctx, 1, 7, commitA)
	if err != nil {
		t.Fatal(err)
	}
	sn, _ := s.Get(ctx, h.SnapshotID)
	if _, err := db.Exec(`INSERT INTO revision_holds (snapshot_id, kind, claim, run_id, handed_at, created_at)
		VALUES (?, 'launch', 'launch-claim', 1, '2026-12-17T00:00:00Z', '2026-12-17T00:00:00Z')`, sn.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Drop(ctx, h.Claim); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, sn.ID); got.State != StateReady {
		t.Fatalf("state = %s while a launch holds it, want ready", got.State)
	}
	if err := s.Sweep(ctx, false); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, sn.ID); got.State != StateReady {
		t.Errorf("a sweep outside a start dropped a live launch's hold: state %s", got.State)
	}
	if err := s.Sweep(ctx, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, sn.ID); got.State != StateReleased {
		t.Errorf("state = %s after the start sweep, want released", got.State)
	}
	if n := count(t, db, `SELECT count(*) FROM revision_holds`); n != 0 {
		t.Errorf("%d holds left after the start sweep", n)
	}
	if got := entries(t, filepath.Join(data, "revisions")); len(got) != 0 {
		t.Errorf("revisions = %v, want empty", got)
	}
}

// A repository deleted while a launch copies one of its
// snapshots. The folder stays until the launch lets go, then goes at once;
// a snapshot nothing holds goes with the delete.
func TestReleaseRepositoryWaitsForALaunch(t *testing.T) {
	src := &fakeRepo{files: map[string]map[string]string{commitA: {"site.yml": "A"}, commitB: {"site.yml": "B"}}}
	s, db, _ := newStore(t, src)
	ctx := context.Background()
	ha, err := s.Capture(ctx, 1, 7, commitA)
	if err != nil {
		t.Fatal(err)
	}
	hb, err := s.Capture(ctx, 1, 7, commitB)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := s.Get(ctx, ha.SnapshotID)
	b, _ := s.Get(ctx, hb.SnapshotID)
	if _, err := db.Exec(`INSERT INTO revision_holds (snapshot_id, kind, claim, created_at) VALUES (?, 'launch', 'copying', '2026-12-17T00:00:00Z')`, a.ID); err != nil {
		t.Fatal(err)
	}
	for _, h := range []Hold{ha, hb} {
		if err := s.Drop(ctx, h.Claim); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := s.Get(ctx, b.ID); got.State != StateReleased {
		t.Fatalf("B = %s with nothing holding it, want released", got.State)
	}
	if err := s.ReleaseRepository(ctx, 7); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, a.ID); got.State != StateReady {
		t.Errorf("A = %s while a launch copies it, want ready", got.State)
	}
	if _, err := os.Stat(s.Dir(a.Token)); err != nil {
		t.Errorf("A's folder went while a launch copies it: %v", err)
	}
	if err := s.Drop(ctx, "copying"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, a.ID); got.State != StateReleased {
		t.Errorf("A = %s after the launch let go, want released", got.State)
	}
	if _, err := os.Stat(filepath.Join(s.root, a.Token)); !os.IsNotExist(err) {
		t.Errorf("A's folder is still there: %v", err)
	}
}

// A ready row whose folder is gone, as after a restore, becomes missing.
func TestSweepMarksMissing(t *testing.T) {
	src := &fakeRepo{files: map[string]map[string]string{commitA: {"site.yml": "A"}}}
	s, _, _ := newStore(t, src)
	ctx := context.Background()
	h, err := s.Capture(ctx, 1, 7, commitA)
	if err != nil {
		t.Fatal(err)
	}
	sn, _ := s.Get(ctx, h.SnapshotID)
	if err := os.RemoveAll(filepath.Join(s.root, sn.Token)); err != nil {
		t.Fatal(err)
	}
	if err := s.Sweep(ctx, false); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, sn.ID); got.State != StateMissing {
		t.Errorf("state = %s, want missing", got.State)
	}
}

func TestSourceCopiesAndDigestDetectsAChange(t *testing.T) {
	src := &fakeRepo{files: map[string]map[string]string{commitA: {"site.yml": "A", "lib/x.py": "x"}}}
	s, _, _ := newStore(t, src)
	ctx := context.Background()
	h, err := s.Capture(ctx, 1, 7, commitA)
	if err != nil {
		t.Fatal(err)
	}
	sn, _ := s.Get(ctx, h.SnapshotID)
	if err := os.Symlink("site.yml", filepath.Join(s.Dir(sn.Token), "link.yml")); err != nil {
		t.Fatal(err)
	}
	want, _ := Digest(s.Dir(sn.Token))
	dest := filepath.Join(t.TempDir(), "src")
	if err := s.Source(sn).Export(ctx, 7, commitA, dest); err != nil {
		t.Fatal(err)
	}
	if got, err := Digest(dest); err != nil || got != want {
		t.Errorf("the copy's digest differs: %v", err)
	}
	if target, err := os.Readlink(filepath.Join(dest, "link.yml")); err != nil || target != "site.yml" {
		t.Errorf("link = %q, %v; want a link kept as a link", target, err)
	}
	if err := os.WriteFile(filepath.Join(dest, "site.yml"), []byte("B"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _ := Digest(dest); got == want {
		t.Error("a changed file kept the digest")
	}
	if err := s.Source(sn).Export(ctx, 7, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", filepath.Join(t.TempDir(), "x")); err == nil {
		t.Error("a snapshot exported another commit")
	}
}
