package inventory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"mangest/internal/ansible/ansibletest"
	"mangest/internal/repos/repotest"
	"mangest/internal/servers"
)

// standIn is a stand-in ansible that answers a ping of the host its limit
// file names as Ansible would, and notes each call: the host, the first
// inventory it was given and the folder it ran in. With hang, each call
// starts a child that sleeps and waits for it.
type standIn struct{ dir string }

func newStandIn(t *testing.T) standIn {
	t.Helper()
	dir := t.TempDir()
	ping := strings.ReplaceAll(ansibletest.Recorded(t, "ping-ok").Stdout, ansibletest.RecordedHost, "__HOST__")
	if err := os.WriteFile(filepath.Join(dir, "ping.json"), []byte(ping), 0o600); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
[ "$1" = --warm-up ] && exit 0
d=` + ansibletest.Quote(dir) + `
prev=; host=; inv=
for a in "$@"; do
  if [ "$prev" = "--limit" ]; then host=$(cat "${a#@}"); fi
  if [ "$prev" = "--inventory" ] && [ -z "$inv" ]; then inv=$a; fi
  prev=$a
done
mkdir "$d/running.$$"
ls -d "$d"/running.* | wc -l >> "$d/at-once"
printf '%s|%s|%s\n' "$host" "$inv" "$PWD" >> "$d/calls.log"
if [ -f "$d/hang" ]; then
  sleep 600 &
  echo $! >> "$d/children"
  wait
fi
sleep 0.2
rmdir "$d/running.$$"
sed "s/__HOST__/$host/g" "$d/ping.json"
`
	bin := ansibletest.StandIn(t, "ansible", script)
	// macOS checks a new program the first time it runs.
	if out, err := osexec.Command(filepath.Join(bin, "ansible"), "--warm-up").CombinedOutput(); err != nil {
		t.Fatalf("start the stand-in ansible: %v\n%s", err, out)
	}
	return standIn{dir: dir}
}

// call is one call the stand-in received.
type call struct{ host, inventory, dir string }

func (s standIn) calls(t *testing.T) []call {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(s.dir, "calls.log"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []call
	for _, line := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
		p := strings.SplitN(line, "|", 3)
		out = append(out, call{p[0], p[1], p[2]})
	}
	return out
}

// hosts lists the hosts the stand-in was asked to ping, sorted.
func (s standIn) hosts(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, c := range s.calls(t) {
		out = append(out, c.host)
	}
	slices.Sort(out)
	return out
}

// mostAtOnce is the most calls the stand-in ever had running together.
func (s standIn) mostAtOnce(t *testing.T) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(s.dir, "at-once"))
	if err != nil {
		t.Fatal(err)
	}
	most := 0
	for _, f := range strings.Fields(string(b)) {
		n, err := strconv.Atoi(f)
		if err != nil {
			t.Fatal(err)
		}
		most = max(most, n)
	}
	return most
}

func (s standIn) hang(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(s.dir, "hang"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (s standIn) children(t *testing.T) []int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(s.dir, "children"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []int
	for _, f := range strings.Fields(string(b)) {
		pid, err := strconv.Atoi(f)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, pid)
	}
	return out
}

const lab = `[web]
web-1
web-2

[db]
db-1

[lab:children]
web
db

[all:vars]
ansible_connection=local
`

// commit writes files into the fixture's source repository and commits
// them. An empty text removes the file.
func (f fixture) commit(t *testing.T, files map[string]string) {
	t.Helper()
	for name, text := range files {
		p := filepath.Join(f.src, filepath.FromSlash(name))
		if text == "" {
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"add", "--all"}, {"commit", "--quiet", "-m", "change"}} {
		if out, err := repotest.Run(f.src, args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

// sync syncs the repository and reads its followed files again, as the
// sync call does.
func (f fixture) sync(t *testing.T) []Changes {
	t.Helper()
	if _, err := f.repos.Sync(context.Background(), f.repo); err != nil {
		t.Fatal(err)
	}
	ch, err := f.svc.AfterSync(context.Background(), f.repo)
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

func (f fixture) follow(t *testing.T, path string) FollowedFile {
	t.Helper()
	ff, err := f.svc.Follow(context.Background(), 1, FollowInput{RepositoryID: f.repo, Path: path, EnvironmentID: 1})
	if err != nil {
		t.Fatalf("follow %s: %v", path, err)
	}
	return ff
}

// serversByName lists project 1's servers by name.
func (f fixture) serversByName(t *testing.T) map[string]servers.Server {
	t.Helper()
	list, err := f.servers.List(context.Background(), 1, servers.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]servers.Server{}
	for _, s := range list {
		if _, dup := out[s.Name]; dup {
			t.Errorf("two servers named %s", s.Name)
		}
		out[s.Name] = s
	}
	return out
}

// waitTested waits until none of project 1's servers from files is
// not_tested.
func (f fixture) waitTested(t *testing.T) map[string]servers.Server {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		all := f.serversByName(t)
		waiting := []string{}
		for name, s := range all {
			if s.Origin == servers.OriginInventory && s.InInventory && s.Status == servers.ServerNotTested {
				waiting = append(waiting, name)
			}
		}
		if len(waiting) == 0 {
			return all
		}
		if time.Now().After(deadline) {
			t.Fatalf("still not tested after 30 seconds: %v", waiting)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

type event struct {
	action, name, actor string
	userID              sql.NullInt64
	changes             string
}

// events lists project 1's events about servers, oldest first.
func (f fixture) events(t *testing.T) []event {
	t.Helper()
	rows, err := f.db.Query(`SELECT action, subject_name, actor_name, actor_user_id, changes_json FROM audit_events
		WHERE project_id = 1 AND subject_type = 'server' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []event
	for rows.Next() {
		var e event
		if err := rows.Scan(&e.action, &e.name, &e.actor, &e.userID, &e.changes); err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// Follow reads the file, adds a server per host and tests each in the
// background with the file itself, limited to that server, in a copy of
// the repository at the commit read.
func TestFollowAddsAndTestsServers(t *testing.T) {
	needAnsible(t)
	f := newFixture(t, map[string]file{"inventories/lab.ini": {text: lab}})
	ansible := newStandIn(t)

	ff := f.follow(t, "inventories/lab.ini")
	if ff.Status != StatusRead || ff.ServerCount != 3 || len(ff.Skipped) != 0 || ff.Error != "" || ff.ReadAt == nil ||
		ff.ReadCommit == "" || ff.Environment.ID != 1 || ff.RepositoryID != f.repo {
		t.Errorf("followed file %+v", ff)
	}
	all := f.waitTested(t)
	for _, name := range []string{"db-1", "web-1", "web-2"} {
		s, ok := all[name]
		if !ok {
			t.Fatalf("no server %s: %v", name, all)
		}
		if s.Status != servers.ServerReady || s.Connection != servers.ConnectionLocal || s.Origin != servers.OriginInventory ||
			s.InventorySourceID == nil || *s.InventorySourceID != ff.ID || !s.InInventory {
			t.Errorf("server %s: %+v", name, s)
		}
	}
	if !slices.Equal(all["web-1"].Groups, []string{"lab", "web"}) {
		t.Errorf("web-1 groups %v", all["web-1"].Groups)
	}
	if got := ansible.hosts(t); !slices.Equal(got, []string{"db-1", "web-1", "web-2"}) {
		t.Errorf("tested %v, want each host once", got)
	}
	for _, c := range ansible.calls(t) {
		// The copy is made in a folder of its own, mangest-test-*, as
		// files/; the stand-in runs in files/ and gets the file in it.
		if !strings.HasSuffix(c.inventory, "/files/inventories/lab.ini") || !strings.HasSuffix(c.dir, "/files") ||
			!strings.HasPrefix(filepath.Base(filepath.Dir(c.dir)), "mangest-test-") ||
			filepath.Base(filepath.Dir(c.dir)) != filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(c.inventory)))) {
			t.Errorf("call for %s: inventory %s in %s, want the file itself in the copy", c.host, c.inventory, c.dir)
		}
	}
	ev := f.events(t)
	if len(ev) != 3 {
		t.Fatalf("events %+v, want one server.added per server", ev)
	}
	for _, e := range ev {
		if e.action != "server.added" || e.actor != "mangest" || e.userID.Valid {
			t.Errorf("event %+v", e)
		}
	}
	// A server the file lists cannot be changed or deleted by hand.
	if _, err := f.servers.Update(context.Background(), 1, all["web-1"].ID, servers.Change{}); !errors.Is(err, servers.ErrFromInventory) {
		t.Errorf("update: %v, want ErrFromInventory", err)
	}
	if err := f.servers.Delete(context.Background(), 1, all["web-1"].ID); !errors.Is(err, servers.ErrFromInventory) {
		t.Errorf("delete: %v, want ErrFromInventory", err)
	}
	if _, err := f.svc.Follow(context.Background(), 1, FollowInput{RepositoryID: f.repo, Path: "inventories/lab.ini",
		EnvironmentID: 1}); !errors.Is(err, ErrFollowed) {
		t.Errorf("following twice: %v, want ErrFollowed", err)
	}
}

// Following a file that is not one, or cannot be read, leaves nothing
// behind.
func TestFollowLeavesNothingOnError(t *testing.T) {
	needAnsible(t)
	f := newFixture(t, map[string]file{
		"inventories/lab.ini":    {text: lab},
		"inventories/broken.ini": {text: "[web\nweb-1\n"},
	})
	newStandIn(t)
	for path, want := range map[string]func(error) bool{
		"inventories/none.ini":   func(err error) bool { return errors.Is(err, ErrNotFound) },
		"inventories/broken.ini": func(err error) bool { var ue *UnreadableError; return errors.As(err, &ue) },
	} {
		_, err := f.svc.Follow(context.Background(), 1, FollowInput{RepositoryID: f.repo, Path: path, EnvironmentID: 1})
		if !want(err) {
			t.Errorf("follow %s: %v", path, err)
		}
	}
	_, err := f.svc.Follow(context.Background(), 1, FollowInput{RepositoryID: f.repo, Path: "inventories/lab.ini", EnvironmentID: 99})
	if !errors.Is(err, servers.ErrEnvironmentNotFound) {
		t.Errorf("follow into no environment: %v", err)
	}
	_, err = f.svc.Follow(context.Background(), 1, FollowInput{RepositoryID: 99, Path: "inventories/lab.ini", EnvironmentID: 1})
	if !errors.Is(err, ErrRepositoryNotFound) {
		t.Errorf("follow in no repository: %v", err)
	}
	var n int
	if err := f.db.QueryRow(`SELECT (SELECT COUNT(*) FROM inventory_sources) + (SELECT COUNT(*) FROM servers)
		+ (SELECT COUNT(*) FROM audit_events WHERE subject_type IN ('server', 'inventory_source'))`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d rows left behind, %v", n, err)
	}
}

// Acceptance: a host that leaves and comes back is the same server id;
// only a host's groups changed: the server is updated and not tested again.
func TestSyncFollowsTheFile(t *testing.T) {
	needAnsible(t)
	f := newFixture(t, map[string]file{"inventories/lab.ini": {text: lab}})
	ansible := newStandIn(t)
	ff := f.follow(t, "inventories/lab.ini")
	before := f.waitTested(t)

	// web-2 leaves, web-3 comes, db-1 gains a group.
	f.commit(t, map[string]string{"inventories/lab.ini": strings.Replace(
		strings.Replace(lab, "web-2\n", "web-3\n", 1), "[db]\ndb-1\n", "[db]\ndb-1\n\n[backup]\ndb-1\n", 1)})
	ch := f.sync(t)
	want := Changes{SourceID: ff.ID, Path: "inventories/lab.ini", Status: StatusRead,
		Added: []string{"web-3"}, Updated: []string{"db-1"}, Removed: []string{"web-2"}}
	if len(ch) != 1 || fmt.Sprint(ch[0]) != fmt.Sprint(want) {
		t.Fatalf("changes %+v, want %+v", ch, want)
	}
	now := f.serversByName(t)
	db := now["db-1"]
	if !slices.Equal(db.Groups, []string{"backup", "db", "lab"}) || db.Status != before["db-1"].Status ||
		!db.Test.TestedAt.Equal(before["db-1"].Test.TestedAt) {
		t.Errorf("db-1 %+v, want new groups and its old test", db)
	}
	web2 := now["web-2"]
	if web2.InInventory || web2.LeftInventoryAt == nil || web2.ID != before["web-2"].ID || web2.Status != before["web-2"].Status {
		t.Errorf("web-2 %+v, want it kept, out of the file", web2)
	}
	after := f.waitTested(t)
	// The read is done, so every test it asked for has been queued: wait
	// for the queue to empty.
	if err := f.servers.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := ansible.hosts(t); !slices.Equal(got, []string{"db-1", "web-1", "web-2", "web-3"}) {
		t.Errorf("tested %v, want web-3 alone after the first three", got)
	}
	if after["web-3"].Status != servers.ServerReady {
		t.Errorf("web-3 %+v", after["web-3"])
	}
	got, err := f.svc.Get(context.Background(), 1, ff.ID)
	if err != nil || got.ServerCount != 3 || got.ReadCommit == ff.ReadCommit {
		t.Errorf("followed file %+v, %v", got, err)
	}
	if _, err := f.servers.Retest(context.Background(), 1, web2.ID); err != nil {
		t.Errorf("a server out of the file cannot be tested: %v", err)
	}

	// web-2 comes back: the same server, tested again.
	f2 := f.restart(t)
	ansible2 := newStandIn(t)
	f2.commit(t, map[string]string{"inventories/lab.ini": strings.Replace(lab, "web-2\n", "web-2\nweb-3\n", 1)})
	ch = f2.sync(t)
	want = Changes{SourceID: ff.ID, Path: "inventories/lab.ini", Status: StatusRead,
		Added: []string{"web-2"}, Updated: []string{"db-1"}, Removed: []string{}}
	if len(ch) != 1 || fmt.Sprint(ch[0]) != fmt.Sprint(want) {
		t.Fatalf("changes %+v, want %+v", ch, want)
	}
	back := f2.waitTested(t)
	if back["web-2"].ID != before["web-2"].ID || !back["web-2"].InInventory || back["web-2"].LeftInventoryAt != nil {
		t.Errorf("web-2 came back as %+v, was %+v", back["web-2"], before["web-2"])
	}
	if err := f2.servers.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := ansible2.hosts(t); !slices.Equal(got, []string{"web-2"}) {
		t.Errorf("tested %v, want web-2 alone", got)
	}

	ev := f2.events(t)
	var got2 []string
	for _, e := range ev[3:] {
		if e.actor != "mangest" || e.userID.Valid {
			t.Errorf("event %+v not by mangest", e)
		}
		got2 = append(got2, e.action+" "+e.name)
	}
	slices.Sort(got2)
	wantEv := []string{"server.added web-3", "server.left_inventory web-2", "server.updated db-1",
		"server.updated db-1", "server.updated web-2"}
	if !slices.Equal(got2, wantEv) {
		t.Errorf("events %v, want %v", got2, wantEv)
	}
}

// restart gives a fixture with new servers and inventory services on the
// same database, for a test that shut the first ones down.
func (f fixture) restart(t *testing.T) fixture {
	t.Helper()
	srvs, err := servers.New(f.db, servers.Config{KnownHostsFile: filepath.Join(f.data, "known_hosts"), Files: f.repos})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := srvs.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	svc, err := New(f.db, Config{Source: f.repos, Servers: srvs, Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	f.svc, f.servers = svc, srvs
	return f
}

// Acceptance: a file that becomes unreadable after a sync is unreadable,
// with a plain error, and every server is as before. The next good read
// clears it.
func TestUnreadableAfterSync(t *testing.T) {
	needAnsible(t)
	f := newFixture(t, map[string]file{"inventories/lab.ini": {text: lab}})
	newStandIn(t)
	ff := f.follow(t, "inventories/lab.ini")
	before := f.waitTested(t)
	eventsBefore := len(f.events(t))

	for _, c := range []struct {
		name  string
		files map[string]string
	}{
		{"not an inventory", map[string]string{"inventories/lab.ini": "[web\nweb-1\n"}},
		{"gone", map[string]string{"inventories/lab.ini": ""}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f.commit(t, c.files)
			ch := f.sync(t)
			if len(ch) != 1 || ch[0].Status != StatusUnreadable || len(ch[0].Added)+len(ch[0].Updated)+len(ch[0].Removed) != 0 {
				t.Errorf("changes %+v", ch)
			}
			got, err := f.svc.Get(context.Background(), 1, ff.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != StatusUnreadable || got.Error == "" || strings.Contains(got.Error, "\n") ||
				got.ReadCommit != ff.ReadCommit || got.ServerCount != 3 {
				t.Errorf("followed file %+v", got)
			}
			now := f.serversByName(t)
			if !reflect.DeepEqual(now, before) {
				t.Errorf("servers changed:\n%+v\nwas\n%+v", now, before)
			}
			if n := len(f.events(t)); n != eventsBefore {
				t.Errorf("%d server events, was %d", n, eventsBefore)
			}
		})
	}

	f.commit(t, map[string]string{"inventories/lab.ini": lab})
	if ch := f.sync(t); len(ch) != 1 || ch[0].Status != StatusRead {
		t.Errorf("changes %+v", ch)
	}
	if got, _ := f.svc.Get(context.Background(), 1, ff.ID); got.Status != StatusRead || got.Error != "" {
		t.Errorf("followed file %+v after a good read", got)
	}
}

// Acceptance: a host named like a server added by hand is in skipped, and
// the hand-added server is untouched.
func TestHostNamedLikeAServerByHand(t *testing.T) {
	needAnsible(t)
	f := newFixture(t, map[string]file{"inventories/lab.ini": {text: lab}})
	ansible := newStandIn(t)
	ctx := context.Background()
	manual, err := f.servers.Create(ctx, 1, servers.Input{Name: servers.Some("web-1"), Connection: servers.Some(servers.ConnectionLocal),
		Groups: servers.Some([]string{"mine"})})
	if err != nil {
		t.Fatal(err)
	}
	ff := f.follow(t, "inventories/lab.ini")
	if ff.ServerCount != 2 || len(ff.Skipped) != 1 || ff.Skipped[0].Name != "web-1" || ff.Skipped[0].Reason == "" {
		t.Errorf("followed file %+v", ff)
	}
	f.waitTested(t)
	if err := f.servers.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := f.servers.Get(ctx, 1, manual.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Origin != servers.OriginManual || got.InventorySourceID != nil || !slices.Equal(got.Groups, []string{"mine"}) ||
		got.Status != manual.Status {
		t.Errorf("the hand-added server is now %+v, was %+v", got, manual)
	}
	if hosts := ansible.hosts(t); slices.Contains(hosts, "web-1") {
		t.Errorf("tested %v: web-1 is not the file's", hosts)
	}
}

// Acceptance: stopping to follow a file removes its servers; a past run
// still shows them by name. A server in a running run stops it.
func TestUnfollowRemovesServers(t *testing.T) {
	needAnsible(t)
	f := newFixture(t, map[string]file{"inventories/lab.ini": {text: lab}})
	newStandIn(t)
	ctx := context.Background()
	ff := f.follow(t, "inventories/lab.ini")
	all := f.waitTested(t)
	run := func(status string, srv servers.Server) int64 {
		t.Helper()
		res, err := f.db.Exec(`INSERT INTO runs (repository_id, playbook, arguments_json, dry_run,
			tags_json, skip_tags_json, timeout_seconds, status, reason, message, notes_json, commit_hash,
			used_last_commit, ansible_version, started_by, started_at, finished_at, exit_code)
			VALUES (?, 'playbooks/ping.yml', '{}', 0, '[]', '[]', 1800, ?, NULL, '', '[]', 'abc', 0, '2.21.0',
			'admin', '2026-12-06T00:00:00Z', NULL, NULL)`, f.repo, status)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		if _, err := f.db.Exec(`INSERT INTO run_servers (run_id, position, server_id, server_name) VALUES (?, 0, ?, ?)`,
			id, srv.ID, srv.Name); err != nil {
			t.Fatal(err)
		}
		return id
	}
	past := run("succeeded", all["web-1"])
	running := run("running", all["db-1"])

	var busy *servers.BusyError
	if err := f.svc.Unfollow(ctx, 1, ff.ID); !errors.As(err, &busy) || busy.Name != "db-1" || busy.RunID != running {
		t.Fatalf("unfollow during a run: %v", err)
	}
	if n := len(f.serversByName(t)); n != 3 {
		t.Fatalf("%d servers after a refused unfollow", n)
	}
	if _, err := f.db.Exec(`UPDATE runs SET status = 'failed' WHERE id = ?`, running); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Unfollow(ctx, 1, ff.ID); err != nil {
		t.Fatal(err)
	}
	if n := len(f.serversByName(t)); n != 0 {
		t.Errorf("%d servers left", n)
	}
	if _, err := f.svc.Get(ctx, 1, ff.ID); !errors.Is(err, ErrSourceNotFound) {
		t.Errorf("get after unfollow: %v", err)
	}
	var name string
	if err := f.db.QueryRow(`SELECT server_name FROM run_servers WHERE run_id = ?`, past).Scan(&name); err != nil || name != "web-1" {
		t.Errorf("the past run shows %q, %v", name, err)
	}
	removed := 0
	for _, e := range f.events(t) {
		if e.action == "server.removed" {
			removed++
		}
	}
	if removed != 3 {
		t.Errorf("%d server.removed events, want 3", removed)
	}
	// The repository can go now.
	if err := f.repos.Delete(ctx, 1, f.repo); err != nil {
		t.Errorf("delete the repository: %v", err)
	}
}

// Acceptance: two syncs at the same moment leave each host once.
func TestSyncsAtTheSameMoment(t *testing.T) {
	needAnsible(t)
	f := newFixture(t, map[string]file{"inventories/lab.ini": {text: lab}})
	newStandIn(t)
	f.follow(t, "inventories/lab.ini")
	f.commit(t, map[string]string{"inventories/lab.ini": strings.Replace(lab, "web-2\n", "web-2\nweb-3\nweb-4\n", 1)})

	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Go(func() {
			if _, err := f.repos.Sync(context.Background(), f.repo); err != nil {
				errs[i] = err
				return
			}
			_, errs[i] = f.svc.AfterSync(context.Background(), f.repo)
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	var dups int
	if err := f.db.QueryRow(`SELECT COUNT(*) - COUNT(DISTINCT name) FROM servers WHERE project_id = 1`).Scan(&dups); err != nil || dups != 0 {
		t.Errorf("%d duplicate servers, %v", dups, err)
	}
	if got := f.serversByName(t); len(got) != 5 {
		t.Errorf("servers %v, want five", got)
	}
	var added int
	for _, e := range f.events(t) {
		if e.action == "server.added" {
			added++
		}
	}
	if added != 5 {
		t.Errorf("%d server.added events, want 5", added)
	}
}

// Changing the settings gives every server the new values and tests it
// again, at most four at a time.
func TestChangeSettingsRetestsFourAtATime(t *testing.T) {
	needAnsible(t)
	hosts := "[web]\n"
	for i := 1; i <= 9; i++ {
		hosts += fmt.Sprintf("web-%d\n", i)
	}
	f := newFixture(t, map[string]file{"inventories/many.ini": {text: hosts + "\n[all:vars]\nansible_connection=local\n"}})
	ansible := newStandIn(t)
	ctx := context.Background()
	ff := f.follow(t, "inventories/many.ini")
	f.waitTested(t)

	user, sudo := "deploy", false
	got, err := f.svc.Change(ctx, 1, ff.ID, FileChange{SSHUser: &user, UsesSudo: &sudo})
	if err != nil {
		t.Fatal(err)
	}
	if got.SSHUser != "deploy" {
		t.Errorf("followed file %+v", got)
	}
	all := f.serversByName(t)
	for name, s := range all {
		if s.SSHUser != "deploy" || s.Status != servers.ServerNotTested {
			t.Errorf("%s: %+v, want the new user and a new test", name, s)
		}
	}
	f.waitTested(t)
	if err := f.servers.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(ansible.calls(t)); n != 18 {
		t.Errorf("%d tests, want each of nine servers twice", n)
	}
	if most := ansible.mostAtOnce(t); most > servers.BackgroundTests || most < 2 {
		t.Errorf("at most %d tests ran at once, want between 2 and %d", most, servers.BackgroundTests)
	}

	bad := "-oProxyCommand=x"
	var fe *servers.FieldError
	if _, err := f.svc.Change(ctx, 1, ff.ID, FileChange{SSHUser: &bad}); !errors.As(err, &fe) || fe.Field != "ssh_user" {
		t.Errorf("a bad user: %v", err)
	}
	var events int
	if err := f.db.QueryRow(`SELECT COUNT(*) FROM audit_events WHERE action = 'inventory_source.updated'`).Scan(&events); err != nil || events != 1 {
		t.Errorf("%d inventory_source.updated events, %v", events, err)
	}
}

// Acceptance: no connection test is left running after shutdown.
func TestShutdownStopsTests(t *testing.T) {
	needAnsible(t)
	f := newFixture(t, map[string]file{"inventories/lab.ini": {text: lab}})
	ansible := newStandIn(t)
	ansible.hang(t)
	f.follow(t, "inventories/lab.ini")
	deadline := time.Now().Add(20 * time.Second)
	for len(ansible.children(t)) < 3 {
		if time.Now().After(deadline) {
			t.Fatalf("%d tests started", len(ansible.children(t)))
		}
		time.Sleep(50 * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := f.servers.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	// The children are the stand-in's own, killed with its group. Their
	// parent died with them, so the system collects them, a moment later
	// on Linux: until then the process id still answers.
	for _, pid := range ansible.children(t) {
		gone := time.Now().Add(5 * time.Second)
		for !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			if time.Now().After(gone) {
				syscall.Kill(pid, syscall.SIGKILL)
				t.Errorf("test child %d still running after shutdown", pid)
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	// Nothing is queued after shutdown.
	f.servers.TestLater(1, 1, 2, 3)
	time.Sleep(200 * time.Millisecond)
	if n := len(ansible.children(t)); n != 3 {
		t.Errorf("%d tests started, want none after shutdown", n)
	}
	for name, s := range f.serversByName(t) {
		if s.Status != servers.ServerNotTested {
			t.Errorf("%s: a stopped test was saved: %+v", name, s)
		}
	}
}
