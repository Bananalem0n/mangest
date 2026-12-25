//go:build unix

package repos

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"mangest/internal/ansible/ansibletest"
	"mangest/internal/credentials"
	"mangest/internal/repos/repotest"
	"mangest/internal/secrets"
	"mangest/internal/store"
)

// loseCheckout removes repository id's checkout, as a restored backup,
// which holds none, leaves it.
func (f fixture) loseCheckout(t *testing.T, id int64) {
	t.Helper()
	if err := os.RemoveAll(f.svc.CheckoutDir(id)); err != nil {
		t.Fatal(err)
	}
}

// wantNoCopy fails the test unless repository r's failed re-clone is on its
// record and left nothing in the repos folder.
func (f fixture) wantNoCopy(t *testing.T, r Repository) Repository {
	t.Helper()
	if names := f.reposEntries(t); len(names) != 0 {
		t.Errorf("repos folder holds %v after a failed re-clone", names)
	}
	got, err := f.svc.Get(context.Background(), 1, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.SyncStatus != SyncFailed || got.SyncError == "" || got.SyncFailedAt == nil || got.Commit != r.Commit {
		t.Errorf("record %+v, want a failed sync at commit %s", got, r.Commit)
	}
	if strings.Contains(got.SyncError, "onnect") {
		t.Errorf("the message sends the user to connect again: %q", got.SyncError)
	}
	return got
}

// A restored data folder has the records but no checkouts. A sync gets the
// copy again and ends as any other sync does, at the source's commit now.
func TestSyncClonesAMissingCheckoutAgain(t *testing.T) {
	for _, c := range []struct {
		name string
		lose func(t *testing.T, dir string)
	}{
		{"no-folder", func(t *testing.T, dir string) {
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
		}},
		{"no-git-folder", func(t *testing.T, dir string) {
			if err := os.RemoveAll(filepath.Join(dir, ".git")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "stray.txt"), []byte("stray\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"git-folder-not-usable", func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, ".git", "HEAD")); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t, 0)
			src := repotest.NewSource(t, "main")
			src.Git(t, "branch", "feature")
			src.Git(t, "checkout", "--quiet", "feature")
			r := f.connect(t, input("ops", src.Dir, "feature"))
			next := src.Commit(t, "second")
			// The recorded branch is cloned, not the source's default one.
			src.Git(t, "checkout", "--quiet", "main")
			c.lose(t, f.svc.CheckoutDir(r.ID))

			got, err := f.svc.Sync(context.Background(), r.ID)
			if err != nil {
				t.Fatalf("sync: %v", err)
			}
			if got.ID != r.ID || got.Commit != next || got.SyncStatus != SyncOK {
				t.Errorf("synced %+v, want %s", got, next)
			}
			if rec, err := f.svc.Get(context.Background(), 1, r.ID); err != nil || rec != got {
				t.Errorf("record %+v, %v; want %+v", rec, err, got)
			}
			if commit, branch := f.checkoutHead(t, r.ID); commit != next || branch != "feature" {
				t.Errorf("checkout at %s on %s, want %s on feature", commit, branch, next)
			}
			if names := f.reposEntries(t); !slices.Equal(names, []string{"1"}) {
				t.Errorf("repos folder holds %v", names)
			}
			if err := f.svc.Export(context.Background(), r.ID, r.Commit, filepath.Join(t.TempDir(), "older")); err != nil {
				t.Errorf("the branch's older commit cannot be read: %v", err)
			}

			// From here it is an ordinary checkout.
			src.Git(t, "checkout", "--quiet", "feature")
			third := src.Commit(t, "third")
			if got, err := f.svc.Sync(context.Background(), r.ID); err != nil || got.Commit != third {
				t.Errorf("the next sync: %+v, %v; want %s", got, err, third)
			}
		})
	}
}

// The sync a run does goes through a Pin, and gets the copy again too.
func TestPinSyncClonesAMissingCheckoutAgain(t *testing.T) {
	f := newFixture(t, 0)
	src := repotest.NewSource(t, "main")
	r := f.connect(t, input("ops", src.Dir, ""))
	f.loseCheckout(t, r.ID)
	pin, err := f.svc.Pin(context.Background(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer pin.Release()
	if got, err := pin.Sync(context.Background()); err != nil || got.Commit != r.Commit {
		t.Fatalf("sync: %+v, %v", got, err)
	}
	if err := pin.Export(context.Background(), r.ID, r.Commit, filepath.Join(t.TempDir(), "files")); err != nil {
		t.Errorf("export: %v", err)
	}
}

func TestFailedRecloneIsRecordedAndTriedAgain(t *testing.T) {
	f := newFixture(t, 0)
	src := repotest.NewSource(t, "main")
	r := f.connect(t, input("ops", src.Dir, ""))
	f.loseCheckout(t, r.ID)
	moved := src.Dir + "-moved"
	if err := os.Rename(src.Dir, moved); err != nil {
		t.Fatal(err)
	}
	_, err := f.svc.Sync(context.Background(), r.ID)
	if rerr := os.Rename(moved, src.Dir); rerr != nil {
		t.Fatal(rerr)
	}
	ge := wantGitError(t, err, OpSync)
	if !strings.Contains(ge.Message, "could not reach") {
		t.Errorf("message %q", ge.Message)
	}
	if got := f.wantNoCopy(t, r); got.SyncError != ge.Message || got.SyncDetail != ge.Output {
		t.Errorf("record %+v, want %+v", got, ge)
	}

	got, err := f.svc.Sync(context.Background(), r.ID)
	if err != nil || got.Commit != r.Commit || got.SyncStatus != SyncOK || got.SyncError != "" {
		t.Fatalf("sync once the source is back: %+v, %v", got, err)
	}
}

// A copy whose record cannot be saved does not stay: record and checkout
// agree again, both without a copy.
func TestRecloneSaveFailureLeavesNoCheckout(t *testing.T) {
	f := newFixture(t, 0)
	src := repotest.NewSource(t, "main")
	r := f.connect(t, input("ops", src.Dir, ""))
	f.loseCheckout(t, r.ID)
	if _, err := f.svc.db.Exec(`CREATE TRIGGER refuse_sync BEFORE UPDATE ON repositories
		BEGIN SELECT RAISE(ABORT, 'refused by the test'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Sync(context.Background(), r.ID); err == nil || !strings.Contains(err.Error(), "refused by the test") {
		t.Fatalf("error %v, want the save's", err)
	}
	if names := f.reposEntries(t); len(names) != 0 {
		t.Errorf("repos folder holds %v", names)
	}
	if _, err := f.svc.db.Exec(`DROP TRIGGER refuse_sync`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Sync(context.Background(), r.ID); err != nil {
		t.Fatalf("sync after the failure: %v", err)
	}
}

// A mangest killed between moving the new copy in and saving its record:
// the start makes the record say what the checkout holds.
func TestStartSettlesAnInterruptedReclone(t *testing.T) {
	f := newFixture(t, 0)
	src := repotest.NewSource(t, "main")
	r := f.connect(t, input("ops", src.Dir, ""))
	next := src.Commit(t, "second")
	if _, err := f.svc.Sync(context.Background(), r.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.db.Exec(`UPDATE repositories SET commit_hash = ? WHERE id = ?`, r.Commit, r.ID); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.data, "repos", syncPrefix+"1-x", asideName), 0o700); err != nil {
		t.Fatal(err)
	}
	svc, err := New(f.svc.db, Config{DataDir: f.data})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := svc.Get(context.Background(), 1, r.ID); err != nil || got.Commit != next {
		t.Errorf("record %+v, %v; the checkout is at %s", got, err, next)
	}
	if names := f.reposEntries(t); !slices.Equal(names, []string{"1"}) {
		t.Errorf("repos folder holds %v", names)
	}
}

// A caller that leaves during the clone leaves no half-built copy, and the
// record says there is none.
func TestInterruptedRecloneIsRecorded(t *testing.T) {
	f := newFixture(t, time.Minute)
	r := f.sshRepo(t, "ops", "ssh://example.invalid/team/ops.git")
	f.loseCheckout(t, r.ID)
	pidFile := hangingSSH(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		waitForFile(pidFile)
		cancel()
	}()
	if _, err := f.svc.Sync(ctx, r.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("error %v, want context.Canceled", err)
	}
	checkStopped(t, pidFile)
	f.wantNoCopy(t, r)
}

func TestRecloneTimesOut(t *testing.T) {
	f := newFixture(t, limit)
	r := f.sshRepo(t, "ops", "ssh://example.invalid/team/ops.git")
	f.loseCheckout(t, r.ID)
	pidFile := hangingSSH(t, f)
	_, err := f.svc.Sync(context.Background(), r.ID)
	var ge *GitError
	if !errors.As(err, &ge) || ge.Op != OpSync || !strings.Contains(ge.Message, "did not finish") {
		t.Fatalf("error %v, want a sync that timed out", err)
	}
	checkStopped(t, pidFile)
	f.wantNoCopy(t, r)
}

// No git runs for a host whose key nobody confirmed, and once it is, ssh
// reads only the project's git host key file, as in a normal sync.
func TestRecloneChecksTheGitHost(t *testing.T) {
	f := newFixture(t, 0)
	log := standInSSH(t)
	r := f.sshRepo(t, "ops", sshURL)
	f.loseCheckout(t, r.ID)
	_, err := f.svc.Sync(context.Background(), r.ID)
	ge := wantUntrustedHost(t, err, OpSync, "example.invalid", 22)
	if ge.HostKey.Repository == nil || ge.HostKey.Repository.ID != r.ID {
		t.Errorf("repository %+v", ge.HostKey.Repository)
	}
	if got := readLog(t, log); got != "" {
		t.Errorf("ssh ran for an unconfirmed host: %s", got)
	}
	f.wantNoCopy(t, r)

	b64, fp := madeUpKey("ed25519")
	standInKeyscan(t, "x ssh-ed25519 "+b64)
	f.trust(t, sshURL, fp)
	_, err = f.svc.Sync(context.Background(), r.ID)
	wantGitError(t, err, OpSync)
	call := readLog(t, log)
	for _, want := range []string{"-o StrictHostKeyChecking=yes", "-o BatchMode=yes",
		`-o UserKnownHostsFile="` + f.gitFile() + `"`, "-o GlobalKnownHostsFile=/dev/null", "example.invalid"} {
		if !strings.Contains(call, want) {
			t.Errorf("ssh called with %q, want %q in it", call, want)
		}
	}
	f.wantNoCopy(t, r)
}

// The re-clone signs in with the repository's stored credential as a normal
// sync does: the same ssh command, from a sign-in folder gone after it, and
// a token git's text repeats is in neither the error nor the record.
func TestRecloneSignsInAsASyncDoes(t *testing.T) {
	// A key made for this test, which no server knows.
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		kind, secret, wantCall, wantOutput string
	}{
		{credentials.KindGitSSHKey, string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
			"/id_key -o IdentitiesOnly=yes", "refused"},
		{credentials.KindGitToken, "made-up-secret-value", "-o StrictHostKeyChecking=yes", "refused for [secret hidden]"},
	} {
		t.Run(c.kind, func(t *testing.T) {
			data := t.TempDir()
			st, err := store.Open(context.Background(), data)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { st.Close() })
			key, err := secrets.GenerateKey()
			if err != nil {
				t.Fatal(err)
			}
			creds, err := credentials.New(st.DB(), key)
			if err != nil {
				t.Fatal(err)
			}
			svc, err := New(st.DB(), Config{DataDir: data, Credentials: creds})
			if err != nil {
				t.Fatal(err)
			}
			f := fixture{svc: svc, data: data}
			cred, err := creds.Create(context.Background(), 1, "login", c.kind, c.secret)
			if err != nil {
				t.Fatal(err)
			}
			b64, fp := madeUpKey("ed25519")
			standInKeyscan(t, "x ssh-ed25519 "+b64)
			f.trust(t, sshURL, fp)
			r := f.sshRepo(t, "ops", sshURL)
			if _, _, err := svc.SetAuthCredential(context.Background(), 1, r.ID, &cred.ID); err != nil {
				t.Fatal(err)
			}
			said := "refused"
			if c.kind == credentials.KindGitToken {
				said += " for " + c.secret
			}
			log := filepath.Join(t.TempDir(), "ssh.log")
			ansibletest.StandIn(t, "ssh", "#!/bin/sh\nprintf '%s\\n' \"$*\" >> "+ansibletest.Quote(log)+"\necho '"+said+"' >&2\nexit 255\n")

			sync := func() *GitError {
				t.Helper()
				_, err := svc.Sync(context.Background(), r.ID)
				ge := wantGitError(t, err, OpSync)
				got, err := svc.Get(context.Background(), 1, r.ID)
				if err != nil {
					t.Fatal(err)
				}
				for _, s := range []string{ge.Error(), ge.Output, got.SyncError, got.SyncDetail} {
					if strings.Contains(s, c.secret) {
						t.Errorf("the secret is in %q", s)
					}
				}
				if left, _ := filepath.Glob(filepath.Join(data, "tmp", "*")); len(left) != 0 {
					t.Errorf("sign-in folders left: %v", left)
				}
				return ge
			}
			normal := sync()
			f.loseCheckout(t, r.ID)
			again := sync()
			f.wantNoCopy(t, r)
			if again.Message != normal.Message || !strings.Contains(again.Output, c.wantOutput) {
				t.Errorf("re-clone failed with %q / %q, a sync with %q / %q", again.Message, again.Output, normal.Message, normal.Output)
			}
			calls := strings.Split(strings.TrimSpace(readLog(t, log)), "\n")
			if len(calls) != 2 {
				t.Fatalf("ssh calls %q, want one for each sync", calls)
			}
			folder := regexp.MustCompile(`mangest-git-auth-\d+`)
			if a, b := folder.ReplaceAllString(calls[0], ""), folder.ReplaceAllString(calls[1], ""); a != b || !strings.Contains(b, c.wantCall) {
				t.Errorf("the re-clone called ssh with\n%s\na sync with\n%s", b, a)
			}
		})
	}
}

// A data folder restored inside the repository it once copied would be
// cloned into itself: refused as a connect refuses it.
func TestRecloneRefusesASourceThatHoldsTheDataFolder(t *testing.T) {
	f := newFixture(t, 0)
	r := f.sshRepo(t, "ops", f.data)
	f.loseCheckout(t, r.ID)
	_, err := f.svc.Sync(context.Background(), r.ID)
	if ge := wantGitError(t, err, OpSync); !strings.Contains(ge.Message, "data folder") {
		t.Errorf("message %q", ge.Message)
	}
	f.wantNoCopy(t, r)
}

// A folder that is there without its history is a missing copy to every
// reader, not a repository with no files.
func TestReadersOfAMissingCheckout(t *testing.T) {
	f := newFixture(t, 0)
	src := repotest.NewSource(t, "main")
	r := f.connect(t, input("ops", src.Dir, ""))
	ctx := context.Background()
	for _, path := range []string{filepath.Join(f.svc.CheckoutDir(r.ID), ".git"), f.svc.CheckoutDir(r.ID)} {
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
		_, scanErr := f.svc.Scan(ctx, r.ID)
		_, folderErr := f.svc.ReadFolder(ctx, r.ID, r.Commit, "tasks", 1<<10)
		_, fileErr := f.svc.ReadFile(ctx, r.ID, r.Commit, "first.txt", 1<<10)
		exportErr := f.svc.Export(ctx, r.ID, r.Commit, filepath.Join(t.TempDir(), "files"))
		for name, err := range map[string]error{"scan": scanErr, "read folder": folderErr, "read file": fileErr, "export": exportErr} {
			if !errors.Is(err, ErrCheckoutMissing) {
				t.Errorf("%s without %s: %v, want ErrCheckoutMissing", name, filepath.Base(path), err)
			}
		}
	}
}
