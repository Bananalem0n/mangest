package servers

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"mangest/internal/ansible/ansibletest"
	"mangest/internal/store"
)

// Made-up host keys: any bytes do for the base64 of a key line.
var (
	keyED   = base64.StdEncoding.EncodeToString([]byte("made-up ed25519 key one"))
	keyRSA  = base64.StdEncoding.EncodeToString([]byte("made-up rsa key"))
	keyECD  = base64.StdEncoding.EncodeToString([]byte("made-up ecdsa key"))
	keyED2  = base64.StdEncoding.EncodeToString([]byte("made-up ed25519 key two"))
	keyED3  = base64.StdEncoding.EncodeToString([]byte("made-up ed25519 key three"))
	unknown = fingerprint(base64.StdEncoding.EncodeToString([]byte("a key nobody sent")))
)

// fingerprint is ssh-keygen's SHA256 fingerprint of a key line's base64.
func fingerprint(b64 string) string {
	blob, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		panic(err)
	}
	sum := sha256.Sum256(blob)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

// keyscan is a stand-in ssh-keyscan, first on PATH, that prints the lines
// it is given whatever host it is asked for, and notes its arguments.
type keyscan struct{ dir string }

func fakeKeyscan(t *testing.T, lines ...string) *keyscan {
	t.Helper()
	k := &keyscan{dir: t.TempDir()}
	k.set(t, lines...)
	ansibletest.StandIn(t, "ssh-keyscan", "#!/bin/sh\nprintf '%s\\n' \"$*\" >> "+ansibletest.Quote(filepath.Join(k.dir, "calls"))+
		"\necho '# made-up banner' >&2\ncat "+ansibletest.Quote(filepath.Join(k.dir, "out"))+"\n")
	return k
}

func (k *keyscan) set(t *testing.T, lines ...string) {
	t.Helper()
	text := ""
	for _, l := range lines {
		text += l + "\n"
	}
	if err := os.WriteFile(filepath.Join(k.dir, "out"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (k *keyscan) calls(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(k.dir, "calls"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

// threeKeys is what a server with three host keys answers. The host name
// is not the server's: mangest must write its own.
func threeKeys() []string {
	return []string{
		"scanned-name ssh-ed25519 " + keyED,
		"scanned-name ssh-rsa " + keyRSA,
		"scanned-name ecdsa-sha2-nistp256 " + keyECD,
	}
}

// addSSH records an ssh server at address and port in project 1.
func addSSH(t *testing.T, svc *Service, name, address string, port int) Server {
	t.Helper()
	in := input(name, ConnectionSSH)
	in.Address = str(address)
	in.SSHPort = num(port)
	srv, err := svc.Create(context.Background(), 1, in)
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

func keyFileOf(dir string, srv Server) string {
	return filepath.Join(dir, "projects", strconv.FormatInt(srv.ProjectID, 10), "known_hosts.d", strconv.FormatInt(srv.ID, 10))
}

func readKeyFile(t *testing.T, dir string, srv Server) string {
	t.Helper()
	b, err := os.ReadFile(keyFileOf(dir, srv))
	if err != nil {
		t.Fatalf("server %s has no key file: %v", srv.Name, err)
	}
	return string(b)
}

func noKeyFile(t *testing.T, dir string, srv Server) {
	t.Helper()
	if _, err := os.Stat(keyFileOf(dir, srv)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("server %s has a key file: %v", srv.Name, err)
	}
}

type event struct {
	action  string
	actor   string
	changes map[string][2]any
}

func serverEvents(t *testing.T, db *sql.DB, id int64, action string) []event {
	t.Helper()
	rows, err := db.Query(`SELECT action, actor_name, changes_json FROM audit_events
		WHERE subject_type = 'server' AND subject_id = ? AND action = ? ORDER BY id`, id, action)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []event
	for rows.Next() {
		var e event
		var changes string
		if err := rows.Scan(&e.action, &e.actor, &changes); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(changes), &e.changes); err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// Adding an ssh server does not connect: no key can be confirmed before
// the server exists.
func TestCreateSSHServerDoesNotConnect(t *testing.T) {
	fake := ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), ansibletest.Reply{})
	svc, _, _ := newService(t)
	srv := addSSH(t, svc, "web-1", "192.0.2.10", 22)
	if calls := fake.Calls(t); len(calls) != 0 {
		t.Errorf("ansible ran for a new ssh server: %q", calls)
	}
	if srv.Status != ServerNotTested || srv.HostKeyState != HostKeyNone || srv.HostKeyTrusted {
		t.Errorf("new ssh server %+v, want not_tested with no key", srv)
	}
	got, err := svc.Get(context.Background(), 1, srv.ID)
	if err != nil || got.HostKeyState != HostKeyNone || got.HostKeyType != "" || got.HostKeyFingerprint != "" {
		t.Errorf("stored %+v, %v", got, err)
	}
}

func TestTrustNeedsAWellFormedFingerprint(t *testing.T) {
	k := fakeKeyscan(t, threeKeys()...)
	svc, _, _ := newService(t)
	srv := addSSH(t, svc, "web-1", "192.0.2.10", 22)
	for _, fp := range []string{"", "  ", "abc", "SHA256:short", "MD5:" + strings.Repeat("a", 43), fingerprint(keyED) + "\n"} {
		_, err := svc.TrustHostKey(context.Background(), 1, srv.ID, fp)
		var fe *FieldError
		if !errors.As(err, &fe) || fe.Field != "fingerprint" {
			t.Errorf("fingerprint %q: %v, want a field error on fingerprint", fp, err)
		}
	}
	if calls := k.calls(t); len(calls) != 0 {
		t.Errorf("ssh-keyscan ran for a refused fingerprint: %q", calls)
	}
}

func TestTrustOfAKeyTheServerDidNotSendWritesNothing(t *testing.T) {
	fakeKeyscan(t, threeKeys()...)
	svc, _, dir := newService(t)
	srv := addSSH(t, svc, "web-1", "192.0.2.10", 22)
	_, err := svc.TrustHostKey(context.Background(), 1, srv.ID, unknown)
	var mm *HostKeyMismatchError
	if !errors.As(err, &mm) {
		t.Fatalf("trust of an unknown key: %v, want a mismatch", err)
	}
	want := []string{fingerprint(keyED), fingerprint(keyRSA), fingerprint(keyECD)}
	if mm.Expected != unknown || !slices.Equal(mm.Actual, want) {
		t.Errorf("mismatch %+v, want expected %s and actual %v", mm, unknown, want)
	}
	noKeyFile(t, dir, srv)
	if got, _ := svc.Get(context.Background(), 1, srv.ID); got.HostKeyState != HostKeyNone || got.HostKeyFingerprint != "" {
		t.Errorf("after a refused trust the server is %+v", got)
	}
	if ev := serverEvents(t, svc.db, srv.ID, "server.host_key_trusted"); len(ev) != 0 {
		t.Errorf("events %+v, want none", ev)
	}
}

// The scan returned three keys; the file holds the one named, under the
// server's own address, and nothing else.
func TestTrustWritesOnlyTheKeyNamed(t *testing.T) {
	k := fakeKeyscan(t, threeKeys()...)
	svc, _, dir := newService(t)
	srv := addSSH(t, svc, "web-1", "192.0.2.10", 22)
	res, err := svc.TrustHostKey(context.Background(), 1, srv.ID, fingerprint(keyRSA))
	if err != nil {
		t.Fatal(err)
	}
	if !res.HostKeyTrusted || res.Fingerprint != fingerprint(keyRSA) || res.KeyType != "ssh-rsa" || len(res.Fingerprints) != 3 ||
		res.Host != "192.0.2.10" || res.Port != 22 || res.ServerID != srv.ID {
		t.Errorf("answer %+v", res)
	}
	if got := readKeyFile(t, dir, srv); got != "192.0.2.10 ssh-rsa "+keyRSA+"\n" {
		t.Errorf("key file %q, want the rsa line alone", got)
	}
	if calls := k.calls(t); len(calls) != 1 || calls[0] != "-p 22 -T 10 -- 192.0.2.10" {
		t.Errorf("ssh-keyscan calls %q", calls)
	}
	info, err := os.Stat(keyFileOf(dir, srv))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("key file mode %v, %v; want 0600", info.Mode(), err)
	}
	folder, err := os.Stat(filepath.Dir(keyFileOf(dir, srv)))
	if err != nil || folder.Mode().Perm() != 0o700 {
		t.Errorf("key folder mode %v, %v; want 0700", folder.Mode(), err)
	}
	if entries, _ := os.ReadDir(filepath.Dir(keyFileOf(dir, srv))); len(entries) != 1 {
		t.Errorf("key folder holds %d entries, want the one file", len(entries))
	}
	for _, old := range []string{filepath.Join(dir, "known_hosts"), filepath.Join(dir, "projects", "1", "known_hosts")} {
		if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s was written: %v", old, err)
		}
	}
	got, err := svc.Get(context.Background(), 1, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.HostKeyState != HostKeyConfirmed || !got.HostKeyTrusted || got.HostKeyType != "ssh-rsa" || got.HostKeyFingerprint != fingerprint(keyRSA) {
		t.Errorf("server %+v, want the rsa key confirmed", got)
	}
	ev := serverEvents(t, svc.db, srv.ID, "server.host_key_trusted")
	if len(ev) != 1 {
		t.Fatalf("events %+v, want one", ev)
	}
	want := map[string][2]any{
		"host_key_fingerprint": {"", fingerprint(keyRSA)},
		"host_key_type":        {"", "ssh-rsa"},
		"address":              {"", "192.0.2.10"},
		"ssh_port":             {float64(0), float64(22)},
	}
	if fmt.Sprint(ev[0].changes) != fmt.Sprint(want) {
		t.Errorf("changes %v, want %v", ev[0].changes, want)
	}
}

// Confirming the server on port 2222 leaves the one on port 22 of the same
// host as it was, and the other way round.
func TestTrustOnOnePortLeavesTheOther(t *testing.T) {
	k := fakeKeyscan(t, threeKeys()...)
	svc, _, dir := newService(t)
	ctx := context.Background()
	p22 := addSSH(t, svc, "web-22", "192.0.2.10", 22)
	p2222 := addSSH(t, svc, "web-2222", "192.0.2.10", 2222)
	if _, err := svc.TrustHostKey(ctx, 1, p22.ID, fingerprint(keyED)); err != nil {
		t.Fatal(err)
	}
	k.set(t, "x ssh-ed25519 "+keyED2)
	if _, err := svc.TrustHostKey(ctx, 1, p2222.ID, fingerprint(keyED2)); err != nil {
		t.Fatal(err)
	}
	if got := readKeyFile(t, dir, p22); got != "192.0.2.10 ssh-ed25519 "+keyED+"\n" {
		t.Errorf("port 22 file %q", got)
	}
	if got := readKeyFile(t, dir, p2222); got != "[192.0.2.10]:2222 ssh-ed25519 "+keyED2+"\n" {
		t.Errorf("port 2222 file %q", got)
	}
	if got, _ := svc.Get(ctx, 1, p22.ID); got.HostKeyState != HostKeyConfirmed || got.HostKeyFingerprint != fingerprint(keyED) {
		t.Errorf("port 22 server %+v", got)
	}
}

// Two servers at one address and port keep the key each was confirmed
// with.
func TestTwoServersAtOneAddressKeepTheirOwnKeys(t *testing.T) {
	k := fakeKeyscan(t, "x ssh-ed25519 "+keyED)
	svc, _, dir := newService(t)
	ctx := context.Background()
	a := addSSH(t, svc, "web-a", "192.0.2.10", 22)
	b := addSSH(t, svc, "web-b", "192.0.2.10", 22)
	if _, err := svc.TrustHostKey(ctx, 1, a.ID, fingerprint(keyED)); err != nil {
		t.Fatal(err)
	}
	k.set(t, "x ssh-ed25519 "+keyED2)
	if _, err := svc.TrustHostKey(ctx, 1, b.ID, fingerprint(keyED2)); err != nil {
		t.Fatal(err)
	}
	if got := readKeyFile(t, dir, a); got != "192.0.2.10 ssh-ed25519 "+keyED+"\n" {
		t.Errorf("web-a file %q, want its own key", got)
	}
	if got := readKeyFile(t, dir, b); got != "192.0.2.10 ssh-ed25519 "+keyED2+"\n" {
		t.Errorf("web-b file %q", got)
	}
	if got, _ := svc.Get(ctx, 1, a.ID); got.HostKeyFingerprint != fingerprint(keyED) {
		t.Errorf("web-a %+v", got)
	}
}

// A changed key is the same call; the event keeps the old and the new.
func TestConfirmingAgainRecordsOldAndNew(t *testing.T) {
	k := fakeKeyscan(t, "x ssh-ed25519 "+keyED)
	svc, _, dir := newService(t)
	ctx := context.Background()
	srv := addSSH(t, svc, "web-1", "192.0.2.10", 22)
	if _, err := svc.TrustHostKey(ctx, 1, srv.ID, fingerprint(keyED)); err != nil {
		t.Fatal(err)
	}
	k.set(t, "x ssh-rsa "+keyRSA)
	if _, err := svc.TrustHostKey(ctx, 1, srv.ID, fingerprint(keyED)); !errors.As(err, new(*HostKeyMismatchError)) {
		t.Fatalf("the old key after it changed: %v, want a mismatch", err)
	}
	if got, _ := svc.Get(ctx, 1, srv.ID); got.HostKeyState != HostKeyConfirmed || got.HostKeyFingerprint != fingerprint(keyED) {
		t.Errorf("a refused trust changed the server: %+v", got)
	}
	if _, err := svc.TrustHostKey(ctx, 1, srv.ID, fingerprint(keyRSA)); err != nil {
		t.Fatal(err)
	}
	if got := readKeyFile(t, dir, srv); got != "192.0.2.10 ssh-rsa "+keyRSA+"\n" {
		t.Errorf("key file %q", got)
	}
	ev := serverEvents(t, svc.db, srv.ID, "server.host_key_trusted")
	if len(ev) != 2 {
		t.Fatalf("events %+v, want two", ev)
	}
	want := map[string][2]any{
		"host_key_fingerprint": {fingerprint(keyED), fingerprint(keyRSA)},
		"host_key_type":        {"ssh-ed25519", "ssh-rsa"},
		"address":              {"192.0.2.10", "192.0.2.10"},
		"ssh_port":             {float64(22), float64(22)},
	}
	if fmt.Sprint(ev[1].changes) != fmt.Sprint(want) {
		t.Errorf("changes %v, want %v", ev[1].changes, want)
	}
}

// When the transaction fails, the previous file is put back.
func TestFailedTrustPutsThePreviousFileBack(t *testing.T) {
	k := fakeKeyscan(t, "x ssh-ed25519 "+keyED)
	svc, _, dir := newService(t)
	ctx := context.Background()
	srv := addSSH(t, svc, "web-1", "192.0.2.10", 22)
	fresh := addSSH(t, svc, "web-2", "192.0.2.11", 22)
	if _, err := svc.TrustHostKey(ctx, 1, srv.ID, fingerprint(keyED)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.db.Exec(`CREATE TRIGGER no_trust BEFORE UPDATE OF host_key_fingerprint ON servers
		BEGIN SELECT RAISE(ABORT, 'made-up failure'); END`); err != nil {
		t.Fatal(err)
	}
	k.set(t, "x ssh-rsa "+keyRSA)
	if _, err := svc.TrustHostKey(ctx, 1, srv.ID, fingerprint(keyRSA)); err == nil {
		t.Fatal("trust went through a failing transaction")
	}
	if got := readKeyFile(t, dir, srv); got != "192.0.2.10 ssh-ed25519 "+keyED+"\n" {
		t.Errorf("key file %q, want the previous one back", got)
	}
	if _, err := svc.TrustHostKey(ctx, 1, fresh.ID, fingerprint(keyRSA)); err == nil {
		t.Fatal("trust went through a failing transaction")
	}
	noKeyFile(t, dir, fresh)
	if entries, _ := os.ReadDir(filepath.Dir(keyFileOf(dir, srv))); len(entries) != 1 {
		t.Errorf("key folder holds %d entries, want web-1's file alone", len(entries))
	}
}

// Two confirmations of one server at once leave the file and the row
// naming the same key.
func TestConfirmationsAtOnceDoNotInterleave(t *testing.T) {
	fakeKeyscan(t, "x ssh-ed25519 "+keyED, "x ssh-rsa "+keyRSA)
	svc, _, dir := newService(t)
	ctx := context.Background()
	srv := addSSH(t, svc, "web-1", "192.0.2.10", 22)
	for round := range 4 {
		var wg sync.WaitGroup
		for _, key := range []string{keyED, keyRSA} {
			wg.Go(func() {
				if _, err := svc.TrustHostKey(ctx, 1, srv.ID, fingerprint(key)); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		got, err := svc.Get(ctx, 1, srv.ID)
		if err != nil {
			t.Fatal(err)
		}
		line := readKeyFile(t, dir, srv)
		fields := strings.Fields(line)
		if len(fields) != 3 || fingerprint(fields[2]) != got.HostKeyFingerprint || strings.Count(line, "\n") != 1 {
			t.Fatalf("round %d: file %q, row %s", round, line, got.HostKeyFingerprint)
		}
	}
}

func TestProbeOnlyLooks(t *testing.T) {
	k := fakeKeyscan(t, append(threeKeys(), "again ssh-ed25519 "+keyED, "not a key line", "x ssh-ed25519 !!notbase64")...)
	svc, _, dir := newService(t)
	ctx := context.Background()
	srv := addSSH(t, svc, "web-1", "192.0.2.10", 2222)
	p, err := svc.ProbeHostKey(ctx, 1, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := HostKeyProbe{ServerID: srv.ID, Host: "192.0.2.10", Port: 2222, Keys: []ScannedKey{
		{Type: "ssh-ed25519", Fingerprint: fingerprint(keyED)},
		{Type: "ssh-rsa", Fingerprint: fingerprint(keyRSA)},
		{Type: "ecdsa-sha2-nistp256", Fingerprint: fingerprint(keyECD)},
	}}
	if fmt.Sprint(p) != fmt.Sprint(want) {
		t.Errorf("probe %+v, want %+v", p, want)
	}
	if calls := k.calls(t); len(calls) != 1 || calls[0] != "-p 2222 -T 10 -- 192.0.2.10" {
		t.Errorf("ssh-keyscan calls %q", calls)
	}
	noKeyFile(t, dir, srv)
	if _, err := os.Stat(filepath.Join(dir, "projects")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a scan made the projects folder: %v", err)
	}
	if got, _ := svc.Get(ctx, 1, srv.ID); got.HostKeyState != HostKeyNone {
		t.Errorf("after a scan the server is %+v", got)
	}
	var n int
	if err := svc.db.QueryRow(`SELECT COUNT(*) FROM audit_events WHERE subject_type = 'server' AND action != 'server.added'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d events after a scan, %v", n, err)
	}

	if _, err := svc.TrustHostKey(ctx, 1, srv.ID, fingerprint(keyECD)); err != nil {
		t.Fatal(err)
	}
	p, err = svc.ProbeHostKey(ctx, 1, srv.ID)
	if err != nil || p.ConfirmedFingerprint != fingerprint(keyECD) || p.SeenFingerprint != "" {
		t.Errorf("probe of a confirmed server %+v, %v", p, err)
	}
}

func TestProbeRefusesALocalServer(t *testing.T) {
	ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), ansibletest.Reply{})
	k := fakeKeyscan(t, threeKeys()...)
	svc, _, _ := newService(t)
	local, err := svc.Create(context.Background(), 1, input(ansibletest.RecordedHost, ConnectionLocal))
	if err != nil {
		t.Fatal(err)
	}
	var fe *FieldError
	if _, err := svc.ProbeHostKey(context.Background(), 1, local.ID); !errors.As(err, &fe) || fe.Field != "server" {
		t.Errorf("probe of a local server: %v", err)
	}
	if _, err := svc.TrustHostKey(context.Background(), 1, local.ID, fingerprint(keyED)); !errors.As(err, &fe) || fe.Field != "server" {
		t.Errorf("trust of a local server: %v", err)
	}
	if local.HostKeyState != HostKeyNone {
		t.Errorf("local server state %q", local.HostKeyState)
	}
	if calls := k.calls(t); len(calls) != 0 {
		t.Errorf("ssh-keyscan ran for a local server: %q", calls)
	}
}

func TestProbeOfAServerThatSendsNoKey(t *testing.T) {
	fakeKeyscan(t)
	svc, _, _ := newService(t)
	srv := addSSH(t, svc, "web-1", "192.0.2.10", 22)
	var fe *FieldError
	if _, err := svc.ProbeHostKey(context.Background(), 1, srv.ID); !errors.As(err, &fe) || fe.Field != "host_key" {
		t.Errorf("probe with no key: %v", err)
	}
}

// A change of address or port by hand clears the key, deletes the file
// and says why; a change of user keeps it.
func TestChangeByHandLosesTheConfirmation(t *testing.T) {
	addr, port, user := "192.0.2.77", 2200, "ops"
	for _, c := range []struct {
		name   string
		change Change
		reason string
	}{
		{"address", Change{Address: &addr}, "address_changed"},
		{"port", Change{SSHPort: &port}, "port_changed"},
		{"address and port", Change{Address: &addr, SSHPort: &port}, "address_changed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fakeKeyscan(t, "x ssh-ed25519 "+keyED)
			svc, _, dir := newService(t)
			ctx := context.Background()
			srv := addSSH(t, svc, "web-1", "192.0.2.10", 22)
			if _, err := svc.TrustHostKey(ctx, 1, srv.ID, fingerprint(keyED)); err != nil {
				t.Fatal(err)
			}
			got, err := svc.Update(ctx, 1, srv.ID, c.change)
			if err != nil {
				t.Fatal(err)
			}
			if got.HostKeyState != HostKeyNone || got.HostKeyTrusted || got.HostKeyFingerprint != "" || got.HostKeyType != "" {
				t.Errorf("answer %+v, want the key gone", got)
			}
			if got, _ := svc.Get(ctx, 1, srv.ID); got.HostKeyState != HostKeyNone || got.HostKeyFingerprint != "" {
				t.Errorf("stored %+v, want the key gone", got)
			}
			noKeyFile(t, dir, srv)
			ev := serverEvents(t, svc.db, srv.ID, "server.host_key_invalidated")
			if len(ev) != 1 || ev[0].changes["reason"] != [2]any{nil, c.reason} ||
				ev[0].changes["host_key_fingerprint"] != [2]any{fingerprint(keyED), ""} {
				t.Errorf("events %+v, want one with reason %s", ev, c.reason)
			}

			// Changing it back brings nothing back.
			back, oldPort := "192.0.2.10", 22
			if got, err := svc.Update(ctx, 1, srv.ID, Change{Address: &back, SSHPort: &oldPort}); err != nil || got.HostKeyState != HostKeyNone {
				t.Errorf("changed back: %+v, %v", got, err)
			}
		})
	}

	t.Run("user", func(t *testing.T) {
		fakeKeyscan(t, "x ssh-ed25519 "+keyED)
		svc, _, dir := newService(t)
		ctx := context.Background()
		srv := addSSH(t, svc, "web-1", "192.0.2.10", 22)
		if _, err := svc.TrustHostKey(ctx, 1, srv.ID, fingerprint(keyED)); err != nil {
			t.Fatal(err)
		}
		got, err := svc.Update(ctx, 1, srv.ID, Change{SSHUser: &user})
		if err != nil || got.HostKeyState != HostKeyConfirmed || got.Status != ServerNotTested {
			t.Errorf("after a user change %+v, %v; want the key kept and a test needed", got, err)
		}
		readKeyFile(t, dir, srv)
		if ev := serverEvents(t, svc.db, srv.ID, "server.host_key_invalidated"); len(ev) != 0 {
			t.Errorf("events %+v, want none", ev)
		}
	})
}

// fileSource adds a repository and a followed file to project 1 and
// returns the followed file's settings.
func fileSource(t *testing.T, db *sql.DB) FileSettings {
	t.Helper()
	for _, q := range []string{
		`INSERT INTO repositories (id, project_id, name, url, branch, commit_hash, synced_at, created_by, created_at)
			VALUES (7, 1, 'infra', '/tmp/made-up', 'main', 'abc', '2026-12-13T00:00:00Z', 1, '2026-12-13T00:00:00Z')`,
		`INSERT INTO inventory_sources (id, project_id, repository_id, path, environment_id, created_by, created_at)
			VALUES (9, 1, 7, 'hosts.ini', 1, 1, '2026-12-13T00:00:00Z')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return FileSettings{SourceID: 9, ProjectID: 1, EnvironmentID: 1, SSHKeyPath: "/k"}
}

// applyFile applies hosts as a sync does, in a transaction of its own.
func applyFile(t *testing.T, svc *Service, set FileSettings, hosts ...FileHost) FileChanges {
	t.Helper()
	var ch FileChanges
	err := svc.inTx(context.Background(), func(tx *sql.Tx) error {
		var err error
		ch, err = svc.ApplyFile(context.Background(), tx, set, hosts)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

// A sync that changes a server's address, port or connection clears its
// key, and deletes its file once the caller drops the keys it lists.
func TestInventorySyncLosesTheConfirmation(t *testing.T) {
	base := FileHost{Name: "web-1", Address: "192.0.2.10", SSHPort: 22, SSHUser: "deploy", Connection: ConnectionSSH}
	for _, c := range []struct {
		name   string
		change func(h *FileHost)
		reason string
	}{
		{"address", func(h *FileHost) { h.Address = "192.0.2.99" }, "address_changed"},
		{"port", func(h *FileHost) { h.SSHPort = 2222 }, "port_changed"},
		{"connection", func(h *FileHost) { h.Connection, h.Address, h.SSHPort, h.SSHUser = ConnectionLocal, "", 0, "" }, "connection_changed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fakeKeyscan(t, "x ssh-ed25519 "+keyED)
			svc, _, dir := newService(t)
			ctx := context.Background()
			set := fileSource(t, svc.db)
			ch := applyFile(t, svc, set, base)
			srv, err := svc.Get(ctx, 1, ch.Test[0])
			if err != nil {
				t.Fatal(err)
			}
			if _, err := svc.TrustHostKey(ctx, 1, srv.ID, fingerprint(keyED)); err != nil {
				t.Fatal(err)
			}

			// A sync that changes nothing of the address keeps it.
			same := base
			same.Groups = []string{"web"}
			if ch := applyFile(t, svc, set, same); len(ch.KeysLost) != 0 {
				t.Errorf("a groups change lost keys %v", ch.KeysLost)
			}
			if got, _ := svc.Get(ctx, 1, srv.ID); got.HostKeyState != HostKeyConfirmed {
				t.Fatalf("after a groups change %+v", got)
			}

			changed := same
			c.change(&changed)
			ch = applyFile(t, svc, set, changed)
			if !slices.Equal(ch.KeysLost, []int64{srv.ID}) {
				t.Errorf("keys lost %v, want [%d]", ch.KeysLost, srv.ID)
			}
			got, err := svc.Get(ctx, 1, srv.ID)
			if err != nil || got.HostKeyState != HostKeyNone || got.HostKeyTrusted || got.HostKeyFingerprint != "" {
				t.Errorf("after the sync %+v, %v", got, err)
			}
			if err := svc.DropHostKeys(ctx, 1, ch.KeysLost...); err != nil {
				t.Fatal(err)
			}
			noKeyFile(t, dir, srv)
			ev := serverEvents(t, svc.db, srv.ID, "server.host_key_invalidated")
			if len(ev) != 1 || ev[0].changes["reason"] != [2]any{nil, c.reason} || ev[0].actor != "mangest" {
				t.Errorf("events %+v, want one by mangest with reason %s", ev, c.reason)
			}
		})
	}
}

// DropHostKeys leaves the file of a server confirmed again since the
// change that listed it.
func TestDropHostKeysKeepsAKeyConfirmedSince(t *testing.T) {
	fakeKeyscan(t, "x ssh-ed25519 "+keyED)
	svc, _, dir := newService(t)
	ctx := context.Background()
	srv := addSSH(t, svc, "web-1", "192.0.2.10", 22)
	if _, err := svc.TrustHostKey(ctx, 1, srv.ID, fingerprint(keyED)); err != nil {
		t.Fatal(err)
	}
	if err := svc.DropHostKeys(ctx, 1, srv.ID); err != nil {
		t.Fatal(err)
	}
	readKeyFile(t, dir, srv)
}

func TestDeleteRemovesTheKeyFile(t *testing.T) {
	fakeKeyscan(t, "x ssh-ed25519 "+keyED)
	svc, _, dir := newService(t)
	ctx := context.Background()
	srv := addSSH(t, svc, "web-1", "192.0.2.10", 22)
	if _, err := svc.TrustHostKey(ctx, 1, srv.ID, fingerprint(keyED)); err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(ctx, 1, srv.ID); err != nil {
		t.Fatal(err)
	}
	noKeyFile(t, dir, srv)
}

// A connection test of an ssh server whose key is not confirmed for its
// present address and port is refused before Ansible starts.
func TestConnectionTestNeedsAConfirmedKey(t *testing.T) {
	fake := ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), ansibletest.Reply{})
	fakeKeyscan(t, "x ssh-ed25519 "+keyED)
	svc, _, _ := newService(t)
	ctx := context.Background()
	srv := addSSH(t, svc, "web-1", "192.0.2.10", 22)
	_, err := svc.Retest(ctx, 1, srv.ID)
	var ue *UntrustedError
	if !errors.As(err, &ue) || len(ue.Servers) != 1 || ue.Servers[0] != (NamedServer{ID: srv.ID, Name: "web-1"}) {
		t.Fatalf("test of an unconfirmed server: %v", err)
	}

	if _, err := svc.TrustHostKey(ctx, 1, srv.ID, fingerprint(keyED)); err != nil {
		t.Fatal(err)
	}
	// A row whose address moved without its key being cleared is not
	// confirmed: the stored address and port are compared every time.
	if _, err := svc.db.Exec(`UPDATE servers SET address = '192.0.2.200' WHERE id = ?`, srv.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := svc.Get(ctx, 1, srv.ID); got.HostKeyState != HostKeyNone || got.HostKeyTrusted {
		t.Errorf("a moved server reads as %+v", got)
	}
	if _, err := svc.Retest(ctx, 1, srv.ID); !errors.As(err, &ue) {
		t.Errorf("test of a moved server: %v", err)
	}
	if calls := fake.Calls(t); len(calls) != 0 {
		t.Errorf("ansible ran: %q", calls)
	}
}

// A confirmed server's test reads its own file and nothing else.
func TestConnectionTestReadsTheServersOwnFile(t *testing.T) {
	// A stand-in ansible that keeps the ssh options it was given and
	// answers as a ping that worked.
	seen := t.TempDir()
	reply := filepath.Join(seen, "reply")
	if err := os.WriteFile(reply, []byte(ansibletest.Recorded(t, "ping-ok").Stdout), 0o600); err != nil {
		t.Fatal(err)
	}
	ansibletest.StandIn(t, "ansible", "#!/bin/sh\nprintf '%s\\n' \"$ANSIBLE_SSH_ARGS\" >> "+ansibletest.Quote(filepath.Join(seen, "ssh-args"))+
		"\ncat "+ansibletest.Quote(reply)+"\n")
	fakeKeyscan(t, "x ssh-ed25519 "+keyED)
	svc, _, dir := newService(t)
	ctx := context.Background()
	srv := addSSH(t, svc, ansibletest.RecordedHost, "192.0.2.10", 22)
	if _, err := svc.TrustHostKey(ctx, 1, srv.ID, fingerprint(keyED)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Retest(ctx, 1, srv.ID); err != nil {
		t.Fatal(err)
	}
	args, err := os.ReadFile(filepath.Join(seen, "ssh-args"))
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(strings.TrimSpace(string(args)), "\n"); len(lines) != 1 ||
		!strings.Contains(lines[0], `UserKnownHostsFile="`+keyFileOf(dir, srv)+`"`) || !strings.Contains(lines[0], "StrictHostKeyChecking=yes") {
		t.Errorf("ssh options %q, want strict checking against the server's own file", args)
	}
}

// The run's file holds the lines of its own servers and nothing else; a
// server that is not confirmed, or has no file, is refused.
func TestRunKnownHostsHoldsOnlyItsServers(t *testing.T) {
	ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), ansibletest.Reply{})
	k := fakeKeyscan(t)
	svc, _, dir := newService(t)
	ctx := context.Background()
	var list []Server
	for i, key := range []string{keyED, keyED2, keyED3} {
		srv := addSSH(t, svc, fmt.Sprintf("web-%d", i+1), fmt.Sprintf("192.0.2.%d", 10+i), 22)
		k.set(t, "x ssh-ed25519 "+key)
		if _, err := svc.TrustHostKey(ctx, 1, srv.ID, fingerprint(key)); err != nil {
			t.Fatal(err)
		}
		got, err := svc.Get(ctx, 1, srv.ID)
		if err != nil {
			t.Fatal(err)
		}
		list = append(list, got)
	}
	local, err := svc.Create(ctx, 1, input("this-machine", ConnectionLocal))
	if err != nil {
		t.Fatal(err)
	}
	got, err := RunKnownHosts(dir, []Server{list[0], local, list[2]})
	if err != nil {
		t.Fatal(err)
	}
	want := "192.0.2.10 ssh-ed25519 " + keyED + "\n192.0.2.12 ssh-ed25519 " + keyED3 + "\n"
	if string(got) != want {
		t.Errorf("run file %q, want %q", got, want)
	}

	unconfirmed := addSSH(t, svc, "web-9", "192.0.2.90", 22)
	var ue *UntrustedError
	if _, err := RunKnownHosts(dir, []Server{list[0], unconfirmed}); !errors.As(err, &ue) || len(ue.Servers) != 1 || ue.Servers[0].ID != unconfirmed.ID {
		t.Errorf("run file with an unconfirmed server: %v", err)
	}
	if err := os.Remove(keyFileOf(dir, list[1])); err != nil {
		t.Fatal(err)
	}
	if _, err := RunKnownHosts(dir, []Server{list[1]}); !errors.As(err, &ue) || ue.Servers[0].ID != list[1].ID {
		t.Errorf("run file with a server whose file is gone: %v", err)
	}
	if err := HostKeyError([]Server{list[0], local, unconfirmed}); !errors.As(err, &ue) || len(ue.Servers) != 1 || ue.Servers[0].ID != unconfirmed.ID {
		t.Errorf("HostKeyError %v", err)
	}
}

// legacyServer records an ssh server as it was before migration 0027,
// for the upgrade to look at.
func legacyServer(t *testing.T, db *sql.DB, name, address string, port int, trusted bool, fp string) int64 {
	t.Helper()
	res, err := db.Exec(`INSERT INTO servers (project_id, environment_id, name, connection, address, ssh_user, ssh_port,
		ssh_key_path, uses_sudo, status, test_json, created_at, host_key_trusted, host_key_fingerprint, host_key_upgrade)
		VALUES (1, 1, ?, 'ssh', ?, 'deploy', ?, '/k', 0, 'not_tested', '{}', '2026-12-01T00:00:00Z', ?, ?, 1)`,
		name, address, port, trusted, fp)
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// The upgrade at start: a trusted row whose key is in the old file stays
// confirmed with that one line; a line nobody confirmed is "seen"; no line
// is "none". The old file is left as it was, and each server is looked at
// once.
func TestUpgradeFromTheProjectFile(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	db := st.DB()
	kept := legacyServer(t, db, "kept", "192.0.2.10", 22, true, fingerprint(keyED))
	trustedOther := legacyServer(t, db, "trusted-other-key", "192.0.2.11", 2222, true, fingerprint(keyED2))
	seen := legacyServer(t, db, "seen", "192.0.2.12", 22, false, "")
	none := legacyServer(t, db, "none", "192.0.2.13", 22, true, fingerprint(keyED3))
	old := strings.Join([]string{
		"# written by an earlier mangest",
		"192.0.2.10 ssh-rsa " + keyRSA,
		"192.0.2.10 ssh-ed25519 " + keyED,
		"[192.0.2.11]:2222 ssh-ed25519 " + keyED3,
		"192.0.2.11 ssh-ed25519 " + keyED2,
		"other.example,192.0.2.12 ssh-rsa " + keyRSA,
		"192.0.2.12 ssh-ed25519 " + keyED,
		"|1|aGFzaGVk|aGFzaGVk ssh-ed25519 " + keyED3,
		"@revoked 192.0.2.13 ssh-ed25519 " + keyED3,
	}, "\n") + "\n"
	oldPath := filepath.Join(dir, "projects", "1", "known_hosts")
	if err := os.MkdirAll(filepath.Dir(oldPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldPath, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}

	var logs bytes.Buffer
	svc, err := New(db, Config{KnownHostsFile: filepath.Join(dir, "known_hosts"), Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	get := func(id int64) Server {
		t.Helper()
		srv, err := svc.Get(ctx, 1, id)
		if err != nil {
			t.Fatal(err)
		}
		return srv
	}

	if s := get(kept); s.HostKeyState != HostKeyConfirmed || s.HostKeyFingerprint != fingerprint(keyED) || s.HostKeyType != "ssh-ed25519" {
		t.Errorf("kept %+v, want confirmed with its ed25519 key", s)
	}
	if got := readKeyFile(t, dir, get(kept)); got != "192.0.2.10 ssh-ed25519 "+keyED+"\n" {
		t.Errorf("kept's file %q, want its one line", got)
	}
	if s := get(trustedOther); s.HostKeyState != HostKeySeen || s.HostKeyTrusted || s.HostKeyFingerprint != fingerprint(keyED3) {
		t.Errorf("a trusted row whose key is not on its port's line: %+v, want seen with the line's key", s)
	}
	if s := get(seen); s.HostKeyState != HostKeySeen || s.HostKeyFingerprint != fingerprint(keyRSA) || s.HostKeyType != "ssh-rsa" {
		t.Errorf("seen %+v, want seen with the first line's key", s)
	}
	if s := get(none); s.HostKeyState != HostKeyNone || s.HostKeyTrusted || s.HostKeyFingerprint != "" {
		t.Errorf("none %+v, want no key", s)
	}
	for _, id := range []int64{trustedOther, seen, none} {
		noKeyFile(t, dir, get(id))
	}
	if b, err := os.ReadFile(oldPath); err != nil || string(b) != old {
		t.Errorf("the old file changed: %v\n%s", err, b)
	}
	if !strings.Contains(logs.String(), "3 of 4") || strings.Count(logs.String(), "\n") != 1 {
		t.Errorf("log %q, want one line saying 3 of 4 servers need confirming", logs.String())
	}

	// Looked at once: a later start finds nothing to do, even when the
	// old file changes.
	if err := os.WriteFile(oldPath, []byte("192.0.2.13 ssh-ed25519 "+keyED3+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	logs.Reset()
	if _, err := New(db, Config{KnownHostsFile: filepath.Join(dir, "known_hosts"), Logger: slog.New(slog.NewTextHandler(&logs, nil))}); err != nil {
		t.Fatal(err)
	}
	if s := get(none); s.HostKeyState != HostKeyNone {
		t.Errorf("a second start looked again: %+v", s)
	}
	if logs.Len() != 0 {
		t.Errorf("a second start logged %q", logs.String())
	}
}

// createTested adds a server as Create does and, for an ssh server, does
// what a person does next: confirms a made-up host key, then tests it.
func createTested(t *testing.T, svc *Service, project int64, in Input) (Server, error) {
	t.Helper()
	ctx := context.Background()
	srv, err := svc.Create(ctx, project, in)
	if err != nil || srv.Connection != ConnectionSSH {
		return srv, err
	}
	fakeKeyscan(t, "x ssh-ed25519 "+keyED)
	if _, err := svc.TrustHostKey(ctx, project, srv.ID, fingerprint(keyED)); err != nil {
		t.Fatal(err)
	}
	return svc.Retest(ctx, project, srv.ID)
}
