//go:build unix

package repos

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"mangest/internal/ansible/ansibletest"
	"mangest/internal/repos/repotest"
	"mangest/internal/store"
)

// hangingSSH makes git's ssh a script that notes its pid and then waits,
// standing in for a server that never answers. It connects nowhere. The
// made-up key of example.invalid is confirmed first, since git reaches no
// host whose key is not.
func hangingSSH(t *testing.T, f fixture) (pidFile string) {
	t.Helper()
	b64, fp := madeUpKey("example.invalid")
	standInKeyscan(t, "example.invalid ssh-ed25519 "+b64)
	f.trust(t, "ssh://example.invalid/team/ops.git", fp)
	pidFile = filepath.Join(t.TempDir(), "pid")
	ansibletest.StandIn(t, "ssh", "#!/bin/sh\necho $$ > '"+pidFile+"'\nexec sleep 60\n")
	return pidFile
}

// checkStopped fails the test unless the process whose pid is in pidFile
// has exited. git's ssh is not mangest's child, so it is checked by pid.
func checkStopped(t *testing.T, pidFile string) {
	t.Helper()
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("the stand-in ssh never ran: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	for range 100 {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Errorf("the ssh git started (pid %d) was left running", pid)
}

func waitForFile(path string) {
	for range 500 {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// limit is the time limit the time-limit tests set. It leaves git time to
// start the stand-in ssh even on a busy machine, so the tests always see
// the ssh it started being stopped.
const limit = 3 * time.Second

// Acceptance: git has a time limit. When it passes, git and
// everything it started are stopped, and nothing is left.
//
// The limit runs from when git starts. Under the race detector on a busy
// machine, git once took longer than the limit to start its ssh: that try
// showed the limit, but not that the ssh is stopped, since there was none.
// Such a try is made again with a fresh stand-in, every other check still
// applied to it; the test passes only once a try saw the ssh start and be
// stopped, and fails if none of connectTries did.
func TestConnectTimeLimit(t *testing.T) {
	const connectTries = 5
	f := newFixture(t, limit)
	for try := 1; ; try++ {
		pidFile := hangingSSH(t, f)

		start := time.Now()
		_, err := f.svc.Connect(context.Background(), 1, input("slow", "ssh://example.invalid/team/ops.git", ""))
		elapsed := time.Since(start)
		var ge *GitError
		if !errors.As(err, &ge) || ge.Op != OpConnect || !strings.Contains(ge.Message, "did not finish within 3 seconds") {
			t.Fatalf("try %d: error %v, want a connect GitError for the time limit", try, err)
		}
		if elapsed > limit+waitDelay+2*time.Second {
			t.Errorf("try %d: took %v with a %v limit", try, elapsed, limit)
		}
		f.wantNothingLeft(t)
		// The stand-in writes its pid first thing. A file that is missing
		// or empty means git was stopped before its ssh got that far, so
		// nothing of it can be left running.
		if b, err := os.ReadFile(pidFile); err == nil && strings.TrimSpace(string(b)) != "" {
			checkStopped(t, pidFile)
			return
		}
		// Unless something git started outlived the stop and writes it
		// now, which is the failure this test is for.
		time.Sleep(time.Second)
		if b, err := os.ReadFile(pidFile); err == nil && strings.TrimSpace(string(b)) != "" {
			checkStopped(t, pidFile)
			t.Fatalf("try %d: the stand-in ssh started after Connect returned, so git was not stopped with everything it started", try)
		}
		if try == connectTries {
			t.Fatalf("in %d tries git never started the stand-in ssh within the %v limit, so no try showed the ssh being stopped", connectTries, limit)
		}
		t.Logf("try %d: git did not start the stand-in ssh within the %v limit; trying again", try, limit)
	}
}

func TestSyncTimeLimit(t *testing.T) {
	f := newFixture(t, time.Minute)
	src := repotest.NewSource(t, "main")
	r := f.connect(t, input("ops", src.Dir, ""))
	// Point the record at a remote that never answers.
	if _, err := f.svc.db.Exec(`UPDATE repositories SET url = ? WHERE id = ?`, "ssh://example.invalid/team/ops.git", r.ID); err != nil {
		t.Fatal(err)
	}
	f.svc.timeout = limit
	pidFile := hangingSSH(t, f)
	_, err := f.svc.Sync(context.Background(), r.ID)
	var ge *GitError
	if !errors.As(err, &ge) || ge.Op != OpSync || !strings.Contains(ge.Message, "did not finish") {
		t.Fatalf("error %v, want a sync GitError for the time limit", err)
	}
	checkStopped(t, pidFile)
	if commit, _ := f.checkoutHead(t, r.ID); commit != r.Commit {
		t.Errorf("a failed sync moved the checkout to %s", commit)
	}
}

func TestCallerLeavingStopsConnect(t *testing.T) {
	f := newFixture(t, time.Minute)
	pidFile := hangingSSH(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		waitForFile(pidFile)
		cancel()
	}()
	_, err := f.svc.Connect(ctx, 1, input("slow", "ssh://example.invalid/team/ops.git", ""))
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error %v, want context.Canceled", err)
	}
	f.wantNothingLeft(t)
	checkStopped(t, pidFile)
}

// helperData, set in a helper process's environment, is the data folder
// TestSyncHelperProcess syncs repository 1 of.
const helperData = "MANGEST_TEST_SYNC_HELPER_DATA"

// helperReady is the line the helper prints when it is ready to sync.
const helperReady = "mangest-sync-helper-ready"

// TestSyncHelperProcess is not a test of its own. TestRestartAfterSyncStoppedBeforeSave
// runs it in a second process as a mangest that syncs and is then killed.
func TestSyncHelperProcess(t *testing.T) {
	data := os.Getenv(helperData)
	if data == "" {
		t.Skip("runs only as the helper of TestRestartAfterSyncStoppedBeforeSave")
	}
	st, err := store.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc, err := New(st.DB(), Config{DataDir: data})
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println(helperReady)
	if _, err := bufio.NewReader(os.Stdin).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	_, err = svc.Sync(context.Background(), 1)
	fmt.Println("the sync returned:", err)
}

// Review: mangest killed after a sync put the new copy in place, but
// before it saved the record, and started again, reports the commit its
// checkout is on. The test holds the database's write lock, so the
// helper's save waits (up to the store's 5 second busy timeout) with the
// new copy in place, and kills the helper there.
func TestRestartAfterSyncStoppedBeforeSave(t *testing.T) {
	f := newFixture(t, 0)
	src := repotest.NewSource(t, "main")
	before := f.connect(t, input("ops", src.Dir, ""))
	next := src.Commit(t, "second")

	cmd := exec.Command(os.Args[0], "-test.run=^TestSyncHelperProcess$")
	// The helper's own temporary folders go where this test removes them,
	// since a killed helper cannot.
	cmd.Env = append(os.Environ(), helperData+"="+f.data, "TMPDIR="+t.TempDir())
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	var waitErr error
	output := make(chan string, 1)
	go func() {
		defer close(exited)
		var all strings.Builder
		lines := bufio.NewScanner(stdout)
		ready := false
		for lines.Scan() {
			all.WriteString(lines.Text() + "\n")
			if !ready && lines.Text() == helperReady {
				ready = true
				output <- ""
			}
		}
		if !ready {
			output <- all.String()
		}
		waitErr = cmd.Wait()
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-exited
	})
	if out := <-output; out != "" {
		<-exited
		t.Fatalf("the helper did not start: %v\n%s%s", waitErr, out, stderr.String())
	}

	tx, err := f.svc.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := io.WriteString(stdin, "sync\n"); err != nil {
		t.Fatal(err)
	}
	// The old copy is moved aside first, then the new one moved in; both
	// seen in that order means the swap is done.
	repos := filepath.Join(f.data, "repos")
	for swapped := false; !swapped; {
		select {
		case <-exited:
			t.Fatalf("the helper stopped before its sync swapped the copies: %v\n%s", waitErr, stderr.String())
		case <-time.After(2 * time.Millisecond):
		}
		aside, _ := filepath.Glob(filepath.Join(repos, syncPrefix+"1-*", asideName))
		if len(aside) > 0 {
			_, err := os.Stat(filepath.Join(f.svc.CheckoutDir(before.ID), ".git"))
			swapped = err == nil
		}
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-exited
	if cmd.ProcessState == nil || cmd.ProcessState.Exited() {
		t.Fatalf("the helper finished instead of being killed while saving: %v\n%s", waitErr, stderr.String())
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}

	// Where the kill left things: the new copy in place, the record old.
	if commit, _ := f.checkoutHead(t, before.ID); commit != next {
		t.Fatalf("checkout at %s after the kill, want the new commit %s", commit, next)
	}
	if got, err := f.svc.Get(context.Background(), 1, before.ID); err != nil || got != before {
		t.Fatalf("record %+v, %v after the kill, want it unsaved: %+v", got, err, before)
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
		t.Errorf("after the start the record says commit %s, checkout HEAD is %s", got.Commit, head)
	}
	restarted.wantAsBefore(t, before, map[string]string{"first.txt": "first\n", "second.txt": ""})

	// The interrupted sync can simply be done again.
	if got, err := restarted.svc.Sync(context.Background(), before.ID); err != nil || got.Commit != next {
		t.Fatalf("sync after the start: %+v, %v", got, err)
	}
	if commit, _ := restarted.checkoutHead(t, before.ID); commit != next {
		t.Errorf("checkout at %s, want %s", commit, next)
	}
}

// Acceptance: git runs with no terminal and no prompts, so a
// private repository without credentials fails at once. The local server
// asks for a login on every request. Prompts are off twice over:
// credential.interactive=false makes git give up before it would prompt
// ("unable to get password from user"), and GIT_TERMINAL_PROMPT=0 would
// stop a terminal prompt ("terminal prompts disabled"). The prompt program
// here leaves a mark if git ever runs it.
func TestPrivateRepositoryFailsWithoutPrompting(t *testing.T) {
	f := newFixture(t, time.Minute)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Basic realm="private"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer ts.Close()
	dir := t.TempDir()
	mark := filepath.Join(dir, "asked")
	askpass := filepath.Join(dir, "askpass")
	if err := os.WriteFile(askpass, []byte("#!/bin/sh\necho \"$*\" >> '"+mark+"'\necho guess\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_ASKPASS", askpass)
	t.Setenv("SSH_ASKPASS", askpass)

	start := time.Now()
	_, err := f.svc.Connect(context.Background(), 1, input("private", ts.URL+"/team/ops.git", ""))
	elapsed := time.Since(start)
	ge := wantGitError(t, err, OpConnect)
	if !strings.Contains(ge.Output, "unable to get password from user") && !strings.Contains(ge.Output, "terminal prompts disabled") {
		t.Errorf("output %q: git did not refuse to prompt", ge.Output)
	}
	if !strings.Contains(ge.Message, "log in") {
		t.Errorf("message %q", ge.Message)
	}
	if elapsed > 10*time.Second {
		t.Errorf("took %v", elapsed)
	}
	f.wantNothingLeft(t)

	// With credential.interactive turned back on, the environment alone
	// still stops every prompt.
	_, err = runGit(context.Background(), dir, "", "-c", "credential.interactive=true", "ls-remote", "--", ts.URL+"/team/ops.git")
	var fl *failure
	if !errors.As(err, &fl) || !strings.Contains(fl.output, "terminal prompts disabled") {
		t.Errorf("with credential.interactive on: %v", err)
	}
	if b, err := os.ReadFile(mark); err == nil {
		t.Errorf("git ran a prompt program: %s", b)
	}
}

// Review: a delete that cannot move the checkout out of the way, here
// because the repos folder lost its write permission, changes nothing:
// the record, its checkout and the trail stay as they were. A checkout
// folder that lost its own write permission is still removed.
func TestDeleteWithReadOnlyFolders(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes to a folder without write permission")
	}
	f := newFixture(t, 0)
	src := repotest.NewSource(t, "main")
	r := f.connect(t, input("ops", src.Dir, ""))
	repos := filepath.Join(f.data, "repos")
	if err := os.Chmod(repos, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(repos, 0o700) })

	if err := f.svc.Delete(context.Background(), 1, r.ID); err == nil {
		t.Fatal("delete in a read-only repos folder succeeded")
	}
	if err := os.Chmod(repos, 0o700); err != nil {
		t.Fatal(err)
	}
	f.wantAsBefore(t, r, map[string]string{"first.txt": "first\n"})
	if names := f.reposEntries(t); len(names) != 1 || names[0] != "1" {
		t.Errorf("repos folder holds %v after the failed delete", names)
	}
	if got := f.actions(t); len(got) != 1 || got[0] != "repository.connected" {
		t.Errorf("events %v after the failed delete", got)
	}

	checkout := f.svc.CheckoutDir(r.ID)
	if err := os.Chmod(checkout, 0o500); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Delete(context.Background(), 1, r.ID); err != nil {
		t.Fatalf("delete of a read-only checkout: %v", err)
	}
	if names := f.reposEntries(t); len(names) != 0 {
		t.Errorf("repos folder holds %v after delete", names)
	}
	if _, err := f.svc.Get(context.Background(), 1, r.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("get after delete: %v", err)
	}
}
