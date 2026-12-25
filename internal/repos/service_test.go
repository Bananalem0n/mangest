package repos

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"mangest/internal/ansible/ansibletest"
	"mangest/internal/repos/repotest"
	"mangest/internal/store"
)

// TestMain keeps git off the user's settings and credentials, and every
// test off SSH: see repotest.IsolateGit and ansibletest.Main.
func TestMain(m *testing.M) {
	if err := repotest.IsolateGit(); err != nil {
		panic(err)
	}
	os.Exit(ansibletest.Main(m))
}

type fixture struct {
	svc  *Service
	data string
}

func newFixture(t *testing.T, timeout time.Duration) fixture {
	t.Helper()
	data := t.TempDir()
	st, err := store.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	svc, err := New(st.DB(), Config{DataDir: data, GitTimeout: timeout})
	if err != nil {
		t.Fatal(err)
	}
	return fixture{svc: svc, data: data}
}

func input(name, url, branch string) Input {
	in := Input{Name: Some(name), URL: Some(url)}
	if branch != "" {
		in.Branch = Some(branch)
	}
	return in
}

func (f fixture) connect(t *testing.T, in Input) Repository {
	t.Helper()
	r, err := f.svc.Connect(context.Background(), 1, in)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	return r
}

// checkoutHead returns the commit and branch of a checkout's HEAD, and
// fails the test if it has anything git would report in its status.
func (f fixture) checkoutHead(t *testing.T, id int64) (commit, branch string) {
	t.Helper()
	dir := f.svc.CheckoutDir(id)
	commit, err := repotest.Run(dir, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		t.Fatal(err)
	}
	branch, err = repotest.Run(dir, "symbolic-ref", "--short", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	status, err := repotest.Run(dir, "status", "--porcelain", "--ignored", "--untracked-files=all")
	if err != nil {
		t.Fatal(err)
	}
	if status != "" {
		t.Errorf("checkout %d is not clean:\n%s", id, status)
	}
	return strings.TrimSpace(commit), strings.TrimSpace(branch)
}

// reposEntries lists what is in the data folder's repos folder.
func (f fixture) reposEntries(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(f.data, "repos"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func (f fixture) wantNothingLeft(t *testing.T) {
	t.Helper()
	if names := f.reposEntries(t); len(names) != 0 {
		t.Errorf("repos folder holds %v after a failed connect", names)
	}
	list, err := f.svc.List(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Errorf("records left after a failed connect: %+v", list)
	}
}

func wantGitError(t *testing.T, err error, op string) *GitError {
	t.Helper()
	var ge *GitError
	if !errors.As(err, &ge) {
		t.Fatalf("error %v (%T), want a *GitError", err, err)
	}
	if ge.Op != op {
		t.Errorf("op %q, want %q", ge.Op, op)
	}
	if ge.Message == "" || ge.Output == "" {
		t.Errorf("GitError lacks a message or git's output: %+v", ge)
	}
	return ge
}

// Acceptance: connect returns the commit of the source's branch, and
// writable is false.
func TestConnectReturnsSourceCommit(t *testing.T) {
	f := newFixture(t, 0)
	src := repotest.NewSource(t, "trunk")
	want := src.Commit(t, "second")

	r := f.connect(t, input("ops", src.Dir, ""))
	if r.ID != 1 || r.Name != "ops" || r.URL != src.Dir {
		t.Errorf("repository %+v", r)
	}
	if r.Commit != want || len(r.Commit) != 40 {
		t.Errorf("commit %q, want the source's %q", r.Commit, want)
	}
	if r.Branch != "trunk" {
		t.Errorf("branch %q, want the source's HEAD branch trunk", r.Branch)
	}
	if r.Writable {
		t.Error("writable is true")
	}
	if r.SyncedAt.IsZero() || !r.SyncedAt.Equal(r.CreatedAt) || r.CreatedAt.Location() != time.UTC {
		t.Errorf("synced_at %v, created_at %v", r.SyncedAt, r.CreatedAt)
	}
	if commit, branch := f.checkoutHead(t, r.ID); commit != want || branch != "trunk" {
		t.Errorf("checkout at %s on %s, want %s on trunk", commit, branch, want)
	}
	if _, err := os.Stat(filepath.Join(f.svc.CheckoutDir(r.ID), "second.txt")); err != nil {
		t.Errorf("checkout lacks the source's file: %v", err)
	}
	if names := f.reposEntries(t); !slices.Equal(names, []string{"1"}) {
		t.Errorf("repos folder holds %v, want [1]", names)
	}

	got, err := f.svc.Get(context.Background(), 1, r.ID)
	if err != nil || got != r {
		t.Errorf("get: %+v, %v; want %+v", got, err, r)
	}
	list, err := f.svc.List(context.Background(), 1)
	if err != nil || len(list) != 1 || list[0] != r {
		t.Errorf("list: %+v, %v", list, err)
	}
}

func TestConnectNamedBranch(t *testing.T) {
	f := newFixture(t, 0)
	src := repotest.NewSource(t, "main")
	src.Git(t, "switch", "--quiet", "--create", "release/1.0")
	want := src.Commit(t, "release")
	src.Git(t, "switch", "--quiet", "main")

	r := f.connect(t, input("ops", src.Dir, "release/1.0"))
	if r.Branch != "release/1.0" || r.Commit != want {
		t.Errorf("connected %s at %s, want release/1.0 at %s", r.Branch, r.Commit, want)
	}
	if commit, branch := f.checkoutHead(t, r.ID); commit != want || branch != "release/1.0" {
		t.Errorf("checkout at %s on %s", commit, branch)
	}
}

// Acceptance: after a new commit in the source, sync returns the new
// commit.
func TestSyncAfterNewCommit(t *testing.T) {
	f := newFixture(t, 0)
	src := repotest.NewSource(t, "main")
	r := f.connect(t, input("ops", src.Dir, ""))

	want := src.Commit(t, "second")
	got, err := f.svc.Sync(context.Background(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Commit != want {
		t.Errorf("sync commit %s, want %s", got.Commit, want)
	}
	if got.Writable || got.CreatedAt != r.CreatedAt || got.SyncedAt.Before(r.SyncedAt) {
		t.Errorf("synced repository %+v, connected %+v", got, r)
	}
	if commit, _ := f.checkoutHead(t, r.ID); commit != want {
		t.Errorf("checkout at %s, want %s", commit, want)
	}
	if stored, _ := f.svc.Get(context.Background(), 1, r.ID); stored != got {
		t.Errorf("stored %+v, returned %+v", stored, got)
	}

	// A sync with nothing new keeps the commit.
	again, err := f.svc.Sync(context.Background(), r.ID)
	if err != nil || again.Commit != want {
		t.Errorf("second sync: %+v, %v", again, err)
	}
}

// Acceptance: after the source's history is rewritten, sync still lands on
// the source's commit, and the source is unchanged (checked by
// repotest.Source at every step).
func TestSyncAfterHistoryRewrite(t *testing.T) {
	f := newFixture(t, 0)
	src := repotest.NewSource(t, "main")
	base := src.Head(t)
	old := src.Commit(t, "old work")
	r := f.connect(t, input("ops", src.Dir, ""))
	if r.Commit != old {
		t.Fatalf("connected at %s, want %s", r.Commit, old)
	}

	src.Git(t, "reset", "--quiet", "--hard", base)
	want := src.Commit(t, "new work")
	if want == old {
		t.Fatal("the rewrite made the same commit")
	}

	// Leave changes in mangest's copy, as a playbook run there might, to
	// check that a sync never merges or keeps them.
	dir := f.svc.CheckoutDir(r.ID)
	if err := os.WriteFile(filepath.Join(dir, "first.txt"), []byte("edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stray.txt"), []byte("stray\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := f.svc.Sync(context.Background(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Commit != want || got.Commit != src.Head(t) {
		t.Errorf("sync commit %s, want the source's %s", got.Commit, want)
	}
	if commit, branch := f.checkoutHead(t, r.ID); commit != want || branch != "main" {
		t.Errorf("checkout at %s on %s, want %s on main", commit, branch, want)
	}
	for name, wantHere := range map[string]bool{"first.txt": true, "new-work.txt": true, "old-work.txt": false, "stray.txt": false} {
		_, err := os.Stat(filepath.Join(dir, name))
		if here := err == nil; here != wantHere {
			t.Errorf("%s in the checkout: %v, want %v", name, here, wantHere)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "first.txt")); string(b) != "first\n" {
		t.Errorf("first.txt holds %q after the sync", b)
	}
	// No merge commit, and nothing of the old history on the branch.
	if out, err := repotest.Run(dir, "rev-list", "--count", "HEAD"); err != nil || strings.TrimSpace(out) != "2" {
		t.Errorf("checkout history: %q, %v", out, err)
	}
}

// Acceptance: a URL that does not exist returns clone_failed and leaves no
// folder and no record.
func TestConnectMissingRepository(t *testing.T) {
	f := newFixture(t, 0)
	missing := filepath.Join(t.TempDir(), "missing")
	_, err := f.svc.Connect(context.Background(), 1, input("ops", missing, ""))
	ge := wantGitError(t, err, OpConnect)
	if !strings.Contains(ge.Output, "does not exist") {
		t.Errorf("output %q does not carry git's text", ge.Output)
	}
	f.wantNothingLeft(t)
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Errorf("the missing source was created: %v", err)
	}
}

func TestConnectFailuresLeaveNothing(t *testing.T) {
	f := newFixture(t, 0)
	src := repotest.NewSource(t, "main")
	src.Git(t, "tag", "v1")
	empty := repotest.NewSource(t, "main")
	// An unborn branch: a repository with no commits on its HEAD branch.
	empty.Git(t, "switch", "--quiet", "--orphan", "nothing-yet")
	notRepo := t.TempDir()

	for _, c := range []struct {
		name, url, branch, output, message string
	}{
		{"missing-branch", src.Dir, "nope", "nope", "no branch named nope"},
		{"tag-not-branch", src.Dir, "v1", "", "no branch named v1"},
		{"no-commits", empty.Dir, "", "", "no commits"},
		{"not-a-repository", notRepo, "", "repository", "could not find a repository"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := f.svc.Connect(context.Background(), 1, input(c.name, c.url, c.branch))
			ge := wantGitError(t, err, OpConnect)
			if c.output != "" && !strings.Contains(ge.Output, c.output) {
				t.Errorf("output %q lacks %q", ge.Output, c.output)
			}
			if !strings.Contains(ge.Message, c.message) {
				t.Errorf("message %q lacks %q", ge.Message, c.message)
			}
			f.wantNothingLeft(t)
		})
	}
}

func TestConnectNameTaken(t *testing.T) {
	f := newFixture(t, 0)
	src := repotest.NewSource(t, "main")
	f.connect(t, input("ops", src.Dir, ""))
	_, err := f.svc.Connect(context.Background(), 1, input("ops", src.Dir, ""))
	if !errors.Is(err, ErrNameTaken) {
		t.Fatalf("error %v, want ErrNameTaken", err)
	}
	if names := f.reposEntries(t); !slices.Equal(names, []string{"1"}) {
		t.Errorf("repos folder holds %v, want [1]", names)
	}
}

// The insert's own check, for a name taken while the clone ran: the clone
// is removed and no folder is left under the id.
func TestConnectNameTakenDuringClone(t *testing.T) {
	f := newFixture(t, 0)
	src := repotest.NewSource(t, "main")
	staging, err := os.MkdirTemp(f.svc.reposDir, stagingPrefix)
	if err != nil {
		t.Fatal(err)
	}
	f.connect(t, input("ops", src.Dir, ""))
	r := Repository{ProjectID: 1, Name: "ops", URL: src.Dir, Branch: "main", Commit: src.Head(t), SyncedAt: time.Now().UTC(), CreatedAt: time.Now().UTC()}
	if _, err := f.svc.record(context.Background(), r, staging); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("record: %v, want ErrNameTaken", err)
	}
	if _, err := os.Stat(f.svc.CheckoutDir(2)); !os.IsNotExist(err) {
		t.Errorf("a folder was left for id 2: %v", err)
	}
}

// A folder that is in the way of the next checkout is not mangest's to
// remove, even though no record has its id: someone may have put it there,
// and it may be the very repository being connected. The new checkout
// takes the next free id instead, and later ones carry on from there.
func TestConnectLeavesAFolderInTheWayAlone(t *testing.T) {
	f := newFixture(t, 0)
	src := repotest.NewSource(t, "main")
	inTheWay := f.svc.CheckoutDir(1)
	if err := os.MkdirAll(inTheWay, 0o755); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(inTheWay, "keep.txt")
	if err := os.WriteFile(keep, []byte("not mangest's\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	r := f.connect(t, input("ops", src.Dir, ""))
	if r.ID != 2 {
		t.Errorf("connected as id %d, want 2, the first id whose folder is free", r.ID)
	}
	if b, err := os.ReadFile(keep); err != nil || string(b) != "not mangest's\n" {
		t.Errorf("the folder in the way was changed: %q, %v", b, err)
	}
	if entries, _ := os.ReadDir(inTheWay); len(entries) != 1 {
		t.Errorf("the folder in the way holds %d entries, want only keep.txt", len(entries))
	}
	if commit, _ := f.checkoutHead(t, r.ID); commit != src.Head(t) {
		t.Errorf("checkout at %s, want %s", commit, src.Head(t))
	}
	if next := f.connect(t, input("ops-2", src.Dir, "")); next.ID != 3 {
		t.Errorf("the next connect got id %d, want 3", next.ID)
	}
	if names := f.reposEntries(t); !slices.Equal(names, []string{"1", "2", "3"}) {
		t.Errorf("repos folder holds %v", names)
	}
}

// Review: a local source inside mangest's data folder is refused before
// git runs, however its path is written, and the source is left exactly
// as it was: refs, settings, and a file only the source has (checked by
// repotest.Source). The source here sits where the first checkout would
// go, so cloning it would have put a checkout over it.
func TestConnectRefusesSourceInsideDataFolder(t *testing.T) {
	f := newFixture(t, 0)
	src := repotest.NewSourceAt(t, f.svc.CheckoutDir(1), "main")
	src.Write(t, "only-here.txt", "only in the source\n")
	elsewhere := repotest.NewSourceAt(t, filepath.Join(f.data, "mine", "ops"), "main")

	links := t.TempDir()
	link := filepath.Join(links, "to-source")
	if err := os.Symlink(src.Dir, link); err != nil {
		t.Fatal(err)
	}
	toRepos := filepath.Join(links, "to-repos")
	if err := os.Symlink(filepath.Join(f.data, "repos"), toRepos); err != nil {
		t.Fatal(err)
	}
	// The source without ".git" on the end of its name: git tries the
	// name with ".git" added.
	bare := filepath.Join(f.data, "bare")
	if _, err := repotest.Run(f.data, "clone", "--quiet", "--bare", "--", elsewhere.Dir, bare+".git"); err != nil {
		t.Fatal(err)
	}

	for _, url := range []string{
		src.Dir,
		src.Dir + "/",
		src.Dir + "/.git",
		f.data + "/repos/../repos/1",
		"file://" + src.Dir,
		link,
		toRepos + "/1",
		// .. after a link goes up from where the link points.
		filepath.Join(toRepos, "1") + "/../1",
		elsewhere.Dir,
		bare,
		f.data,
	} {
		t.Run(url, func(t *testing.T) {
			_, err := f.svc.Connect(context.Background(), 1, input("inside", url, ""))
			var fe *FieldError
			if !errors.As(err, &fe) || fe.Field != "url" || !strings.Contains(fe.Message, "data folder") {
				t.Fatalf("error %v, want a url error about the data folder", err)
			}
		})
	}
	if names := f.reposEntries(t); !slices.Equal(names, []string{"1"}) {
		t.Errorf("repos folder holds %v, want only the source", names)
	}
	if list, err := f.svc.List(context.Background(), 1); err != nil || len(list) != 0 {
		t.Errorf("records: %+v, %v", list, err)
	}
	if b, err := os.ReadFile(filepath.Join(src.Dir, "only-here.txt")); err != nil || string(b) != "only in the source\n" {
		t.Errorf("the source's own file: %q, %v", b, err)
	}
}

// A source outside the data folder whose name only starts like the data
// folder's is not inside it.
func TestConnectSourceBesideDataFolder(t *testing.T) {
	f := newFixture(t, 0)
	// Beside the data folder, in the test's own temporary folder.
	src := repotest.NewSourceAt(t, f.data+"-beside", "main")
	if r := f.connect(t, input("ops", src.Dir, "")); r.Commit != src.Head(t) {
		t.Errorf("connected at %s, want %s", r.Commit, src.Head(t))
	}
}

func TestNewRemovesUnfinishedClones(t *testing.T) {
	data := t.TempDir()
	left := filepath.Join(data, "repos", stagingPrefix+"123")
	if err := os.MkdirAll(left, 0o755); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := New(st.DB(), Config{DataDir: data}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(left); !os.IsNotExist(err) {
		t.Errorf("an unfinished clone was kept: %v", err)
	}
}

func TestSyncFailures(t *testing.T) {
	f := newFixture(t, 0)

	t.Run("branch-deleted", func(t *testing.T) {
		src := repotest.NewSource(t, "main")
		src.Git(t, "branch", "feature")
		r := f.connect(t, input("deleted-branch", src.Dir, "feature"))
		src.Git(t, "branch", "--quiet", "--delete", "feature")
		_, err := f.svc.Sync(context.Background(), r.ID)
		ge := wantGitError(t, err, OpSync)
		if !strings.Contains(ge.Message, "no longer has a branch named feature") {
			t.Errorf("message %q", ge.Message)
		}
		if got, _ := f.svc.Get(context.Background(), 1, r.ID); copyOf(got) != copyOf(r) {
			t.Errorf("a failed sync changed the record: %+v, was %+v", got, r)
		}
	})

	t.Run("source-gone", func(t *testing.T) {
		src := repotest.NewSource(t, "main")
		r := f.connect(t, input("gone", src.Dir, ""))
		moved := src.Dir + "-moved"
		if err := os.Rename(src.Dir, moved); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Rename(moved, src.Dir) })
		_, err := f.svc.Sync(context.Background(), r.ID)
		ge := wantGitError(t, err, OpSync)
		if !strings.Contains(ge.Message, "could not reach") {
			t.Errorf("message %q", ge.Message)
		}
		if got, _ := f.svc.Get(context.Background(), 1, r.ID); copyOf(got) != copyOf(r) {
			t.Errorf("a failed sync changed the record: %+v, was %+v", got, r)
		}
		if commit, _ := f.checkoutHead(t, r.ID); commit != r.Commit {
			t.Errorf("a failed sync moved the checkout to %s", commit)
		}
	})

	t.Run("not-found", func(t *testing.T) {
		if _, err := f.svc.Sync(context.Background(), 999); !errors.Is(err, ErrNotFound) {
			t.Errorf("error %v, want ErrNotFound", err)
		}
	})
}

// wantAsBefore fails the test unless repository r's record, including
// synced_at, and its checkout are exactly as connect or the last sync left
// them, and the repos folder holds nothing but checkouts.
func (f fixture) wantAsBefore(t *testing.T, r Repository, files map[string]string) {
	t.Helper()
	// A failed sync is recorded on the repository (see
	// TestFailedSyncIsRecorded); the copy it names stays as it was.
	if got, err := f.svc.Get(context.Background(), 1, r.ID); err != nil || copyOf(got) != copyOf(r) {
		t.Errorf("record %+v, %v; want it unchanged: %+v", got, err, r)
	}
	if commit, branch := f.checkoutHead(t, r.ID); commit != r.Commit || branch != r.Branch {
		t.Errorf("checkout at %s on %s, want %s on %s", commit, branch, r.Commit, r.Branch)
	}
	dir := f.svc.CheckoutDir(r.ID)
	for name, want := range files {
		b, err := os.ReadFile(filepath.Join(dir, name))
		switch {
		case want == "" && !os.IsNotExist(err):
			t.Errorf("%s is in the checkout: %v", name, err)
		case want != "" && (err != nil || string(b) != want):
			t.Errorf("%s holds %q, %v; want %q", name, b, err, want)
		}
	}
	for _, name := range f.reposEntries(t) {
		if _, err := strconv.ParseInt(name, 10, 64); err != nil {
			t.Errorf("repos folder holds %s after the sync", name)
		}
	}
}

// Review: a sync that fails after git fetched the new commit leaves
// mangest's copy on the commit the record names, with its files, and the
// record and its synced_at unchanged. The new commit asks for a content
// filter that this machine's git settings make fail, so git can fetch the
// commit but not write its files.
func TestSyncFailureAfterFetchKeepsCheckout(t *testing.T) {
	f := newFixture(t, 0)
	src := repotest.NewSource(t, "main")
	r := f.connect(t, input("ops", src.Dir, ""))
	src.Write(t, ".gitattributes", "*.txt filter=broken\n")
	src.Git(t, "add", "--", ".gitattributes")
	next := src.Commit(t, "second")

	config := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(config, []byte("[filter \"broken\"]\n\tsmudge = false\n\trequired = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	_, err := f.svc.Sync(context.Background(), r.ID)
	os.Setenv("GIT_CONFIG_GLOBAL", os.DevNull) // as repotest.IsolateGit left it

	ge := wantGitError(t, err, OpSync)
	if !strings.Contains(ge.Output, "broken") {
		t.Errorf("output %q lacks git's text about the filter", ge.Output)
	}
	f.wantAsBefore(t, r, map[string]string{"first.txt": "first\n", "second.txt": "", ".gitattributes": ""})

	// Once the filter is gone, the same sync works.
	got, err := f.svc.Sync(context.Background(), r.ID)
	if err != nil || got.Commit != next {
		t.Fatalf("sync after the failure: %+v, %v", got, err)
	}
}

// Review: when the record cannot be saved after the checkout moved, the
// checkout is put back, so record and checkout still agree.
func TestSyncSaveFailureRestoresCheckout(t *testing.T) {
	f := newFixture(t, 0)
	src := repotest.NewSource(t, "main")
	r := f.connect(t, input("ops", src.Dir, ""))
	next := src.Commit(t, "second")
	if _, err := f.svc.db.Exec(`CREATE TRIGGER refuse_sync BEFORE UPDATE ON repositories
		BEGIN SELECT RAISE(ABORT, 'refused by the test'); END`); err != nil {
		t.Fatal(err)
	}

	_, err := f.svc.Sync(context.Background(), r.ID)
	if err == nil || !strings.Contains(err.Error(), "refused by the test") {
		t.Fatalf("error %v, want the save's", err)
	}
	f.wantAsBefore(t, r, map[string]string{"first.txt": "first\n", "second.txt": ""})

	if _, err := f.svc.db.Exec(`DROP TRIGGER refuse_sync`); err != nil {
		t.Fatal(err)
	}
	got, err := f.svc.Sync(context.Background(), r.ID)
	if err != nil || got.Commit != next {
		t.Fatalf("sync after the failure: %+v, %v", got, err)
	}
	if commit, _ := f.checkoutHead(t, r.ID); commit != next {
		t.Errorf("checkout at %s, want %s", commit, next)
	}
}

// Review: a folder in mangest's copy that lost its write permission, which
// made the in-place clean fail, no longer stops a sync, and the old copy
// is still removed, here and on delete.
func TestSyncReplacesCheckoutWithReadOnlyFolder(t *testing.T) {
	f := newFixture(t, 0)
	src := repotest.NewSource(t, "main")
	r := f.connect(t, input("ops", src.Dir, ""))
	locked := filepath.Join(f.svc.CheckoutDir(r.ID), "locked")
	if err := os.MkdirAll(filepath.Join(locked, "inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, "inner", "file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{filepath.Join(locked, "inner"), locked} {
		if err := os.Chmod(d, 0o500); err != nil {
			t.Fatal(err)
		}
	}
	next := src.Commit(t, "second")

	got, err := f.svc.Sync(context.Background(), r.ID)
	if err != nil || got.Commit != next {
		t.Fatalf("sync: %+v, %v", got, err)
	}
	if commit, _ := f.checkoutHead(t, r.ID); commit != next {
		t.Errorf("checkout at %s, want %s", commit, next)
	}
	if names := f.reposEntries(t); !slices.Equal(names, []string{"1"}) {
		t.Errorf("repos folder holds %v after the sync", names)
	}

	// The same folder in the new copy, then delete.
	if err := os.MkdirAll(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Delete(context.Background(), 1, r.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if names := f.reposEntries(t); len(names) != 0 {
		t.Errorf("repos folder holds %v after delete", names)
	}
}

// A start after mangest stopped in the middle of a sync puts a checkout
// that was moved aside back in place, and removes the rest.
func TestNewFinishesAnInterruptedSync(t *testing.T) {
	data := t.TempDir()
	repos := filepath.Join(data, "repos")
	for _, dir := range []string{
		// Stopped after moving checkout 1 aside, before moving the new
		// one in.
		filepath.Join(repos, syncPrefix+"1-11", "old", "kept-1"),
		filepath.Join(repos, syncPrefix+"1-11", "new", "dropped"),
		// Stopped after the new checkout 2 was in place.
		filepath.Join(repos, "2", "current-2"),
		filepath.Join(repos, syncPrefix+"2-22", "old", "dropped"),
		// Stopped while building the new copy of checkout 3.
		filepath.Join(repos, "3", "current-3"),
		filepath.Join(repos, syncPrefix+"3-33", "new", "dropped"),
		filepath.Join(repos, stagingPrefix+"44", "dropped"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := New(st.DB(), Config{DataDir: data}); err != nil {
		t.Fatal(err)
	}
	var got []string
	err = filepath.WalkDir(repos, func(path string, d fs.DirEntry, err error) error {
		if err == nil && path != repos {
			rel, _ := filepath.Rel(repos, path)
			got = append(got, filepath.ToSlash(rel))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"1", "1/kept-1", "2", "2/current-2", "3", "3/current-3"}; !slices.Equal(got, want) {
		t.Errorf("repos folder holds %v, want %v", got, want)
	}
}

// Review: after a stop with the new copy in place, a start makes the
// record and the checkout agree before anything reads the record, so the
// reported commit is the checkout's HEAD. Each case leaves the folders as
// a sync that stopped after its swap does: the new copy (the source's
// second commit) at repos/1 and the old one (the first) in the sync's
// folder. The record says what the sync had saved by then.
func TestNewSettlesAnInterruptedSync(t *testing.T) {
	const otherCommit = "0123456789abcdef0123456789abcdef01234567"
	cases := []struct {
		name string
		// record sets the record's commit and synced_at before the
		// start, given the record before the sync and after it.
		record func(before, after Repository) (string, time.Time)
		// want is the record expected after the start, and files what
		// the checkout must hold ("" for absent).
		want  func(before, after Repository) Repository
		files map[string]string
	}{{
		// The record was never saved, so the sync
		// did not happen and the old copy goes back.
		name:   "stopped before the record was saved",
		record: func(before, _ Repository) (string, time.Time) { return before.Commit, before.SyncedAt },
		want:   func(before, _ Repository) Repository { return before },
		files:  map[string]string{"first.txt": "first\n", "second.txt": ""},
	}, {
		name:   "stopped after the record was saved",
		record: func(_, after Repository) (string, time.Time) { return after.Commit, after.SyncedAt },
		want:   func(_, after Repository) Repository { return after },
		files:  map[string]string{"first.txt": "first\n", "second.txt": "second\n"},
	}, {
		// Not a state mangest leaves; the record follows the checkout.
		name:   "record names neither copy",
		record: func(before, _ Repository) (string, time.Time) { return otherCommit, before.SyncedAt },
		want: func(before, after Repository) Repository {
			before.Commit = after.Commit
			return before
		},
		files: map[string]string{"first.txt": "first\n", "second.txt": "second\n"},
	}}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t, 0)
			f.svc.now = func() time.Time { return time.Date(2026, 12, 6, 1, 0, 0, 0, time.UTC) }
			src := repotest.NewSource(t, "main")
			before := f.connect(t, input("ops", src.Dir, ""))
			hold := filepath.Join(t.TempDir(), "old")
			if err := os.CopyFS(hold, os.DirFS(f.svc.CheckoutDir(before.ID))); err != nil {
				t.Fatal(err)
			}
			src.Commit(t, "second")
			f.svc.now = func() time.Time { return time.Date(2026, 12, 6, 2, 0, 0, 0, time.UTC) }
			after, err := f.svc.Sync(context.Background(), before.ID)
			if err != nil || after.Commit == before.Commit || after.SyncedAt.Equal(before.SyncedAt) {
				t.Fatalf("sync: %+v, %v", after, err)
			}
			work := filepath.Join(f.data, "repos", syncPrefix+"1-77")
			if err := os.Mkdir(work, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(hold, filepath.Join(work, asideName)); err != nil {
				t.Fatal(err)
			}
			commit, synced := c.record(before, after)
			if _, err := f.svc.db.Exec(`UPDATE repositories SET commit_hash = ?, synced_at = ? WHERE id = ?`,
				commit, synced.Format(time.RFC3339), before.ID); err != nil {
				t.Fatal(err)
			}

			svc, err := New(f.svc.db, Config{DataDir: f.data})
			if err != nil {
				t.Fatalf("start: %v", err)
			}
			restarted := fixture{svc: svc, data: f.data}
			got, err := restarted.svc.Get(context.Background(), 1, before.ID)
			if err != nil {
				t.Fatal(err)
			}
			if head, _ := restarted.checkoutHead(t, before.ID); got.Commit != head {
				t.Errorf("record says commit %s, checkout HEAD is %s", got.Commit, head)
			}
			restarted.wantAsBefore(t, c.want(before, after), c.files)
			if names := restarted.reposEntries(t); !slices.Equal(names, []string{"1"}) {
				t.Errorf("repos folder holds %v after the start", names)
			}
		})
	}
}

func TestDelete(t *testing.T) {
	f := newFixture(t, 0)
	src := repotest.NewSource(t, "main")
	r := f.connect(t, input("ops", src.Dir, ""))
	if err := f.svc.Delete(context.Background(), 1, r.ID); err != nil {
		t.Fatal(err)
	}
	if names := f.reposEntries(t); len(names) != 0 {
		t.Errorf("repos folder holds %v after delete", names)
	}
	if _, err := f.svc.Get(context.Background(), 1, r.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("get after delete: %v", err)
	}
	if err := f.svc.Delete(context.Background(), 1, r.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete: %v", err)
	}
	// A deleted id is never given to a new repository.
	again := f.connect(t, input("ops", src.Dir, ""))
	if again.ID != 2 {
		t.Errorf("new repository got id %d, want 2", again.ID)
	}
}

// actions lists the actions of project 1's recorded events, oldest first.
func (f fixture) actions(t *testing.T) []string {
	t.Helper()
	rows, err := f.svc.db.Query(`SELECT action FROM audit_events WHERE project_id = 1 ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			t.Fatal(err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// Review: a delete whose record cannot be removed changes nothing: the
// record, its checkout and the trail stay as they were, and the repos
// folder holds no copy moved aside.
func TestDeleteSaveFailureKeepsRepository(t *testing.T) {
	f := newFixture(t, 0)
	src := repotest.NewSource(t, "main")
	r := f.connect(t, input("ops", src.Dir, ""))
	if _, err := f.svc.db.Exec(`CREATE TRIGGER refuse_delete BEFORE DELETE ON repositories
		BEGIN SELECT RAISE(ABORT, 'refused by the test'); END`); err != nil {
		t.Fatal(err)
	}

	err := f.svc.Delete(context.Background(), 1, r.ID)
	if err == nil || !strings.Contains(err.Error(), "refused by the test") {
		t.Fatalf("error %v, want the delete's", err)
	}
	f.wantAsBefore(t, r, map[string]string{"first.txt": "first\n"})
	if names := f.reposEntries(t); !slices.Equal(names, []string{"1"}) {
		t.Errorf("repos folder holds %v after the failed delete", names)
	}
	if got := f.actions(t); !slices.Equal(got, []string{"repository.connected"}) {
		t.Errorf("events %v after the failed delete", got)
	}

	if _, err := f.svc.db.Exec(`DROP TRIGGER refuse_delete`); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Delete(context.Background(), 1, r.ID); err != nil {
		t.Fatalf("delete after the failure: %v", err)
	}
	if names := f.reposEntries(t); len(names) != 0 {
		t.Errorf("repos folder holds %v after delete", names)
	}
	if got := f.actions(t); !slices.Equal(got, []string{"repository.connected", "repository.deleted"}) {
		t.Errorf("events %v after delete", got)
	}
}

// Review: a start after mangest stopped in the middle of a delete puts a
// checkout that was moved aside back when its record is still there, and
// removes it when the record is gone.
func TestNewSettlesAnInterruptedDelete(t *testing.T) {
	f := newFixture(t, 0)
	src := repotest.NewSource(t, "main")
	kept := f.connect(t, input("kept", src.Dir, ""))
	gone := f.connect(t, input("gone", src.Dir, ""))
	for _, id := range []int64{kept.ID, gone.ID} {
		if err := os.Rename(f.svc.CheckoutDir(id), filepath.Join(f.data, "repos", deletePrefix+strconv.FormatInt(id, 10))); err != nil {
			t.Fatal(err)
		}
	}
	// The delete of gone saved its record; the one of kept did not.
	if _, err := f.svc.db.Exec(`DELETE FROM repositories WHERE id = ?`, gone.ID); err != nil {
		t.Fatal(err)
	}

	svc, err := New(f.svc.db, Config{DataDir: f.data})
	if err != nil {
		t.Fatal(err)
	}
	restarted := fixture{svc: svc, data: f.data}
	restarted.wantAsBefore(t, kept, map[string]string{"first.txt": "first\n"})
	if names := restarted.reposEntries(t); !slices.Equal(names, []string{"1"}) {
		t.Errorf("repos folder holds %v after the start", names)
	}
}

// Concurrent syncs and a delete of one repository take turns instead of
// running git in one checkout at once.
func TestConcurrentSyncAndDelete(t *testing.T) {
	f := newFixture(t, 0)
	src := repotest.NewSource(t, "main")
	r := f.connect(t, input("ops", src.Dir, ""))
	src.Commit(t, "second")

	errs := make(chan error, 5)
	for range 4 {
		go func() {
			_, err := f.svc.Sync(context.Background(), r.ID)
			errs <- err
		}()
	}
	go func() { errs <- f.svc.Delete(context.Background(), 1, r.ID) }()
	for range 5 {
		if err := <-errs; err != nil && !errors.Is(err, ErrNotFound) {
			t.Errorf("unexpected error: %v", err)
		}
	}
	if names := f.reposEntries(t); len(names) != 0 {
		t.Errorf("repos folder holds %v after delete", names)
	}
	if n := len(f.svc.locks.m); n != 0 {
		t.Errorf("%d locks kept after every caller finished", n)
	}
}

func TestLockWaitEndsWithContext(t *testing.T) {
	f := newFixture(t, 0)
	unlock, err := f.svc.locks.lock(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := f.svc.Delete(ctx, 1, 1); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("delete while locked: %v", err)
	}
}

func TestValidate(t *testing.T) {
	ok := func(name, url string) Input { return input(name, url, "") }
	with := func(in Input, edit func(*Input)) Input { edit(&in); return in }
	cases := []struct {
		name  string
		in    Input
		field string
	}{
		{"local path", ok("ops", "/srv/git/ops"), ""},
		{"https", ok("ops", "https://example.com/team/ops.git"), ""},
		{"ssh url", ok("ops", "ssh://git@example.com:2222/team/ops.git"), ""},
		{"scp form", ok("ops", "git@example.com:team/ops.git"), ""},
		{"file url", ok("ops", "file:///srv/git/ops"), ""},
		{"branch", input("ops", "/srv/git/ops", "release/1.0"), ""},
		{"empty branch means default", with(ok("ops", "/srv/git/ops"), func(in *Input) { in.Branch = Some("") }), ""},

		{"no name", Input{URL: Some("/srv/git/ops")}, "name"},
		{"null name", with(ok("ops", "/x"), func(in *Input) { in.Name = Optional[string]{Sent: true, Null: true} }), "name"},
		{"bad name", ok("Ops", "/srv/git/ops"), "name"},
		{"no url", Input{Name: Some("ops")}, "url"},
		{"relative path", ok("ops", "srv/git/ops"), "url"},
		{"option", ok("ops", "--upload-pack=touch /tmp/x"), "url"},
		{"ext transport", ok("ops", "ext::sh -c touch% /tmp/x"), "url"},
		{"fd transport", ok("ops", "fd::3"), "url"},
		{"other scheme", ok("ops", "foo://example.com/x"), "url"},
		{"password in url", ok("ops", "https://user:secret@example.com/team/ops.git"), "url"},
		{"token in url", ok("ops", "https://ghp_token@example.com/team/ops.git"), "url"},
		{"password in ssh url", ok("ops", "ssh://git:secret@example.com/team/ops.git"), "url"},
		{"password in scp form", ok("ops", "git:secret@example.com:team/ops.git"), "url"},
		{"line break", ok("ops", "/srv/git/ops\n"), "url"},
		// Review: a token in a query or fragment would be stored, shown
		// and sent to the server by git.
		{"token in query", ok("ops", "https://example.com/team/ops.git?access_token=tok123"), "url"},
		{"token in fragment", ok("ops", "https://example.com/team/ops.git#tok123"), "url"},
		{"empty query", ok("ops", "https://example.com/team/ops.git?"), "url"},
		{"query after scheme in capitals", ok("ops", "HTTPS://example.com/team/ops.git?private_token=tok123"), "url"},
		{"query in ssh url", ok("ops", "ssh://git@example.com/team/ops.git?key=tok123"), "url"},
		{"query in git url", ok("ops", "git://example.com/team/ops.git?tok123"), "url"},
		{"fragment in file url", ok("ops", "file:///srv/git/ops#tok123"), "url"},
		{"query with login", ok("ops", "https://user:tok123@example.com/ops.git?x=1"), "url"},
		{"encoded question mark in path", ok("ops", "https://example.com/team/ops%3F.git"), ""},
		{"null branch", with(ok("ops", "/x"), func(in *Input) { in.Branch = Optional[string]{Sent: true, Null: true} }), "branch"},
		{"branch option", input("ops", "/x", "-x"), "branch"},
		{"branch with space", input("ops", "/x", "a b"), "branch"},
		{"branch with dots", input("ops", "/x", "a..b"), "branch"},
		{"branch lock", input("ops", "/x", "a.lock"), "branch"},
		{"branch HEAD", input("ops", "/x", "HEAD"), "branch"},
	}
	for _, v := range []string{"false", "true", "null", `"no"`} {
		cases = append(cases, struct {
			name  string
			in    Input
			field string
		}{"writable " + v, with(ok("ops", "/x"), func(in *Input) {
			if err := in.Writable.UnmarshalJSON([]byte(v)); err != nil {
				t.Fatal(err)
			}
		}), "writable"})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, ferr := c.in.Validate()
			switch {
			case c.field == "" && ferr != nil:
				t.Errorf("refused: %v", ferr)
			case c.field != "" && ferr == nil:
				t.Errorf("accepted, want a %s error", c.field)
			case c.field != "" && ferr.Field != c.field:
				t.Errorf("error for %s (%s), want %s", ferr.Field, ferr.Message, c.field)
			case ferr != nil && (strings.Contains(ferr.Message, "tok123") || strings.Contains(ferr.Message, "secret")):
				t.Errorf("message repeats the secret: %s", ferr.Message)
			}
		})
	}
}

func TestInputDecoding(t *testing.T) {
	var in Input
	if err := json.Unmarshal([]byte(`{"name": "ops", "url": "/x", "branch": "main", "writable": false}`), &in); err != nil {
		t.Fatal(err)
	}
	if in.Name.Value != "ops" || in.URL.Value != "/x" || in.Branch.Value != "main" || !in.Writable.Sent {
		t.Errorf("decoded %+v", in)
	}
	err := json.Unmarshal([]byte(`{"name": 5}`), &in)
	var typ *json.UnmarshalTypeError
	if !errors.As(err, &typ) || typ.Field != "name" {
		t.Errorf("wrong type: %v", err)
	}
	if err := json.Unmarshal([]byte(`{"Name": "ops"}`), &in); err == nil || !strings.Contains(err.Error(), `unknown field "Name"`) {
		t.Errorf("unknown field: %v", err)
	}
}

func TestGitEnvironment(t *testing.T) {
	t.Setenv("GIT_DIR", "/elsewhere")
	t.Setenv("GIT_TERMINAL_PROMPT", "1")
	t.Setenv("GIT_ALLOW_PROTOCOL", "ext")
	env := gitEnv()
	count := map[string]int{}
	values := map[string]string{}
	for _, kv := range env {
		name, value, _ := strings.Cut(kv, "=")
		count[name]++
		values[name] = value
	}
	if _, ok := values["GIT_DIR"]; ok {
		t.Error("GIT_DIR was passed to git")
	}
	for name, want := range map[string]string{
		"GIT_TERMINAL_PROMPT": "0", "GIT_ASKPASS": "", "SSH_ASKPASS_REQUIRE": "never",
		"GIT_ALLOW_PROTOCOL": allowedProtocols, "LC_ALL": "C",
	} {
		if values[name] != want || count[name] != 1 {
			t.Errorf("%s=%q set %d times, want %q once", name, values[name], count[name], want)
		}
	}
}

func TestDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		time.Second: "1 second", 30 * time.Second: "30 seconds",
		2 * time.Minute: "2 minutes", 90 * time.Second: "90 seconds",
	} {
		if got := duration(d); got != want {
			t.Errorf("duration(%v) = %q, want %q", d, got, want)
		}
	}
}
