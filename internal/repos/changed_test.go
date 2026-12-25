package repos

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"mangest/internal/ansible/ansibletest"
	"mangest/internal/audit"
	"mangest/internal/repos/repotest"
)

// Ruling D14 for the repository's git host (docs/api-slice-7.md, "A
// changed git host key"): the pins ssh is given, and
// addresses that are not a host.

var gitAdmin = audit.WithActor(context.Background(), audit.Actor{UserID: 1, Name: "admin"})

// gitServingSSH puts a stand-in ssh first on PATH that notes its arguments
// and serves the local repository src as if it were the remote, so a fetch
// over an ssh url works with no network.
func gitServingSSH(t *testing.T, src string) (log string) {
	t.Helper()
	log = filepath.Join(t.TempDir(), "ssh.log")
	ansibletest.StandIn(t, "ssh", "#!/bin/sh\nprintf '%s\\n' \"$*\" >> "+ansibletest.Quote(log)+"\nexec git upload-pack "+ansibletest.Quote(src)+"\n")
	return log
}

// refusingSSH puts a stand-in ssh first on PATH that refuses the host
// over its host key, as ssh does when the key changed.
func refusingSSH(t *testing.T) {
	t.Helper()
	ansibletest.StandIn(t, "ssh", "#!/bin/sh\necho '@    WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED!     @' >&2\necho 'Host key verification failed.' >&2\nexit 255\n")
}

// changedGitHost confirms key "old" for example.invalid, connects a
// repository there served from a local source, then makes the stand-in
// ssh-keyscan send key "new" and scans. It returns the repository and both
// fingerprints.
func changedGitHost(t *testing.T, f fixture) (r Repository, src *repotest.Source, change func(...string), oldFP, newFP string) {
	t.Helper()
	oldB64, oldFP := madeUpKey("git old")
	newB64, newFP := madeUpKey("git new")
	change = standInKeyscan(t, "x ssh-ed25519 "+oldB64)
	f.trust(t, sshURL, oldFP)
	src = repotest.NewSource(t, "main")
	r = f.connect(t, input("local", src.Dir, ""))
	if _, err := f.svc.db.Exec(`UPDATE repositories SET url = ? WHERE id = ?`, sshURL, r.ID); err != nil {
		t.Fatal(err)
	}
	change("x ssh-ed25519 " + newB64)
	p, err := f.svc.ProbeGitHostKey(gitAdmin, 1, r.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if p.ConfirmedFingerprint != oldFP || len(p.Keys) != 1 || p.Keys[0].SameAsConfirmed {
		t.Errorf("probe of a changed git host %+v", p)
	}
	return r, src, change, oldFP, newFP
}

func wantChangedHost(t *testing.T, err error, op string) {
	t.Helper()
	var ge *GitError
	if !errors.As(err, &ge) || ge.HostKey == nil || !ge.HostKey.Changed || ge.Op != op {
		t.Fatalf("error %v, want a %s GitError for a changed git host", err, op)
	}
	if !strings.Contains(ge.Message, "example.invalid") || !strings.Contains(ge.Message, "changed") {
		t.Errorf("message %q", ge.Message)
	}
}

func TestGitHostScanSeesAChangedKey(t *testing.T) {
	f := newFixture(t, 0)
	r, _, change, oldFP, newFP := changedGitHost(t, f)
	got, err := f.svc.Get(context.Background(), 1, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.HostKeyState != "changed" || got.HostKeyFingerprint != oldFP || got.HostKeyChangedFingerprint != newFP ||
		got.HostKeyChangedType != "ssh-ed25519" || got.HostKeyChangedAt == nil || got.HostKeyConfirmedAt == nil {
		t.Errorf("changed repository %+v", got)
	}
	if acts := f.actions(t); acts[len(acts)-1] != "project.git_host_key_changed" {
		t.Errorf("events %v", acts)
	}
	// A scan of the old key again does not clear it.
	oldB64, _ := madeUpKey("git old")
	change("x ssh-ed25519 " + oldB64)
	p, err := f.svc.ProbeGitHostKey(gitAdmin, 1, 0, sshURL)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Keys[0].SameAsConfirmed {
		t.Errorf("probe keys %+v", p.Keys)
	}
	if got, _ := f.svc.Get(context.Background(), 1, r.ID); got.HostKeyState != "changed" {
		t.Errorf("a scan of the old key cleared the mark: %+v", got)
	}
}

func TestChangedGitHostIsRefused(t *testing.T) {
	f := newFixture(t, 0)
	r, src, _, _, _ := changedGitHost(t, f)
	log := gitServingSSH(t, src.Dir)
	_, err := f.svc.Connect(context.Background(), 1, input("again", sshURL, ""))
	wantChangedHost(t, err, OpConnect)
	_, err = f.svc.Sync(context.Background(), r.ID)
	wantChangedHost(t, err, OpSync)
	pin, err := f.svc.Pin(context.Background(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = pin.Sync(context.Background())
	pin.Release()
	wantChangedHost(t, err, OpSync)
	if calls := readLog(t, log); calls != "" {
		t.Errorf("ssh ran: %q", calls)
	}
}

func TestKeepingAGitHostKey(t *testing.T) {
	f := newFixture(t, 0)
	r, src, change, oldFP, newFP := changedGitHost(t, f)
	change()
	res, err := f.svc.TrustGitHostKey(gitAdmin, 1, r.ID, "", oldFP)
	if err != nil {
		t.Fatal(err)
	}
	if res.HostKeyState != "changed" || res.HostKeyTrusted || res.Fingerprint != oldFP || len(res.Fingerprints) != 0 {
		t.Errorf("keep %+v", res)
	}
	if acts := f.actions(t); acts[len(acts)-1] != "project.git_host_key_kept" {
		t.Errorf("events %v", acts)
	}
	log := gitServingSSH(t, src.Dir)

	// A run's sync stays refused.
	pin, err := f.svc.Pin(context.Background(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = pin.Sync(context.Background())
	pin.Release()
	wantChangedHost(t, err, OpSync)
	_, err = f.svc.Connect(context.Background(), 1, input("again", sshURL, ""))
	wantChangedHost(t, err, OpConnect)
	if calls := readLog(t, log); calls != "" {
		t.Errorf("ssh ran for a refused sync: %q", calls)
	}

	// A sync by hand runs, against the kept key, and clears the mark.
	got, err := f.svc.Sync(gitAdmin, r.ID)
	if err != nil {
		t.Fatalf("sync by hand after a keep: %v", err)
	}
	if !strings.Contains(readLog(t, log), "example.invalid") {
		t.Errorf("ssh was not run for the sync: %q", readLog(t, log))
	}
	if got.HostKeyState != "confirmed" || got.HostKeyChangedFingerprint != "" {
		t.Errorf("after a sync by hand %+v", got)
	}
	acts := f.actions(t)
	if acts[len(acts)-1] != "project.git_host_key_change_cleared" {
		t.Errorf("events %v", acts)
	}
	_ = newFP
}

// A sync in which ssh refused the git host over its host key makes mangest
// scan it once.
func TestRefusedSyncScansTheGitHostOnce(t *testing.T) {
	f := newFixture(t, 0)
	oldB64, oldFP := madeUpKey("git old")
	newB64, newFP := madeUpKey("git new")
	change := standInKeyscan(t, "x ssh-ed25519 "+oldB64)
	f.trust(t, sshURL, oldFP)
	r := f.sshRepo(t, "ops", sshURL)
	change("x ssh-ed25519 " + newB64)
	refusingSSH(t)
	_, err := f.svc.Sync(gitAdmin, r.ID)
	wantGitError(t, err, OpSync)
	got, _ := f.svc.Get(context.Background(), 1, r.ID)
	if got.HostKeyState != "changed" || got.HostKeyChangedFingerprint != newFP {
		t.Errorf("after a refused sync %+v", got)
	}
	var n int
	if err := f.svc.db.QueryRow(`SELECT count(*) FROM audit_events WHERE action = 'project.git_host_key_changed' AND changes_json LIKE '%"sync"%'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("%d changed events found by sync, %v", n, err)
	}
}

func TestAcceptingTheNewGitHostKey(t *testing.T) {
	f := newFixture(t, 0)
	r, _, _, _, newFP := changedGitHost(t, f)
	res, err := f.svc.TrustGitHostKey(gitAdmin, 1, r.ID, "", newFP)
	if err != nil {
		t.Fatal(err)
	}
	if res.HostKeyState != "confirmed" || !res.HostKeyTrusted {
		t.Errorf("accept %+v", res)
	}
	newB64, _ := madeUpKey("git new")
	if b := readLog(t, f.gitFile()); b != "example.invalid ssh-ed25519 "+newB64+"\n" {
		t.Errorf("git file %q", b)
	}
	got, _ := f.svc.Get(context.Background(), 1, r.ID)
	if got.HostKeyState != "confirmed" || got.HostKeyFingerprint != newFP || got.HostKeyChangedFingerprint != "" || got.HostKeyConfirmedBy != "admin" {
		t.Errorf("after accepting %+v", got)
	}
}

// A git address whose host is not a host name or an IP address
// is refused, naming the field url, and never scanned.
func TestGitHostThatIsNotAHostIsRefused(t *testing.T) {
	f := newFixture(t, 0)
	standInKeyscan(t, "x ssh-ed25519 "+func() string { b, _ := madeUpKey("x"); return b }())
	for _, u := range []string{"git@-fnotes.env:x/y.git", "ssh://git@-fnotes.env/x/y.git", "ssh://git@evil.example,*/x.git", "ssh://evil.example,*:2222/x.git"} {
		var fe *FieldError
		if _, err := f.svc.Connect(context.Background(), 1, input("bad", u, "")); !errors.As(err, &fe) || fe.Field != "url" {
			t.Errorf("connect %s: %v, want a field error on url", u, err)
		}
		if _, err := f.svc.ProbeGitHostKey(gitAdmin, 1, 0, u); !errors.As(err, &fe) || fe.Field != "url" {
			t.Errorf("probe %s: %v", u, err)
		}
		if _, err := f.svc.TrustGitHostKey(gitAdmin, 1, 0, u, func() string { _, fp := madeUpKey("x"); return fp }()); !errors.As(err, &fe) || fe.Field != "url" {
			t.Errorf("confirm %s: %v", u, err)
		}
	}
	// A repository recorded before the rule.
	r := f.sshRepo(t, "old", "git@-fnotes.env:x/y.git")
	var fe *FieldError
	if _, err := f.svc.ProbeGitHostKey(gitAdmin, 1, r.ID, ""); !errors.As(err, &fe) || fe.Field != "url" {
		t.Errorf("probe of a recorded bad url: %v", err)
	}
}

// Git's ssh is given the three pins first.
func TestGitSSHPinsKeySourcesFirst(t *testing.T) {
	f := newFixture(t, 0)
	log := standInSSH(t)
	b64, fp := madeUpKey("ed25519")
	standInKeyscan(t, "x ssh-ed25519 "+b64)
	f.trust(t, sshURL, fp)
	_, err := f.svc.Connect(context.Background(), 1, input("ops", sshURL, ""))
	wantGitError(t, err, OpConnect)
	calls := strings.Split(strings.TrimSpace(readLog(t, log)), "\n")
	for _, c := range calls {
		if !strings.HasPrefix(c, "-o GlobalKnownHostsFile=/dev/null -o KnownHostsCommand=none -o UpdateHostKeys=no ") {
			t.Errorf("ssh called with %q, want the three pins first", c)
		}
	}
}
