package inventory

import (
	"context"
	"errors"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"mangest/internal/ansible/ansibletest"
	"mangest/internal/servers"
)

// heldAnsible is a stand-in ansible whose calls are numbered from 1. Call
// n waits while hold.n exists until release.n does, then answers a ping of
// its host: refused when fail.n exists, pong otherwise.
type heldAnsible struct{ dir string }

func newHeldAnsible(t *testing.T) heldAnsible {
	t.Helper()
	dir := t.TempDir()
	for name, rec := range map[string]string{"ok.json": "ping-ok", "fail.json": "ping-refused"} {
		out := strings.ReplaceAll(ansibletest.Recorded(t, rec).Stdout, ansibletest.RecordedHost, "__HOST__")
		if err := os.WriteFile(filepath.Join(dir, name), []byte(out), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script := `#!/bin/sh
[ "$1" = --warm-up ] && exit 0
d=` + ansibletest.Quote(dir) + `
prev=; host=
for a in "$@"; do
  if [ "$prev" = "--limit" ]; then host=$(cat "${a#@}"); fi
  prev=$a
done
n=1
while ! mkdir "$d/call.$n" 2>/dev/null; do n=$((n+1)); done
if [ -f "$d/hold.$n" ]; then
  while [ ! -f "$d/release.$n" ]; do sleep 0.05; done
fi
reply=ok.json
[ -f "$d/fail.$n" ] && reply=fail.json
sed "s/__HOST__/$host/g" "$d/$reply"
[ "$reply" = ok.json ] || exit 4
`
	bin := ansibletest.StandIn(t, "ansible", script)
	if out, err := osexec.Command(filepath.Join(bin, "ansible"), "--warm-up").CombinedOutput(); err != nil {
		t.Fatalf("start the stand-in ansible: %v\n%s", err, out)
	}
	return heldAnsible{dir: dir}
}

func (h heldAnsible) mark(t *testing.T, name string, n int) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(h.dir, fmt.Sprintf("%s.%d", name, n)), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// waitCall waits until call n has started.
func (h heldAnsible) waitCall(t *testing.T, n int) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(h.dir, fmt.Sprintf("call.%d", n))); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("call %d of the stand-in ansible did not start", n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A test that ends after the server's settings changed says nothing about
// the new ones. It is not saved over the not_tested the change left, and
// the new settings' own test is.
func TestOldTestDoesNotOverwriteNewSettings(t *testing.T) {
	needAnsible(t)
	// A local host: an ssh one is not tested until its host key is
	// confirmed (TestSyncAndUnfollowDropHostKeyFiles).
	f := newFixture(t, map[string]file{"inventories/one.ini": {text: "[web]\nweb-1 ansible_connection=local\n"}})
	ansible := newHeldAnsible(t)
	ctx := context.Background()
	// Call 1 is the test after following; call 2 the old test, held and
	// failing; call 3 the test of the new user, held until the end.
	ansible.mark(t, "hold", 2)
	ansible.mark(t, "fail", 2)
	ansible.mark(t, "hold", 3)
	ff := f.follow(t, "inventories/one.ini")
	web := f.waitTested(t)["web-1"]
	if web.Status != servers.ServerReady {
		t.Fatalf("after following: %+v", web)
	}

	type result struct {
		srv servers.Server
		err error
	}
	old := make(chan result, 1)
	go func() {
		srv, err := f.servers.Retest(ctx, 1, web.ID)
		old <- result{srv, err}
	}()
	ansible.waitCall(t, 2)

	user := "deploy"
	if _, err := f.svc.Change(ctx, 1, ff.ID, FileChange{SSHUser: &user}); err != nil {
		t.Fatal(err)
	}
	ansible.waitCall(t, 3)
	ansible.mark(t, "release", 2)
	r := <-old
	if r.err != nil {
		t.Fatalf("the old test: %v", r.err)
	}
	now := f.serversByName(t)["web-1"]
	if now.Status != servers.ServerNotTested || now.SSHUser != "deploy" || r.srv.Status != servers.ServerNotTested {
		t.Errorf("the old test was saved over the new settings: now %+v, Retest answered %+v", now, r.srv)
	}

	ansible.mark(t, "release", 3)
	if got := f.waitTested(t)["web-1"]; got.Status != servers.ServerReady || got.SSHUser != "deploy" {
		t.Errorf("after the new settings' test: %+v", got)
	}
}

// A change of settings does not need the file to be readable now: the
// servers take the new values on the hosts of the last good read, and the
// file stays unreadable with its error, as the read left it.
func TestChangeOfAnUnreadableFile(t *testing.T) {
	needAnsible(t)
	f := newFixture(t, map[string]file{"inventories/lab.ini": {text: lab}})
	newStandIn(t)
	ctx := context.Background()
	ff := f.follow(t, "inventories/lab.ini")
	f.waitTested(t)
	f.commit(t, map[string]string{"inventories/lab.ini": "[web\nweb-1\n"})
	f.sync(t)
	before, err := f.svc.Get(ctx, 1, ff.ID)
	if err != nil {
		t.Fatal(err)
	}
	if before.Status != StatusUnreadable {
		t.Fatalf("after the broken commit: %+v", before)
	}

	user, sudo := "deploy", true
	got, err := f.svc.Change(ctx, 1, ff.ID, FileChange{SSHUser: &user, UsesSudo: &sudo})
	if err != nil {
		t.Fatalf("change of an unreadable file: %v", err)
	}
	if got.SSHUser != "deploy" || !got.UsesSudo || got.Status != StatusUnreadable || got.Error != before.Error ||
		got.ReadCommit != before.ReadCommit || !got.ReadAt.Equal(*before.ReadAt) || got.ServerCount != 3 {
		t.Errorf("followed file after the change %+v, before %+v", got, before)
	}
	all := f.serversByName(t)
	if len(all) != 3 {
		t.Fatalf("servers %v", all)
	}
	for name, s := range all {
		if s.SSHUser != "deploy" || !s.UsesSudo || !s.InInventory {
			t.Errorf("%s: %+v, want the new settings", name, s)
		}
	}
	// Taking the setting back gives the servers the file's own user again,
	// from the last good read.
	empty := ""
	if _, err := f.svc.Change(ctx, 1, ff.ID, FileChange{SSHUser: &empty}); err != nil {
		t.Fatal(err)
	}
	for name, s := range f.serversByName(t) {
		if s.SSHUser != "" {
			t.Errorf("%s: user %q, want the file's own", name, s.SSHUser)
		}
	}
	f.waitTested(t)
}

// Changes of different fields at the same moment all stay.
func TestChangesAtTheSameMoment(t *testing.T) {
	needAnsible(t)
	f := newFixture(t, map[string]file{"inventories/lab.ini": {text: lab}})
	newStandIn(t)
	ctx := context.Background()
	ff := f.follow(t, "inventories/lab.ini")
	f.waitTested(t)
	key := filepath.Join(t.TempDir(), "id_ed25519")
	for round := range 3 {
		user := fmt.Sprintf("deploy%d", round)
		sudo := round%2 == 0
		changes := []FileChange{{SSHUser: &user}, {UsesSudo: &sudo}, {SSHKeyPath: &key}}
		var wg sync.WaitGroup
		errs := make([]error, len(changes))
		for i, ch := range changes {
			wg.Go(func() { _, errs[i] = f.svc.Change(ctx, 1, ff.ID, ch) })
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatal(err)
		}
		got, err := f.svc.Get(ctx, 1, ff.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.SSHUser != user || got.UsesSudo != sudo || got.SSHKeyPath != key {
			t.Errorf("round %d: %+v, want user %s, uses_sudo %v and the key", round, got, user, sudo)
		}
		for name, s := range f.serversByName(t) {
			if s.SSHUser != user || s.UsesSudo != sudo || s.SSHKeyPath != key {
				t.Errorf("round %d: %s: %+v", round, name, s)
			}
		}
	}
	f.waitTested(t)
}

// A change of settings gives them to the servers the file lists and
// changes nothing else: only a read decides which hosts are servers. A
// host the last read skipped, because a server added by hand had its name,
// stays skipped after that server is deleted, whether the file can be read
// now or not, until a read finds it.
func TestChangeKeepsTheLastRead(t *testing.T) {
	needAnsible(t)
	for _, broken := range []bool{true, false} {
		t.Run(fmt.Sprintf("unreadable=%v", broken), func(t *testing.T) {
			f := newFixture(t, map[string]file{"inventories/lab.ini": {text: lab}})
			ansible := newStandIn(t)
			ctx := context.Background()
			manual, err := f.servers.Create(ctx, 1, servers.Input{Name: servers.Some("web-1"),
				Connection: servers.Some(servers.ConnectionLocal)})
			if err != nil {
				t.Fatal(err)
			}
			ff := f.follow(t, "inventories/lab.ini")
			f.waitTested(t)
			if broken {
				f.commit(t, map[string]string{"inventories/lab.ini": "[web\nweb-1\n"})
				if ch := f.sync(t); len(ch) != 1 || ch[0].Status != StatusUnreadable {
					t.Fatalf("changes %+v", ch)
				}
			}
			if err := f.servers.Delete(ctx, 1, manual.ID); err != nil {
				t.Fatal(err)
			}
			before, err := f.svc.Get(ctx, 1, ff.ID)
			if err != nil {
				t.Fatal(err)
			}
			if before.ServerCount != 2 || len(before.Skipped) != 1 || before.Skipped[0].Name != "web-1" {
				t.Fatalf("before the change: %+v", before)
			}
			eventsBefore := len(f.events(t))

			user := "deploy"
			got, err := f.svc.Change(ctx, 1, ff.ID, FileChange{SSHUser: &user})
			if err != nil {
				t.Fatal(err)
			}
			if got.ServerCount != 2 || !reflect.DeepEqual(got.Skipped, before.Skipped) || got.Status != before.Status ||
				got.Error != before.Error || got.ReadCommit != before.ReadCommit || !got.ReadAt.Equal(*before.ReadAt) {
				t.Errorf("after the change %+v, before %+v", got, before)
			}
			all := f.serversByName(t)
			if _, ok := all["web-1"]; ok || len(all) != 2 {
				t.Errorf("servers %v, want web-2 and db-1 alone", all)
			}
			for name, s := range all {
				if s.SSHUser != "deploy" || !s.InInventory {
					t.Errorf("%s: %+v, want the new user", name, s)
				}
			}
			var changed []string
			for _, e := range f.events(t)[eventsBefore:] {
				changed = append(changed, e.action+" "+e.name)
			}
			slices.Sort(changed)
			if want := []string{"server.updated db-1", "server.updated web-2"}; !slices.Equal(changed, want) {
				t.Errorf("events %v, want %v", changed, want)
			}
			f.waitTested(t)

			// A good read finds the host now that its name is free.
			f.commit(t, map[string]string{"inventories/lab.ini": strings.Replace(lab, "db-1\n", "db-1\n\n[extra]\ndb-1\n", 1)})
			ch := f.sync(t)
			if len(ch) != 1 || ch[0].Status != StatusRead || !slices.Equal(ch[0].Added, []string{"web-1"}) {
				t.Errorf("changes %+v, want web-1 added", ch)
			}
			after, err := f.svc.Get(ctx, 1, ff.ID)
			if err != nil {
				t.Fatal(err)
			}
			if after.ServerCount != 3 || len(after.Skipped) != 0 || after.Status != StatusRead {
				t.Errorf("after the read %+v", after)
			}
			if web := f.waitTested(t)["web-1"]; web.SSHUser != "deploy" || web.Origin != servers.OriginInventory {
				t.Errorf("web-1 %+v, want it from the file with the file's settings", web)
			}
			if err := f.servers.Shutdown(ctx); err != nil {
				t.Fatal(err)
			}
			hosts := ansible.hosts(t)
			if i := slices.Index(hosts, "web-1"); i < 0 || slices.Contains(hosts[i+1:], "web-1") {
				t.Errorf("tested %v, want web-1 tested once", hosts)
			}
		})
	}
}
