package inventory

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"mangest/internal/ansible"
	"mangest/internal/ansible/ansibletest"
	"mangest/internal/servers"
)

// A sync that moves a server to another address clears its host key and
// deletes its file; so does no longer following the file.
func TestSyncAndUnfollowDropHostKeyFiles(t *testing.T) {
	needAnsible(t)
	blob := []byte("made-up host key")
	sum := sha256.Sum256(blob)
	fp := "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
	keys := filepath.Join(t.TempDir(), "keys")
	if err := os.WriteFile(keys, []byte("x ssh-ed25519 "+base64.StdEncoding.EncodeToString(blob)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ansibletest.StandIn(t, "ssh-keyscan", "#!/bin/sh\ncat "+ansibletest.Quote(keys)+"\n")

	hosts := "[web]\nweb-1 ansible_host=192.0.2.10\nweb-2 ansible_host=192.0.2.11\n"
	f := newFixture(t, map[string]file{"inventories/hosts.ini": {text: hosts}})
	ctx := context.Background()
	ff, err := f.svc.Follow(ctx, 1, FollowInput{RepositoryID: f.repo, Path: "inventories/hosts.ini", EnvironmentID: 1,
		SSHUser: "deploy", SSHKeyPath: "/k"})
	if err != nil {
		t.Fatal(err)
	}
	// Follow queued background connection tests. One still queued when a
	// key below is trusted would run a real ssh to 192.0.2.10; this test
	// is about key files, so those tests are stopped first.
	if err := f.servers.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	all := f.serversByName(t)
	keyFile := func(name string) string {
		return filepath.Join(f.data, "projects", "1", "known_hosts.d", strconv.FormatInt(all[name].ID, 10))
	}
	for _, name := range []string{"web-1", "web-2"} {
		if _, err := f.servers.TrustHostKey(ctx, 1, all[name].ID, fp); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(keyFile(name)); err != nil {
			t.Fatal(err)
		}
	}

	f.commit(t, map[string]string{"inventories/hosts.ini": "[web]\nweb-1 ansible_host=192.0.2.99\nweb-2 ansible_host=192.0.2.11\n"})
	f.sync(t)
	now := f.serversByName(t)
	if s := now["web-1"]; s.Address != "192.0.2.99" || s.HostKeyState != servers.HostKeyNone {
		t.Errorf("web-1 after the sync %+v, want the new address and no key", s)
	}
	if _, err := os.Stat(keyFile("web-1")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("web-1's key file after the sync: %v, want it gone", err)
	}
	if s := now["web-2"]; s.HostKeyState != servers.HostKeyConfirmed {
		t.Errorf("web-2 %+v, want its key kept", s)
	}

	if err := f.svc.Unfollow(ctx, 1, ff.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(keyFile("web-2")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("web-2's key file after unfollowing: %v, want it gone", err)
	}
}

const notAHost = "Its address in the file is not a host name or an IP address, so mangest cannot use it."

// An address ssh-keyscan could read as
// an option, or a known-hosts file as a pattern, is skipped with a reason.
func TestPlanSkipsAnAddressThatIsNotAHost(t *testing.T) {
	nobody := func(string) bool { return false }
	in := []ansible.ListedHost{
		listed("opt-1", nil, map[string]ansible.Value{ansible.VarHost: text("-fnotes.env")}),
		listed("pattern-1", nil, map[string]ansible.Value{ansible.VarHost: text("evil.example,*")}),
		listed("space-1", nil, map[string]ansible.Value{ansible.VarHost: text("a b")}),
		listed("ok-1", nil, map[string]ansible.Value{ansible.VarHost: text("2001:db8::10")}),
		listed("ok-2", nil, nil),
	}
	hosts, skipped := Plan(in, nobody)
	if len(hosts) != 2 || hosts[0].Name != "ok-1" || hosts[1].Name != "ok-2" {
		t.Errorf("hosts %v, want ok-1 and ok-2", hosts)
	}
	if len(skipped) != 3 {
		t.Fatalf("skipped %v, want three", skipped)
	}
	for _, s := range skipped {
		if s.Reason != notAHost {
			t.Errorf("%s: reason %q", s.Name, s.Reason)
		}
	}
}

// The same through a file followed for the first time, and through a later
// read of it.
func TestFollowAndReadSkipAnAddressThatIsNotAHost(t *testing.T) {
	needAnsible(t)
	f := newFixture(t, map[string]file{"inventories/hosts.ini": {text: "[web]\nweb-1 ansible_host=192.0.2.10\nweb-2 ansible_host=-fnotes.env\nweb-3 ansible_host=evil.example,*\n"}})
	ff, err := f.svc.Follow(context.Background(), 1, FollowInput{RepositoryID: f.repo, Path: "inventories/hosts.ini", EnvironmentID: 1,
		SSHUser: "deploy", SSHKeyPath: "/k"})
	if err != nil {
		t.Fatal(err)
	}
	reasons := map[string]string{}
	for _, s := range ff.Skipped {
		reasons[s.Name] = s.Reason
	}
	if reasons["web-2"] != notAHost || reasons["web-3"] != notAHost {
		t.Errorf("skipped %v, want web-2 and web-3 with the reason", ff.Skipped)
	}
	all := f.serversByName(t)
	if _, ok := all["web-2"]; ok {
		t.Error("web-2 was added")
	}
	if all["web-1"].Address != "192.0.2.10" {
		t.Errorf("web-1 %+v", all["web-1"])
	}

	f.commit(t, map[string]string{"inventories/hosts.ini": "[web]\nweb-1 ansible_host=-fnotes.env\n"})
	f.sync(t)
	now := f.serversByName(t)
	if s := now["web-1"]; s.Address != "192.0.2.10" || s.InInventory {
		t.Errorf("web-1 after a read that gave it a bad address %+v, want it kept as it was and out of the file", s)
	}
	got, err := f.svc.Get(context.Background(), 1, ff.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Skipped) != 1 || got.Skipped[0].Name != "web-1" || got.Skipped[0].Reason != notAHost {
		t.Errorf("skipped after the read %v", got.Skipped)
	}
}
