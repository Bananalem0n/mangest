package servers

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"mangest/internal/ansible/ansibletest"
	"mangest/internal/audit"
)

// Ruling D14 (docs/api-slice-7.md, "A changed key", and
// "Which addresses are taken").

var asAdmin = audit.WithActor(context.Background(), audit.Actor{UserID: 1, Name: "admin"})

// confirmedServer adds web-1 at 192.0.2.10 and confirms its ed25519 key.
func confirmedServer(t *testing.T, svc *Service, k *keyscan) Server {
	t.Helper()
	srv := addSSH(t, svc, ansibletest.RecordedHost, "192.0.2.10", 22)
	k.set(t, "x ssh-ed25519 "+keyED, "x ssh-rsa "+keyRSA)
	if _, err := svc.TrustHostKey(asAdmin, 1, srv.ID, fingerprint(keyED)); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Get(context.Background(), 1, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestConfirmedKeyRecordsWhenAndWho(t *testing.T) {
	k := fakeKeyscan(t)
	svc, clk, _ := newService(t)
	srv := confirmedServer(t, svc, k)
	if srv.HostKeyConfirmedAt == nil || !srv.HostKeyConfirmedAt.Equal(clk.Now().UTC().Truncate(1e9)) || srv.HostKeyConfirmedBy != "admin" {
		t.Errorf("confirmed at %v by %q, want now by admin", srv.HostKeyConfirmedAt, srv.HostKeyConfirmedBy)
	}
	if srv.HostKeyChangedFingerprint != "" || srv.HostKeyChangedType != "" || srv.HostKeyChangedAt != nil {
		t.Errorf("a confirmed server has changed fields: %+v", srv)
	}
	none := addSSH(t, svc, "web-2", "192.0.2.11", 22)
	if none.HostKeyConfirmedAt != nil || none.HostKeyConfirmedBy != "" {
		t.Errorf("an unconfirmed server says confirmed at %v by %q", none.HostKeyConfirmedAt, none.HostKeyConfirmedBy)
	}
}

func TestScanSeesAChangedKey(t *testing.T) {
	k := fakeKeyscan(t)
	svc, clk, dir := newService(t)
	srv := confirmedServer(t, svc, k)
	before := readKeyFile(t, dir, srv)

	k.set(t, "x ssh-rsa "+keyRSA, "x ssh-ed25519 "+keyED2)
	p, err := svc.ProbeHostKey(asAdmin, 1, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if p.ConfirmedFingerprint != fingerprint(keyED) {
		t.Errorf("probe confirmed_fingerprint %q", p.ConfirmedFingerprint)
	}
	for _, key := range p.Keys {
		if key.SameAsConfirmed {
			t.Errorf("key %+v is not the confirmed one", key)
		}
	}
	got, _ := svc.Get(context.Background(), 1, srv.ID)
	if got.HostKeyState != HostKeyChanged || got.HostKeyTrusted || got.HostKeyFingerprint != fingerprint(keyED) || got.HostKeyType != "ssh-ed25519" {
		t.Errorf("after a scan that saw another key the server is %+v", got)
	}
	// The new key is the one of the confirmed key's type, not the first.
	if got.HostKeyChangedFingerprint != fingerprint(keyED2) || got.HostKeyChangedType != "ssh-ed25519" ||
		got.HostKeyChangedAt == nil || !got.HostKeyChangedAt.Equal(clk.Now().UTC().Truncate(1e9)) {
		t.Errorf("changed fields %q %q %v", got.HostKeyChangedFingerprint, got.HostKeyChangedType, got.HostKeyChangedAt)
	}
	if got.HostKeyConfirmedBy != "admin" || got.HostKeyConfirmedAt == nil {
		t.Errorf("a changed server lost who confirmed its key: %+v", got)
	}
	if after := readKeyFile(t, dir, srv); after != before {
		t.Errorf("the key file changed to %q", after)
	}
	ev := serverEvents(t, svc.db, srv.ID, "server.host_key_changed")
	want := map[string][2]any{
		"host_key_fingerprint": {fingerprint(keyED), fingerprint(keyED2)},
		"host_key_type":        {"ssh-ed25519", "ssh-ed25519"},
		"found_by":             {nil, "scan"},
	}
	if len(ev) != 1 || fmt.Sprint(ev[0].changes) != fmt.Sprint(want) || ev[0].actor != "admin" {
		t.Fatalf("events %+v, want one with %v", ev, want)
	}

	// The same new key again records nothing more.
	if _, err := svc.ProbeHostKey(asAdmin, 1, srv.ID); err != nil {
		t.Fatal(err)
	}
	if ev := serverEvents(t, svc.db, srv.ID, "server.host_key_changed"); len(ev) != 1 {
		t.Errorf("the same new key recorded %d events", len(ev))
	}
	// Seeing the confirmed key again does not clear the mark by itself.
	k.set(t, "x ssh-ed25519 "+keyED)
	p, err = svc.ProbeHostKey(asAdmin, 1, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Keys) != 1 || !p.Keys[0].SameAsConfirmed {
		t.Errorf("probe keys %+v, want the confirmed key marked", p.Keys)
	}
	if got, _ := svc.Get(context.Background(), 1, srv.ID); got.HostKeyState != HostKeyChanged {
		t.Errorf("a scan of the old key cleared the mark: %+v", got)
	}
	// Yet another key replaces the new key's fields.
	k.set(t, "x ssh-ed25519 "+keyED3)
	if _, err := svc.ProbeHostKey(asAdmin, 1, srv.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := svc.Get(context.Background(), 1, srv.ID); got.HostKeyChangedFingerprint != fingerprint(keyED3) {
		t.Errorf("a third key left %q", got.HostKeyChangedFingerprint)
	}
	if ev := serverEvents(t, svc.db, srv.ID, "server.host_key_changed"); len(ev) != 2 {
		t.Errorf("a third key recorded %d events in all, want 2", len(ev))
	}
}

// A server that still sends its confirmed key, among others, has not
// changed.
func TestScanThatSeesTheConfirmedKeyChangesNothing(t *testing.T) {
	k := fakeKeyscan(t)
	svc, _, _ := newService(t)
	srv := confirmedServer(t, svc, k)
	k.set(t, "x ssh-rsa "+keyRSA, "x ssh-ed25519 "+keyED)
	p, err := svc.ProbeHostKey(asAdmin, 1, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Keys) != 2 || p.Keys[0].SameAsConfirmed || !p.Keys[1].SameAsConfirmed {
		t.Errorf("probe keys %+v", p.Keys)
	}
	if got, _ := svc.Get(context.Background(), 1, srv.ID); got.HostKeyState != HostKeyConfirmed {
		t.Errorf("server %+v", got)
	}
	if ev := serverEvents(t, svc.db, srv.ID, "server.host_key_changed"); len(ev) != 0 {
		t.Errorf("events %+v", ev)
	}
}

// changedServer is confirmedServer after a scan that saw keyED2.
func changedServer(t *testing.T, svc *Service, k *keyscan) Server {
	t.Helper()
	srv := confirmedServer(t, svc, k)
	k.set(t, "x ssh-ed25519 "+keyED2)
	if _, err := svc.ProbeHostKey(asAdmin, 1, srv.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := svc.Get(context.Background(), 1, srv.ID)
	if got.HostKeyState != HostKeyChanged {
		t.Fatalf("server %+v, want changed", got)
	}
	return got
}

func TestChangedKeyStopsRunsAndTests(t *testing.T) {
	fake := ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), ansibletest.Reply{})
	k := fakeKeyscan(t)
	svc, _, dir := newService(t)
	srv := changedServer(t, svc, k)
	unconfirmed := addSSH(t, svc, "web-2", "192.0.2.11", 22)

	var ue *UntrustedError
	if _, err := svc.Retest(asAdmin, 1, srv.ID); !errors.As(err, &ue) || !ue.Changed || len(ue.Servers) != 1 || ue.Servers[0].ID != srv.ID {
		t.Errorf("test of a changed server: %v", err)
	}
	if _, err := RunKnownHosts(dir, []Server{srv}); !errors.As(err, &ue) || !ue.Changed {
		t.Errorf("run file of a changed server: %v", err)
	}
	// Changed wins over not confirmed and names only the changed servers.
	err := HostKeyError([]Server{unconfirmed, srv})
	if !errors.As(err, &ue) || !ue.Changed || len(ue.Servers) != 1 || ue.Servers[0].ID != srv.ID {
		t.Errorf("HostKeyError of both kinds: %v", err)
	}
	err = HostKeyError([]Server{unconfirmed})
	if !errors.As(err, &ue) || ue.Changed || len(ue.Servers) != 1 {
		t.Errorf("HostKeyError of an unconfirmed server: %v", err)
	}
	if HostKeyError(nil) != nil {
		t.Error("HostKeyError of nothing is not nil")
	}
	if _, err := svc.CollectFacts(asAdmin, 1, srv.ID); !errors.As(err, &ue) || !ue.Changed {
		t.Errorf("facts of a changed server: %v", err)
	}
	if calls := fake.Calls(t); len(calls) != 0 {
		t.Errorf("ansible ran: %q", calls)
	}
}

func TestAcceptingTheNewKey(t *testing.T) {
	k := fakeKeyscan(t)
	svc, _, dir := newService(t)
	srv := changedServer(t, svc, k)
	res, err := svc.TrustHostKey(asAdmin, 1, srv.ID, fingerprint(keyED2))
	if err != nil {
		t.Fatal(err)
	}
	if res.HostKeyState != HostKeyConfirmed || !res.HostKeyTrusted {
		t.Errorf("answer %+v", res)
	}
	got, _ := svc.Get(context.Background(), 1, srv.ID)
	if got.HostKeyState != HostKeyConfirmed || got.HostKeyFingerprint != fingerprint(keyED2) ||
		got.HostKeyChangedFingerprint != "" || got.HostKeyChangedAt != nil {
		t.Errorf("after accepting, the server is %+v", got)
	}
	if line := readKeyFile(t, dir, srv); line != "192.0.2.10 ssh-ed25519 "+keyED2+"\n" {
		t.Errorf("key file %q", line)
	}
	ev := serverEvents(t, svc.db, srv.ID, "server.host_key_trusted")
	if len(ev) != 2 || ev[1].changes["host_key_fingerprint"] != [2]any{fingerprint(keyED), fingerprint(keyED2)} {
		t.Errorf("events %+v, want the second with old and new", ev)
	}
}

func TestAcceptingANewKeyTheServerNoLongerSends(t *testing.T) {
	k := fakeKeyscan(t)
	svc, _, _ := newService(t)
	srv := changedServer(t, svc, k)
	k.set(t, "x ssh-ed25519 "+keyED3)
	var mm *HostKeyMismatchError
	if _, err := svc.TrustHostKey(asAdmin, 1, srv.ID, fingerprint(keyED2)); !errors.As(err, &mm) {
		t.Fatalf("accepting a key no longer sent: %v", err)
	}
	if got, _ := svc.Get(context.Background(), 1, srv.ID); got.HostKeyState != HostKeyChanged || got.HostKeyFingerprint != fingerprint(keyED) {
		t.Errorf("server %+v", got)
	}
}

func TestKeepingTheOldKey(t *testing.T) {
	fake := ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-hostkey"), ansibletest.Reply{})
	k := fakeKeyscan(t)
	svc, _, dir := newService(t)
	srv := changedServer(t, svc, k)
	scans := len(k.calls(t))

	res, err := svc.TrustHostKey(asAdmin, 1, srv.ID, fingerprint(keyED))
	if err != nil {
		t.Fatal(err)
	}
	if len(k.calls(t)) != scans {
		t.Error("keeping the old key scanned the server")
	}
	if res.HostKeyState != HostKeyChanged || res.HostKeyTrusted || res.Fingerprint != fingerprint(keyED) || len(res.Fingerprints) != 0 {
		t.Errorf("answer %+v", res)
	}
	got, _ := svc.Get(context.Background(), 1, srv.ID)
	if got.HostKeyState != HostKeyChanged {
		t.Errorf("after a keep the server is %+v", got)
	}
	ev := serverEvents(t, svc.db, srv.ID, "server.host_key_kept")
	want := map[string][2]any{"kept_fingerprint": {nil, fingerprint(keyED)}, "refused_fingerprint": {nil, fingerprint(keyED2)}}
	if len(ev) != 1 || fmt.Sprint(ev[0].changes) != fmt.Sprint(want) {
		t.Errorf("events %+v, want %v", ev, want)
	}
	// Runs stay refused.
	var ue *UntrustedError
	if _, err := RunKnownHosts(dir, []Server{got}); !errors.As(err, &ue) || !ue.Changed {
		t.Errorf("run file after a keep: %v", err)
	}
	if err := HostKeyError([]Server{got}); !errors.As(err, &ue) || !ue.Changed {
		t.Errorf("a run after a keep: %v", err)
	}

	// The test is allowed; one that fails over the host key leaves the mark.
	tested, err := svc.Retest(asAdmin, 1, srv.ID)
	if err != nil {
		t.Fatalf("test after a keep: %v", err)
	}
	if tested.HostKeyState != HostKeyChanged {
		t.Errorf("a failed test cleared the mark: %+v", tested)
	}
	if len(fake.Calls(t)) != 1 {
		t.Errorf("ansible calls %q", fake.Calls(t))
	}

	// One whose login passes clears it.
	fake2 := ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), ansibletest.Reply{})
	tested, err = svc.Retest(asAdmin, 1, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(fake2.Calls(t)) != 1 {
		t.Errorf("ansible calls %q", fake2.Calls(t))
	}
	if tested.HostKeyState != HostKeyConfirmed || tested.HostKeyFingerprint != fingerprint(keyED) || tested.HostKeyChangedFingerprint != "" {
		t.Errorf("after a passing test the server is %+v", tested)
	}
	ev = serverEvents(t, svc.db, srv.ID, "server.host_key_change_cleared")
	want = map[string][2]any{"host_key_changed_fingerprint": {fingerprint(keyED2), ""}, "reason": {nil, "connection_test_passed"}}
	if len(ev) != 1 || fmt.Sprint(ev[0].changes) != fmt.Sprint(want) {
		t.Errorf("events %+v, want %v", ev, want)
	}
}

// Without a keep, a test that passed could not have run, and nothing
// else clears the mark: a scan of the old key was tested above.
func TestAnotherKeyForgetsAKeep(t *testing.T) {
	k := fakeKeyscan(t)
	svc, _, _ := newService(t)
	srv := changedServer(t, svc, k)
	if _, err := svc.TrustHostKey(asAdmin, 1, srv.ID, fingerprint(keyED)); err != nil {
		t.Fatal(err)
	}
	k.set(t, "x ssh-ed25519 "+keyED3)
	if _, err := svc.ProbeHostKey(asAdmin, 1, srv.ID); err != nil {
		t.Fatal(err)
	}
	var ue *UntrustedError
	if _, err := svc.Retest(asAdmin, 1, srv.ID); !errors.As(err, &ue) || !ue.Changed {
		t.Errorf("a test after a third key: %v, want refused", err)
	}
}

// A connection test in which ssh refused the server over its host key
// makes mangest scan it once.
func TestRefusedConnectionTestScansOnce(t *testing.T) {
	ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-hostkey"), ansibletest.Reply{})
	k := fakeKeyscan(t)
	svc, _, _ := newService(t)
	srv := confirmedServer(t, svc, k)
	k.set(t, "x ssh-ed25519 "+keyED2)
	scans := len(k.calls(t))
	if _, err := svc.Retest(asAdmin, 1, srv.ID); err != nil {
		t.Fatal(err)
	}
	if n := len(k.calls(t)) - scans; n != 1 {
		t.Errorf("%d scans after the test, want 1", n)
	}
	got, _ := svc.Get(context.Background(), 1, srv.ID)
	if got.HostKeyState != HostKeyChanged || got.HostKeyChangedFingerprint != fingerprint(keyED2) {
		t.Errorf("server %+v", got)
	}
	ev := serverEvents(t, svc.db, srv.ID, "server.host_key_changed")
	if len(ev) != 1 || ev[0].changes["found_by"] != [2]any{nil, "connection_test"} {
		t.Errorf("events %+v", ev)
	}
}

// A test that fails for another reason scans nothing.
func TestOtherFailedTestScansNothing(t *testing.T) {
	ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-denied"), ansibletest.Reply{})
	k := fakeKeyscan(t)
	svc, _, _ := newService(t)
	srv := confirmedServer(t, svc, k)
	scans := len(k.calls(t))
	if _, err := svc.Retest(asAdmin, 1, srv.ID); err != nil {
		t.Fatal(err)
	}
	if n := len(k.calls(t)) - scans; n != 0 {
		t.Errorf("%d scans after a refused login", n)
	}
}

// The runs package calls SeeHostKeys for the servers ssh refused over
// their host key in a run.
func TestSeeHostKeysAfterARun(t *testing.T) {
	k := fakeKeyscan(t)
	svc, _, _ := newService(t)
	srv := confirmedServer(t, svc, k)
	other := addSSH(t, svc, "web-2", "192.0.2.11", 22)
	k.set(t, "x ssh-ed25519 "+keyED2)
	scans := len(k.calls(t))
	if err := svc.SeeHostKeys(asAdmin, 1, []int64{srv.ID, other.ID}, "run"); err != nil {
		t.Fatal(err)
	}
	// A server with no confirmed key has nothing to change from.
	if n := len(k.calls(t)) - scans; n != 1 {
		t.Errorf("%d scans, want 1", n)
	}
	got, _ := svc.Get(context.Background(), 1, srv.ID)
	if got.HostKeyState != HostKeyChanged {
		t.Errorf("server %+v", got)
	}
	ev := serverEvents(t, svc.db, srv.ID, "server.host_key_changed")
	if len(ev) != 1 || ev[0].changes["found_by"] != [2]any{nil, "run"} {
		t.Errorf("events %+v", ev)
	}
}

func TestAddressChangeClearsAChange(t *testing.T) {
	k := fakeKeyscan(t)
	svc, _, _ := newService(t)
	srv := changedServer(t, svc, k)
	got, err := svc.Update(asAdmin, 1, srv.ID, Change{Address: ptr("192.0.2.99")})
	if err != nil {
		t.Fatal(err)
	}
	if got.HostKeyState != HostKeyNone || got.HostKeyChangedFingerprint != "" || got.HostKeyChangedAt != nil {
		t.Errorf("after an address change the server is %+v", got)
	}
	if again, _ := svc.Get(context.Background(), 1, srv.ID); again.HostKeyChangedFingerprint != "" || again.HostKeyConfirmedAt != nil {
		t.Errorf("stored %+v", again)
	}
}

// An address that is not a host name or an IP address is never
// scanned, wherever it came from.
func TestScanRefusesAnAddressThatIsNotAHost(t *testing.T) {
	k := fakeKeyscan(t, threeKeys()...)
	svc, _, _ := newService(t)
	srv := addSSH(t, svc, "web-1", "192.0.2.10", 22)
	for _, bad := range []string{"-fnotes.env", "evil.example,*"} {
		if _, err := svc.db.Exec(`UPDATE servers SET address = ? WHERE id = ?`, bad, srv.ID); err != nil {
			t.Fatal(err)
		}
		_, err := svc.ProbeHostKey(asAdmin, 1, srv.ID)
		var fe *FieldError
		if !errors.As(err, &fe) || fe.Field != "address" {
			t.Errorf("scan of %q: %v, want a field error on address", bad, err)
		}
		if _, err := svc.TrustHostKey(asAdmin, 1, srv.ID, fingerprint(keyED)); !errors.As(err, &fe) || fe.Field != "address" {
			t.Errorf("confirm at %q: %v", bad, err)
		}
	}
	if calls := k.calls(t); len(calls) != 0 {
		t.Errorf("ssh-keyscan ran: %q", calls)
	}
}

func TestScanPutsDashDashBeforeTheHost(t *testing.T) {
	k := fakeKeyscan(t, threeKeys()...)
	svc, _, _ := newService(t)
	srv := addSSH(t, svc, "web-1", "192.0.2.10", 2222)
	if _, err := svc.ProbeHostKey(asAdmin, 1, srv.ID); err != nil {
		t.Fatal(err)
	}
	if calls := k.calls(t); len(calls) != 1 || calls[0] != "-p 2222 -T 10 -- 192.0.2.10" {
		t.Errorf("ssh-keyscan calls %q", calls)
	}
}

func TestAddressByHandRefusesOptionsAndPatterns(t *testing.T) {
	svc, _, _ := newService(t)
	srv := addSSH(t, svc, "web-1", "192.0.2.10", 22)
	for _, bad := range []string{"-fnotes.env", "evil.example,*", "a b", "web?", "web!1", "x\ty"} {
		in := input("web-9", ConnectionSSH)
		in.Address = str(bad)
		var fe *FieldError
		if _, err := svc.Create(asAdmin, 1, in); !errors.As(err, &fe) || fe.Field != "address" {
			t.Errorf("add with address %q: %v", bad, err)
		}
		if _, err := svc.Update(asAdmin, 1, srv.ID, Change{Address: ptr(bad)}); !errors.As(err, &fe) || fe.Field != "address" {
			t.Errorf("change to address %q: %v", bad, err)
		}
	}
	for _, good := range []string{"web-1.example.com", "192.0.2.10", "2001:db8::10", "web_1"} {
		if !ValidHost(good) {
			t.Errorf("ValidHost(%q) is false", good)
		}
	}
}

func ptr[T any](v T) *T { return &v }
