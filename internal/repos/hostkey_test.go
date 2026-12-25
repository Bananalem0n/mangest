package repos

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"mangest/internal/ansible/ansibletest"
	"mangest/internal/credentials"
	"mangest/internal/repos/repotest"
	"mangest/internal/secrets"
	"mangest/internal/servers"
	"mangest/internal/store"
)

// madeUpKey is the base64 of a made-up host key and its fingerprint.
func madeUpKey(seed string) (b64, fp string) {
	blob := []byte("made-up host key " + seed)
	sum := sha256.Sum256(blob)
	return base64.StdEncoding.EncodeToString(blob), "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

// standInKeyscan puts a stand-in ssh-keyscan first on PATH that prints
// lines for whatever host it is asked; change rewrites them.
func standInKeyscan(t *testing.T, lines ...string) (change func(lines ...string)) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "out")
	change = func(lines ...string) {
		if err := os.WriteFile(out, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	change(lines...)
	ansibletest.StandIn(t, "ssh-keyscan", "#!/bin/sh\ncat "+ansibletest.Quote(out)+"\n")
	return change
}

// standInSSH puts a stand-in ssh first on PATH that notes its arguments
// and fails, as an unreachable host does. It returns the log it writes.
func standInSSH(t *testing.T) (log string) {
	t.Helper()
	log = filepath.Join(t.TempDir(), "ssh.log")
	ansibletest.StandIn(t, "ssh", "#!/bin/sh\nprintf '%s\\n' \"$*\" >> "+ansibletest.Quote(log)+"\necho 'ssh: stand-in' >&2\nexit 255\n")
	return log
}

func readLog(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return string(b)
}

const sshURL = "ssh://git@example.invalid/team/ops.git"

func (f fixture) gitFile() string {
	return filepath.Join(f.data, "projects", "1", "known_hosts.d", "git")
}

func (f fixture) trust(t *testing.T, url, fp string) GitHostKeyResult {
	t.Helper()
	res, err := f.svc.TrustGitHostKey(context.Background(), 1, 0, url, fp)
	if err != nil {
		t.Fatalf("trust %s %s: %v", url, fp, err)
	}
	return res
}

func (f fixture) gitKeyRows(t *testing.T) []string {
	t.Helper()
	rows, err := f.svc.db.Query(`SELECT address, port, trusted, key_type, fingerprint FROM git_host_keys ORDER BY address, port`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var (
			addr, typ, fp string
			port, trusted int
		)
		if err := rows.Scan(&addr, &port, &trusted, &typ, &fp); err != nil {
			t.Fatal(err)
		}
		out = append(out, strings.Join([]string{addr, strconv.Itoa(port), strconv.Itoa(trusted), typ, fp}, " "))
	}
	return out
}

// sshRepo connects a repository from a folder on this machine, then
// points its record at url, which no test can reach.
func (f fixture) sshRepo(t *testing.T, name, url string) Repository {
	t.Helper()
	src := repotest.NewSource(t, "main")
	r := f.connect(t, input(name, src.Dir, ""))
	if _, err := f.svc.db.Exec(`UPDATE repositories SET url = ? WHERE id = ?`, url, r.ID); err != nil {
		t.Fatal(err)
	}
	r.URL = url
	return r
}

func wantUntrustedHost(t *testing.T, err error, op, host string, port int) *GitError {
	t.Helper()
	var ge *GitError
	if !errors.As(err, &ge) || ge.HostKey == nil {
		t.Fatalf("error %v, want a GitError for an unconfirmed git host", err)
	}
	if ge.Op != op || ge.HostKey.Host != host || ge.HostKey.Port != port {
		t.Errorf("op %s host %s port %d, want %s %s %d", ge.Op, ge.HostKey.Host, ge.HostKey.Port, op, host, port)
	}
	if !strings.Contains(ge.Message, host) || !strings.Contains(ge.Message, "not confirmed") {
		t.Errorf("message %q", ge.Message)
	}
	return ge
}

func TestSSHHost(t *testing.T) {
	for _, c := range []struct {
		url  string
		host string
		port int
	}{
		{"ssh://git@Example.COM:2222/team/ops.git", "example.com", 2222},
		{"ssh://example.com/team/ops.git", "example.com", 22},
		{"git+ssh://git@example.com/x.git", "example.com", 22},
		{"ssh+git://example.com:2200/x.git", "example.com", 2200},
		{"ssh://[2001:db8::1]:2222/x.git", "2001:db8::1", 2222},
		{"git@github.com:team/ops.git", "github.com", 22},
		{"github.com:team/ops.git", "github.com", 22},
		{"git@[2001:db8::1]:team/ops.git", "2001:db8::1", 22},
		{"https://example.com/team/ops.git", "", 0},
		{"http://example.com/team/ops.git", "", 0},
		{"git://example.com/team/ops.git", "", 0},
		{"file:///srv/ops.git", "", 0},
		{"/srv/ops.git", "", 0},
	} {
		host, port, ok := sshHost(c.url)
		if host != c.host || port != c.port || ok != (c.host != "") {
			t.Errorf("%s: %q %d %v, want %q %d", c.url, host, port, ok, c.host, c.port)
		}
	}
}

func TestGitHostProbeOnlyLooks(t *testing.T) {
	f := newFixture(t, 0)
	b64ED, fpED := madeUpKey("ed25519")
	b64RSA, fpRSA := madeUpKey("rsa")
	standInKeyscan(t, "x ssh-ed25519 "+b64ED, "x ssh-rsa "+b64RSA, "x ssh-rsa "+b64RSA)
	p, err := f.svc.ProbeGitHostKey(context.Background(), 1, 0, "ssh://git@example.invalid:2222/team/ops.git")
	if err != nil {
		t.Fatal(err)
	}
	want := GitHostKeyProbe{Host: "example.invalid", Port: 2222,
		Keys: []servers.ScannedKey{{Type: "ssh-ed25519", Fingerprint: fpED}, {Type: "ssh-rsa", Fingerprint: fpRSA}}}
	if p.RepositoryID != nil || p.Host != want.Host || p.Port != want.Port || len(p.Keys) != 2 || p.Keys[0] != want.Keys[0] || p.Keys[1] != want.Keys[1] {
		t.Errorf("probe %+v, want %+v", p, want)
	}
	if _, err := os.Stat(filepath.Dir(f.gitFile())); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a probe made the host key folder: %v", err)
	}
	if rows := f.gitKeyRows(t); len(rows) != 0 {
		t.Errorf("a probe recorded %v", rows)
	}
	if acts := f.actions(t); len(acts) != 0 {
		t.Errorf("a probe recorded events %v", acts)
	}
}

func TestGitHostTrustNeedsAWellFormedFingerprint(t *testing.T) {
	f := newFixture(t, 0)
	b64, _ := madeUpKey("ed25519")
	standInKeyscan(t, "x ssh-ed25519 "+b64)
	for _, fp := range []string{"", " ", "abc", "SHA256:short"} {
		_, err := f.svc.TrustGitHostKey(context.Background(), 1, 0, sshURL, fp)
		var fe *FieldError
		if !errors.As(err, &fe) || fe.Field != "fingerprint" {
			t.Errorf("fingerprint %q: %v, want a fingerprint FieldError", fp, err)
		}
	}
}

func TestGitHostOnlySSHHasAHostKey(t *testing.T) {
	f := newFixture(t, 0)
	_, fp := madeUpKey("ed25519")
	for _, u := range []string{"https://example.com/team/ops.git", "git://example.com/team/ops.git", "/srv/ops.git", "", "ext::sh -c x"} {
		_, err := f.svc.TrustGitHostKey(context.Background(), 1, 0, u, fp)
		var fe *FieldError
		if !errors.As(err, &fe) || fe.Field != "url" {
			t.Errorf("trust %q: %v, want a url FieldError", u, err)
		}
		if _, err := f.svc.ProbeGitHostKey(context.Background(), 1, 0, u); !errors.As(err, &fe) || fe.Field != "url" {
			t.Errorf("probe %q: %v, want a url FieldError", u, err)
		}
	}
	src := repotest.NewSource(t, "main")
	local := f.connect(t, input("local", src.Dir, ""))
	if _, err := f.svc.ProbeGitHostKey(context.Background(), 1, local.ID, ""); err == nil {
		t.Error("a repository on this machine was scanned")
	}
	if _, err := f.svc.ProbeGitHostKey(context.Background(), 1, 999, ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("probe of no repository: %v, want ErrNotFound", err)
	}
	if _, err := f.svc.ProbeGitHostKey(context.Background(), 2, local.ID, ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("probe of another project's repository: %v, want ErrNotFound", err)
	}
	got, err := f.svc.Get(context.Background(), 1, local.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.SSHHost != "" || got.SSHPort != 0 || got.HostKeyState != "none" {
		t.Errorf("local repository %+v", got)
	}
}

func TestGitHostTrustOfAKeyNotSentWritesNothing(t *testing.T) {
	f := newFixture(t, 0)
	b64, fp := madeUpKey("ed25519")
	_, other := madeUpKey("other")
	standInKeyscan(t, "x ssh-ed25519 "+b64)
	_, err := f.svc.TrustGitHostKey(context.Background(), 1, 0, sshURL, other)
	var hkm *servers.HostKeyMismatchError
	if !errors.As(err, &hkm) || hkm.Expected != other || len(hkm.Actual) != 1 || hkm.Actual[0] != fp {
		t.Fatalf("error %v, want a mismatch naming %s", err, fp)
	}
	if _, err := os.Stat(f.gitFile()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused confirm wrote the file: %v", err)
	}
	if rows := f.gitKeyRows(t); len(rows) != 0 {
		t.Errorf("a refused confirm recorded %v", rows)
	}
}

func TestGitHostTrustWritesOnlyTheKeyNamed(t *testing.T) {
	f := newFixture(t, 0)
	b64ED, fpED := madeUpKey("ed25519")
	b64RSA, fpRSA := madeUpKey("rsa")
	b64EC, fpEC := madeUpKey("ecdsa")
	standInKeyscan(t, "whatever.example ssh-ed25519 "+b64ED, "whatever.example ssh-rsa "+b64RSA, "whatever.example ecdsa-sha2-nistp256 "+b64EC)
	res := f.trust(t, "git@Example.Invalid:team/ops.git", fpRSA)
	if res.Host != "example.invalid" || res.Port != 22 || !res.HostKeyTrusted || res.Fingerprint != fpRSA || res.KeyType != "ssh-rsa" ||
		strings.Join(res.Fingerprints, " ") != strings.Join([]string{fpED, fpRSA, fpEC}, " ") || res.RepositoryID != nil {
		t.Errorf("result %+v", res)
	}
	b, err := os.ReadFile(f.gitFile())
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "example.invalid ssh-rsa "+b64RSA+"\n" {
		t.Errorf("file %q, want only the rsa line under mangest's own host name", b)
	}
	for path, mode := range map[string]os.FileMode{f.gitFile(): 0o600, filepath.Dir(f.gitFile()): 0o700} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != mode {
			t.Errorf("%s: %v %v, want mode %o", path, info.Mode(), err, mode)
		}
	}
	entries, _ := os.ReadDir(filepath.Dir(f.gitFile()))
	if len(entries) != 1 {
		t.Errorf("host key folder holds %d entries, want the git file only", len(entries))
	}
	if rows := f.gitKeyRows(t); len(rows) != 1 || rows[0] != "example.invalid 22 1 ssh-rsa "+fpRSA {
		t.Errorf("rows %v", rows)
	}
	if acts := f.actions(t); len(acts) != 1 || acts[0] != "project.git_host_key_trusted" {
		t.Errorf("events %v", acts)
	}
}

func TestGitHostsKeepTheirOwnLines(t *testing.T) {
	f := newFixture(t, 0)
	change := standInKeyscan(t)
	key := func(seed string) (string, string) {
		b64, fp := madeUpKey(seed)
		change("x ssh-ed25519 " + b64)
		return b64, fp
	}
	b22, fp22 := key("22")
	f.trust(t, "ssh://example.invalid/a.git", fp22)
	b2222, fp2222 := key("2222")
	f.trust(t, "ssh://example.invalid:2222/a.git", fp2222)
	bOther, fpOther := key("other")
	f.trust(t, "git@other.invalid:a.git", fpOther)
	want := "example.invalid ssh-ed25519 " + b22 + "\n[example.invalid]:2222 ssh-ed25519 " + b2222 + "\nother.invalid ssh-ed25519 " + bOther + "\n"
	if b, _ := os.ReadFile(f.gitFile()); string(b) != want {
		t.Errorf("file\n%s\nwant\n%s", b, want)
	}

	// Port 2222 confirmed again with a new key changes its line alone.
	bNew, fpNew := key("2222-new")
	f.trust(t, "ssh://example.invalid:2222/b.git", fpNew)
	want = "example.invalid ssh-ed25519 " + b22 + "\nother.invalid ssh-ed25519 " + bOther + "\n[example.invalid]:2222 ssh-ed25519 " + bNew + "\n"
	if b, _ := os.ReadFile(f.gitFile()); string(b) != want {
		t.Errorf("after confirming again, file\n%s\nwant\n%s", b, want)
	}
	var changes string
	if err := f.svc.db.QueryRow(`SELECT changes_json FROM audit_events WHERE action = 'project.git_host_key_trusted' ORDER BY id DESC LIMIT 1`).Scan(&changes); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(changes, `"host_key_fingerprint":["`+fp2222+`","`+fpNew+`"]`) || !strings.Contains(changes, `"port":[null,2222]`) {
		t.Errorf("event changes %s, want old and new fingerprint and the port", changes)
	}
}

func TestConnectRefusedWithoutAConfirmedGitHost(t *testing.T) {
	f := newFixture(t, 0)
	log := standInSSH(t)
	b64, fp := madeUpKey("ed25519")
	standInKeyscan(t, "x ssh-ed25519 "+b64)

	_, err := f.svc.Connect(context.Background(), 1, input("ops", sshURL, ""))
	ge := wantUntrustedHost(t, err, OpConnect, "example.invalid", 22)
	if ge.HostKey.Repository != nil {
		t.Errorf("connect names repository %+v", ge.HostKey.Repository)
	}
	f.wantNothingLeft(t)

	// A key seen before D13 is not confirmed.
	if _, err := f.svc.db.Exec(`INSERT INTO git_host_keys (project_id, address, port, trusted, key_type, fingerprint) VALUES (1, 'example.invalid', 22, 0, 'ssh-ed25519', ?)`, fp); err != nil {
		t.Fatal(err)
	}
	_, err = f.svc.Connect(context.Background(), 1, input("ops", sshURL, ""))
	wantUntrustedHost(t, err, OpConnect, "example.invalid", 22)

	// A confirmed record whose line is gone from the file is not either.
	if _, err := f.svc.db.Exec(`UPDATE git_host_keys SET trusted = 1`); err != nil {
		t.Fatal(err)
	}
	_, err = f.svc.Connect(context.Background(), 1, input("ops", sshURL, ""))
	wantUntrustedHost(t, err, OpConnect, "example.invalid", 22)

	// Confirmed for port 22 is not confirmed for 2222.
	f.trust(t, sshURL, fp)
	_, err = f.svc.Connect(context.Background(), 1, input("ops", "ssh://git@example.invalid:2222/team/ops.git", ""))
	wantUntrustedHost(t, err, OpConnect, "example.invalid", 2222)
	if got := readLog(t, log); got != "" {
		t.Errorf("ssh ran for an unconfirmed host: %s", got)
	}
	f.wantNothingLeft(t)
}

func TestSyncRefusedWithoutAConfirmedGitHost(t *testing.T) {
	f := newFixture(t, 0)
	log := standInSSH(t)
	r := f.sshRepo(t, "ops", "ssh://git@example.invalid:2222/team/ops.git")
	_, err := f.svc.Sync(context.Background(), r.ID)
	ge := wantUntrustedHost(t, err, OpSync, "example.invalid", 2222)
	if ge.HostKey.Repository == nil || ge.HostKey.Repository.ID != r.ID || ge.HostKey.Repository.Name != "ops" {
		t.Errorf("repository %+v, want ops", ge.HostKey.Repository)
	}
	got, err := f.svc.Get(context.Background(), 1, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.SyncStatus != SyncFailed || got.SyncError != ge.Message || got.Commit != r.Commit {
		t.Errorf("after a refused sync %+v", got)
	}
	if got.SSHHost != "example.invalid" || got.SSHPort != 2222 || got.HostKeyState != "none" {
		t.Errorf("host key fields %+v", got)
	}
	// The sync a run does goes through a Pin.
	pin, err := f.svc.Pin(context.Background(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = pin.Sync(context.Background())
	pin.Release()
	wantUntrustedHost(t, err, OpSync, "example.invalid", 2222)
	if got := readLog(t, log); got != "" {
		t.Errorf("ssh ran for an unconfirmed host: %s", got)
	}
}

func TestGitReadsOnlyTheGitFile(t *testing.T) {
	f := newFixture(t, 0)
	log := standInSSH(t)
	b64, fp := madeUpKey("ed25519")
	standInKeyscan(t, "x ssh-ed25519 "+b64)
	f.trust(t, sshURL, fp)

	_, err := f.svc.Connect(context.Background(), 1, input("ops", sshURL, ""))
	wantGitError(t, err, OpConnect)
	r := f.sshRepo(t, "other", sshURL)
	_, err = f.svc.Sync(context.Background(), r.ID)
	wantGitError(t, err, OpSync)

	calls := strings.Split(strings.TrimSpace(readLog(t, log)), "\n")
	if len(calls) < 2 {
		t.Fatalf("ssh calls %q, want one for the connect and one for the sync", calls)
	}
	for _, c := range calls {
		for _, want := range []string{"-o BatchMode=yes", "-o StrictHostKeyChecking=yes",
			`-o UserKnownHostsFile="` + f.gitFile() + `"`, "-o GlobalKnownHostsFile=/dev/null", "-o UpdateHostKeys=no", "example.invalid"} {
			if !strings.Contains(c, want) {
				t.Errorf("ssh called with %q, want %q in it", c, want)
			}
		}
	}
	if b, _ := os.ReadFile(f.gitFile()); string(b) != "example.invalid ssh-ed25519 "+b64+"\n" {
		t.Errorf("git file changed to %q", b)
	}
	got, err := f.svc.Get(context.Background(), 1, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.HostKeyState != "confirmed" || got.HostKeyType != "ssh-ed25519" || got.HostKeyFingerprint != fp {
		t.Errorf("confirmed repository %+v", got)
	}
}

func TestDeletingTheLastRepositoryAtAnAddressDropsItsKey(t *testing.T) {
	f := newFixture(t, 0)
	change := standInKeyscan(t)
	b64, fp := madeUpKey("ed25519")
	change("x ssh-ed25519 " + b64)
	f.trust(t, sshURL, fp)
	bOther, fpOther := madeUpKey("other")
	change("x ssh-ed25519 " + bOther)
	f.trust(t, "git@other.invalid:a.git", fpOther)
	one := f.sshRepo(t, "one", sshURL)
	two := f.sshRepo(t, "two", "git@example.invalid:team/two.git")

	if err := f.svc.Delete(context.Background(), 1, one.ID); err != nil {
		t.Fatal(err)
	}
	if rows := f.gitKeyRows(t); len(rows) != 2 {
		t.Errorf("deleting one of two repositories at an address dropped its key: %v", rows)
	}
	if err := f.svc.Delete(context.Background(), 1, two.ID); err != nil {
		t.Fatal(err)
	}
	if rows := f.gitKeyRows(t); len(rows) != 1 || !strings.HasPrefix(rows[0], "other.invalid ") {
		t.Errorf("rows %v, want only other.invalid", rows)
	}
	if b, _ := os.ReadFile(f.gitFile()); string(b) != "other.invalid ssh-ed25519 "+bOther+"\n" {
		t.Errorf("file %q, want only other.invalid's line", b)
	}
	var changes string
	if err := f.svc.db.QueryRow(`SELECT changes_json FROM audit_events WHERE action = 'project.git_host_key_invalidated'`).Scan(&changes); err != nil {
		t.Fatalf("no invalidated event: %v", err)
	}
	if !strings.Contains(changes, `"reason":[null,"repository_deleted"]`) || !strings.Contains(changes, fp) {
		t.Errorf("event changes %s", changes)
	}
	// Connecting the url again needs a new confirmation.
	_, err := f.svc.Connect(context.Background(), 1, input("again", sshURL, ""))
	wantUntrustedHost(t, err, OpConnect, "example.invalid", 22)
}

func TestGitHostUpgrade(t *testing.T) {
	data := t.TempDir()
	st, err := store.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	svc, err := New(st.DB(), Config{DataDir: data})
	if err != nil {
		t.Fatal(err)
	}
	f := fixture{svc: svc, data: data}
	seen := f.sshRepo(t, "seen", "git@seen.invalid:a.git")
	f.sshRepo(t, "seen-too", "ssh://seen.invalid/b.git")
	f.sshRepo(t, "nothing", "ssh://nothing.invalid:2222/a.git")
	f.sshRepo(t, "port", "ssh://seen.invalid:2222/a.git")
	src := repotest.NewSource(t, "main")
	f.connect(t, input("local", src.Dir, ""))
	if _, err := st.DB().Exec(`UPDATE repositories SET host_key_upgrade = 1`); err != nil {
		t.Fatal(err)
	}
	b1, fp1 := madeUpKey("first")
	b2, _ := madeUpKey("second")
	bHashed, _ := madeUpKey("hashed")
	old := "seen.invalid ssh-ed25519 " + b1 + "\nseen.invalid,192.0.2.1 ssh-rsa " + b2 +
		"\n|1|abc=|def= ssh-ed25519 " + bHashed + "\n[nothing.invalid]:22 ssh-ed25519 " + bHashed + "\n"
	oldPath := filepath.Join(data, "projects", "1", "known_hosts")
	if err := os.MkdirAll(filepath.Dir(oldPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldPath, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}

	var logged bytes.Buffer
	start := func() *Service {
		s, err := New(st.DB(), Config{DataDir: data, Logger: slog.New(slog.NewTextHandler(&logged, nil))})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	f.svc = start()
	if rows := f.gitKeyRows(t); len(rows) != 1 || rows[0] != "seen.invalid 22 0 ssh-ed25519 "+fp1 {
		t.Errorf("rows %v, want seen.invalid:22 seen with the first line's key, nothing else", rows)
	}
	got, err := f.svc.Get(context.Background(), 1, seen.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.HostKeyState != "seen" || got.HostKeyFingerprint != fp1 || got.HostKeyType != "ssh-ed25519" {
		t.Errorf("upgraded repository %+v", got)
	}
	if _, err := os.Stat(f.gitFile()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the upgrade wrote the git file: %v", err)
	}
	if b, _ := os.ReadFile(oldPath); string(b) != old {
		t.Errorf("the old file changed to %q", b)
	}
	if n := strings.Count(logged.String(), "\n"); n != 1 || !strings.Contains(logged.String(), "3 git hosts") {
		t.Errorf("log %q, want one line naming 3 git hosts", logged.String())
	}
	var flagged int
	if err := st.DB().QueryRow(`SELECT count(*) FROM repositories WHERE host_key_upgrade = 1`).Scan(&flagged); err != nil || flagged != 0 {
		t.Errorf("%d repositories still flagged (%v)", flagged, err)
	}

	// Once: a second start looks at nothing, and a seen key stays seen.
	if err := os.WriteFile(oldPath, []byte("nothing.invalid ssh-ed25519 "+b2+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	logged.Reset()
	f.svc = start()
	if rows := f.gitKeyRows(t); len(rows) != 1 {
		t.Errorf("a second start changed rows: %v", rows)
	}
	if logged.Len() != 0 {
		t.Errorf("a second start logged %q", logged.String())
	}
}

// A mangest's sign-in folders are its own, under its
// data folder; another mangest's in the machine's temporary folder are
// not touched.
func TestAuthFoldersLiveInTheDataFolder(t *testing.T) {
	theirs, err := os.MkdirTemp("", "mangest-git-auth-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(theirs) })
	data := t.TempDir()
	left := filepath.Join(data, "tmp", "mangest-git-auth-left")
	if err := os.MkdirAll(left, 0o700); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(data, "tmp", "keep-me")
	if err := os.WriteFile(other, nil, 0o600); err != nil {
		t.Fatal(err)
	}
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
	svc, err := New(st.DB(), Config{DataDir: data, Credentials: creds, GitTimeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(theirs); err != nil {
		t.Errorf("start-up removed a sign-in folder in the machine's temporary folder: %v", err)
	}
	if _, err := os.Stat(left); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("start-up left its own sign-in folder: %v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("start-up removed another file in its tmp folder: %v", err)
	}
	if info, err := os.Stat(filepath.Join(data, "tmp")); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("tmp folder %v %v, want mode 700", info, err)
	}

	cred, err := creds.Create(context.Background(), 1, "token", credentials.KindGitToken, "not-a-real-token")
	if err != nil {
		t.Fatal(err)
	}
	env, _, cleanup, err := svc.gitAuthEnv(context.Background(), 1, &cred.ID)
	if err != nil {
		t.Fatal(err)
	}
	var askpass string
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "GIT_ASKPASS="); ok {
			askpass = v
		}
	}
	folder := filepath.Dir(askpass)
	if filepath.Dir(folder) != filepath.Join(data, "tmp") || !strings.HasPrefix(filepath.Base(folder), "mangest-git-auth-") {
		t.Errorf("askpass at %q, want it in %s/mangest-git-auth-*", askpass, filepath.Join(data, "tmp"))
	}
	if info, err := os.Stat(folder); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("sign-in folder %v %v, want mode 700", info, err)
	}
	cleanup()
	if _, err := os.Stat(folder); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the sign-in folder was left: %v", err)
	}
}
