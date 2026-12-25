package servers

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"mangest/internal/ansible/ansibletest"
)

// Acceptance: a server's status comes from the text SSH printed, as
// recorded from real Ansible with a stand-in ssh (see the recordings'
// README). The status is answered, read back and kept in the column lists
// filter on; the reason is the first failed check's message.
func TestLoginStatusFromRecordedText(t *testing.T) {
	ok := ansibletest.Recorded(t, "ping-ok")
	for _, c := range []struct {
		ping, other string
		local, sudo bool
		text        string // in the failed check's detail
		want        string
	}{
		{ping: "ping-timeout-linux", text: "Connection timed out", want: "unreachable"},
		{ping: "ping-timeout", text: "Operation timed out", want: "unreachable"},
		{ping: "ping-refused", text: "Connection refused", want: "unreachable"},
		{ping: "ping-noroute", text: "No route to host", want: "unreachable"},
		{ping: "ping-noname", text: "Could not resolve hostname", want: "unreachable"},
		{ping: "ping-denied-publickey", text: "Permission denied (publickey)", want: "login_failed"},
		{ping: "ping-denied", text: "Permission denied (publickey,password)", want: "login_failed"},
		{ping: "ping-toomany", text: "Too many authentication failures", want: "login_failed"},
		{ping: "ping-hostkey", text: "REMOTE HOST IDENTIFICATION HAS CHANGED", want: "failed"},
		{ping: "ping-nopython", local: true, text: "/nonexistent/python3", want: "failed"},
		{ping: "ping-ok", other: "id-sudo-password", sudo: true, text: "a password is required", want: "sudo_failed"},
		// Text mangest does not sort is failed, never unreachable.
		{ping: "ping-reset", text: "Connection reset by peer", want: "failed"},
	} {
		t.Run(c.ping+" "+c.other, func(t *testing.T) {
			other := ok
			if c.other != "" {
				other = ansibletest.Recorded(t, c.other)
			}
			ansibletest.FakeAnsible(t, ansibletest.Recorded(t, c.ping), other)
			svc, _, _ := newService(t)
			in := input("web-1", ConnectionSSH)
			if c.local {
				in = input("web-1", ConnectionLocal)
			}
			if c.sudo {
				in.UsesSudo = yes()
			}
			srv, err := createTested(t, svc, 1, in)
			if err != nil {
				t.Fatal(err)
			}
			first, found := firstFailed(srv.Test)
			if !found || !strings.Contains(first.Detail, c.text) {
				t.Fatalf("first failed check %+v: want %q in its detail", first, c.text)
			}
			if srv.Status != c.want || srv.StatusReason != first.Message || srv.StatusReason == "" {
				t.Errorf("status %q, reason %q: want %q and %q", srv.Status, srv.StatusReason, c.want, first.Message)
			}
			again, err := svc.Get(context.Background(), 1, srv.ID)
			if err != nil {
				t.Fatal(err)
			}
			if again.Status != srv.Status || again.StatusReason != srv.StatusReason {
				t.Errorf("read back %q, %q: want %q, %q", again.Status, again.StatusReason, srv.Status, srv.StatusReason)
			}
			if col := readColumns(t, svc.db, srv.ID).status; col != c.want {
				t.Errorf("status column %q, want %q", col, c.want)
			}
		})
	}
}

// What SSH says, sorted. The texts no recording holds come from OpenSSH's
// sources and the contract's table.
func TestLoginStatusSortsSSHText(t *testing.T) {
	for _, c := range []struct{ text, want string }{
		{"ssh: connect to host a port 22: Network is unreachable", "unreachable"},
		{"ssh: Could not resolve hostname a: nodename nor servname provided, or not known", "unreachable"},
		{"deploy@a: Permission denied (publickey,keyboard-interactive).", "login_failed"},
		{"Authentication failed.", "login_failed"},
		{"Received disconnect from a port 22:2: Too many authentication failures", "login_failed"},
		{"No ED25519 host key is known for a and you have requested strict checking.\nHost key verification failed.", "failed"},
		// A login that worked and then could not make Ansible's folder is not
		// a refused login, though it says "Permission denied".
		{"Failed to create temporary directory. mkdir: cannot create directory '/x': Permission denied", "failed"},
		{"kex_exchange_identification: Connection closed by remote host", "failed"},
		{"Connection to a closed by remote host.", "failed"},
		{"", "failed"},
		{"something mangest has never seen", "failed"},
	} {
		if got := loginStatus(c.text); got != c.want {
			t.Errorf("%q: %q, want %q", c.text, got, c.want)
		}
	}
}

// A server is not_tested until its first test finishes. Only a server
// mangest has not tested yet, such as one a followed file lists, is in that
// state, so the test puts one in the table by hand.
func TestNotTestedUntilTheFirstTestFinishes(t *testing.T) {
	svc, _, _ := newService(t)
	ctx := context.Background()
	res, err := svc.db.Exec(`INSERT INTO servers (project_id, environment_id, name, connection, test_json, created_at)
		VALUES (1, 1, 'fresh', 'local', '{}', '2026-12-06T02:15:04Z')`)
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	srv, err := svc.Get(ctx, 1, id)
	if err != nil {
		t.Fatal(err)
	}
	if srv.Status != "not_tested" || srv.StatusReason != "" || srv.Test.Status != "" {
		t.Errorf("before a test: status %q, reason %q, test %+v", srv.Status, srv.StatusReason, srv.Test)
	}
	if list := listNames(t, svc, Filter{Status: ServerNotTested}); !slices.Equal(list, []string{"fresh"}) {
		t.Errorf("not_tested lists %q", list)
	}

	// A test cut short records nothing, so the server is still not_tested.
	ansibletest.FakeAnsible(t, ansibletest.Reply{Hang: true}, ansibletest.Reply{Exit: 99})
	stop, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if _, err := svc.Retest(stop, 1, id); err == nil {
		t.Fatal("a stopped test answered no error")
	}
	if srv, err := svc.Get(ctx, 1, id); err != nil || srv.Status != "not_tested" {
		t.Errorf("after a stopped test: %q, %v", srv.Status, err)
	}

	ansibletest.FakeAnsible(t, recordedFor(t, "ping-ok", "fresh"), ansibletest.Reply{Exit: 99})
	if srv, err = svc.Retest(ctx, 1, id); err != nil {
		t.Fatal(err)
	}
	if srv.Status != "ready" || srv.StatusReason != "" {
		t.Errorf("after a test: status %q, reason %q", srv.Status, srv.StatusReason)
	}
	if list := listNames(t, svc, Filter{Status: ServerNotTested}); len(list) != 0 {
		t.Errorf("not_tested still lists %q", list)
	}
}

func listNames(t *testing.T, svc *Service, f Filter) []string {
	t.Helper()
	list, err := svc.List(context.Background(), 1, f)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, s := range list {
		names = append(names, s.Name)
	}
	return names
}

// recordedFor is a recording answering for a server named name instead of
// the recordings' own host.
func recordedFor(t *testing.T, recording, name string) ansibletest.Reply {
	t.Helper()
	r := ansibletest.Recorded(t, recording)
	r.Stdout = strings.ReplaceAll(r.Stdout, `"`+ansibletest.RecordedHost+`": {`, `"`+name+`": {`)
	return r
}

// addEnvironments gives project 1 a second environment, 2, "production",
// and makes project 2 with its own environment, 3.
func addEnvironments(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, q := range []string{
		`INSERT INTO environments (id, project_id, name, protected, position) VALUES (2, 1, 'production', 1, 1)`,
		`INSERT INTO projects (id, slug, name, created_by, created_at) VALUES (2, 'two', 'Two', 1, '2026-12-06T02:15:04Z')`,
		`INSERT INTO environments (id, project_id, name) VALUES (3, 2, 'default')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
}

// Every filter of the list matches on its own, and filters together match
// only servers that match each.
func TestListFilters(t *testing.T) {
	svc, _, _ := newService(t)
	addEnvironments(t, svc.db)
	add := func(name, ping string, env int64, groups ...string) {
		t.Helper()
		ansibletest.FakeAnsible(t, recordedFor(t, ping, name), ansibletest.Reply{Exit: 99})
		in := input(name, ConnectionSSH)
		in.Groups = Some(groups)
		if env != 0 {
			in.EnvironmentID = Some(env)
		}
		if _, err := createTested(t, svc, 1, in); err != nil {
			t.Fatal(err)
		}
	}
	add("web-1", "ping-ok", 0, "web")
	add("web-2", "ping-refused", 0, "web", "edge")
	add("db-1", "ping-ok", 2, "db")
	add("web-3", "ping-ok", 2, "web")
	if _, err := svc.db.Exec(`INSERT INTO servers (project_id, environment_id, name, connection, test_json, created_at)
		VALUES (2, 3, 'web-1', 'local', '{"status": "passed", "checks": []}', '2026-12-06T02:15:04Z')`); err != nil {
		t.Fatal(err)
	}
	no, yes := false, true
	for _, c := range []struct {
		f    Filter
		want []string
	}{
		{Filter{}, []string{"web-1", "web-2", "db-1", "web-3"}},
		{Filter{Status: ServerReady, Group: "web"}, []string{"web-1", "web-3"}},
		{Filter{Status: ServerReady}, []string{"web-1", "db-1", "web-3"}},
		{Filter{Group: "web"}, []string{"web-1", "web-2", "web-3"}},
		{Filter{Group: "edge"}, []string{"web-2"}},
		{Filter{Status: ServerUnreachable, Group: "db"}, []string{}},
		{Filter{EnvironmentID: 2}, []string{"db-1", "web-3"}},
		{Filter{EnvironmentID: 2, Group: "web", Status: ServerReady}, []string{"web-3"}},
		{Filter{EnvironmentID: 3}, []string{}},
		{Filter{Origin: OriginManual}, []string{"web-1", "web-2", "db-1", "web-3"}},
		{Filter{Origin: OriginInventory}, []string{}},
		{Filter{InInventory: &yes}, []string{"web-1", "web-2", "db-1", "web-3"}},
		{Filter{InInventory: &no}, []string{}},
	} {
		if got := listNames(t, svc, c.f); !slices.Equal(got, c.want) {
			t.Errorf("%+v: %q, want %q", c.f, got, c.want)
		}
	}
}

// A server is put in the environment it names, or the project's first by
// position. An environment of another project is not found, and is
// refused before the test runs.
func TestCreateInAnEnvironment(t *testing.T) {
	svc, _, _ := newService(t)
	ctx := context.Background()
	addEnvironments(t, svc.db)
	// Project 1's production comes first by position from now on.
	if _, err := svc.db.Exec(`UPDATE environments SET position = -1 WHERE id = 2`); err != nil {
		t.Fatal(err)
	}
	ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), ansibletest.Reply{Exit: 99})
	first, err := svc.Create(ctx, 1, input("first", ConnectionLocal))
	if err != nil {
		t.Fatal(err)
	}
	if first.Environment != (Environment{ID: 2, Name: "production", Protected: true}) {
		t.Errorf("left out: environment %+v, want production", first.Environment)
	}
	in := input("named", ConnectionLocal)
	in.EnvironmentID = Some(int64(1))
	named, err := svc.Create(ctx, 1, in)
	if err != nil {
		t.Fatal(err)
	}
	if named.Environment != (Environment{ID: 1, Name: "default"}) || readColumns(t, svc.db, named.ID).environment != 1 {
		t.Errorf("named 1: environment %+v", named.Environment)
	}

	fake := ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), ansibletest.Reply{Exit: 99})
	in = input("elsewhere", ConnectionLocal)
	in.EnvironmentID = Some(int64(3))
	if _, err := svc.Create(ctx, 1, in); !errors.Is(err, ErrEnvironmentNotFound) {
		t.Errorf("project 2's environment: %v, want ErrEnvironmentNotFound", err)
	}
	if calls := fake.Calls(t); len(calls) != 0 {
		t.Errorf("ansible ran %d times for a server that was refused", len(calls))
	}
	for _, bad := range []Optional[int64]{Some(int64(0)), Some(int64(-1)), null[int64]()} {
		in.EnvironmentID = bad
		var fe *FieldError
		if _, err := svc.Create(ctx, 1, in); !errors.As(err, &fe) || fe.Field != "environment_id" {
			t.Errorf("environment_id %+v: %v, want a FieldError for environment_id", bad, err)
		}
	}
}

// PATCH moves a server to another environment of its project, with the
// event server.updated. An environment of another project is not found and
// changes nothing; a server from a followed file is refused.
func TestUpdateEnvironment(t *testing.T) {
	svc, clk, _ := newService(t)
	ctx := context.Background()
	addEnvironments(t, svc.db)
	ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-refused"), ansibletest.Reply{Exit: 99})
	srv, err := createTested(t, svc, 1, input("web-1", ConnectionSSH))
	if err != nil {
		t.Fatal(err)
	}
	clk.Add(time.Minute)
	two := int64(2)
	moved, err := svc.Update(ctx, 1, srv.ID, Change{EnvironmentID: &two})
	if err != nil {
		t.Fatal(err)
	}
	if moved.Environment != (Environment{ID: 2, Name: "production", Protected: true}) || moved.Status != "unreachable" ||
		moved.StatusReason != srv.StatusReason || !moved.Test.TestedAt.Equal(srv.Test.TestedAt) {
		t.Errorf("moved %+v", moved)
	}
	if got, err := svc.Get(ctx, 1, srv.ID); err != nil || got.Environment.ID != 2 {
		t.Errorf("read back environment %+v, %v", got.Environment, err)
	}
	if got := events(t, svc.db); !slices.Equal(got, []string{
		`server.added {}`,
		`server.host_key_trusted {"address":["","192.0.2.10"],"host_key_fingerprint":["","` + fingerprint(keyED) + `"],"host_key_type":["","ssh-ed25519"],"ssh_port":[0,22]}`,
		`server.updated {"environment_id":[1,2]}`,
	}) {
		t.Errorf("events %q", got)
	}

	// The same environment again, and an empty change, change nothing.
	for _, ch := range []Change{{EnvironmentID: &two}, {}} {
		if got, err := svc.Update(ctx, 1, srv.ID, ch); err != nil || got.Environment.ID != 2 {
			t.Errorf("%+v: %+v, %v", ch, got.Environment, err)
		}
	}
	if got := events(t, svc.db); len(got) != 3 {
		t.Errorf("a change that changed nothing was recorded: %q", got)
	}

	three, zero := int64(3), int64(0)
	if _, err := svc.Update(ctx, 1, srv.ID, Change{EnvironmentID: &three}); !errors.Is(err, ErrEnvironmentNotFound) {
		t.Errorf("project 2's environment: %v, want ErrEnvironmentNotFound", err)
	}
	var fe *FieldError
	if _, err := svc.Update(ctx, 1, srv.ID, Change{EnvironmentID: &zero}); !errors.As(err, &fe) || fe.Field != "environment_id" {
		t.Errorf("environment 0: %v", err)
	}
	if got := readColumns(t, svc.db, srv.ID).environment; got != 2 {
		t.Errorf("a refused change moved the server to %d", got)
	}
	if _, err := svc.Update(ctx, 2, srv.ID, Change{EnvironmentID: &three}); !errors.Is(err, ErrNotFound) {
		t.Errorf("under project 2: %v, want ErrNotFound", err)
	}
	if _, err := svc.Update(ctx, 1, 999, Change{EnvironmentID: &two}); !errors.Is(err, ErrNotFound) {
		t.Errorf("no such server: %v, want ErrNotFound", err)
	}

	for _, q := range []string{
		`INSERT INTO repositories (id, project_id, name, url, branch, commit_hash, synced_at, created_by, created_at)
			VALUES (1, 1, 'ops', '/r', 'main', 'abc', '2026-12-06T02:15:04Z', 1, '2026-12-06T02:15:04Z')`,
		`INSERT INTO inventory_sources (id, project_id, repository_id, path, environment_id, created_by, created_at)
			VALUES (1, 1, 1, 'hosts.ini', 1, 1, '2026-12-06T02:15:04Z')`,
		`INSERT INTO servers (id, project_id, environment_id, name, origin, inventory_source_id, connection, test_json, created_at)
			VALUES (50, 1, 1, 'from-file', 'inventory', 1, 'local', '{}', '2026-12-06T02:15:04Z')`,
	} {
		if _, err := svc.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.Update(ctx, 1, 50, Change{EnvironmentID: &two}); !errors.Is(err, ErrFromInventory) {
		t.Errorf("a server from a file: %v, want ErrFromInventory", err)
	}
	if got := readColumns(t, svc.db, 50).environment; got != 1 {
		t.Errorf("a server from a file moved to %d", got)
	}
}

// A data folder from slice 1 holds tests that migration 0010 sorted only by
// the check that failed: it wrote every failed login as unreachable, and a
// failed test with no failed check as not_tested. A Service sorts them by
// their own text when it starts, so reads and the status filter follow the
// contract's table without a new test. The refused connection is the
// control, which 0010 already had right.
func TestMigratedStatusesFollowTheText(t *testing.T) {
	svc, clk, dir := newService(t)
	ctx := context.Background()
	cases := []struct{ name, ping, want string }{
		{"refused", "ping-refused", ServerUnreachable},
		{"denied", "ping-denied-publickey", ServerLoginFailed},
		{"reset", "ping-reset", ServerFailed},
		{"hostkey", "ping-hostkey", ServerFailed},
	}
	want := map[int64]string{}
	reasons := map[int64]string{}
	for _, c := range cases {
		ansibletest.FakeAnsible(t, recordedFor(t, c.ping, c.name), ansibletest.Reply{Exit: 99})
		srv, err := createTested(t, svc, 1, input(c.name, ConnectionSSH))
		if err != nil {
			t.Fatal(err)
		}
		want[srv.ID], reasons[srv.ID] = c.want, srv.StatusReason
	}
	for _, q := range []string{
		// What 0010 wrote for each failed login.
		`UPDATE servers SET status = 'unreachable'`,
		// A failed test without a failed check, which 0010 wrote as
		// not_tested, and a server never tested.
		`INSERT INTO servers (id, project_id, environment_id, name, connection, status, tested_at, test_json, created_at)
			VALUES (20, 1, 1, 'odd', 'local', 'not_tested', '2026-12-06T02:15:04Z',
			'{"status": "failed", "tested_at": "2026-12-06T02:15:04Z", "checks": [{"name": "login", "status": "passed"}]}',
			'2026-12-06T02:15:04Z')`,
		`INSERT INTO servers (id, project_id, environment_id, name, connection, test_json, created_at)
			VALUES (21, 1, 1, 'fresh', 'local', '{}', '2026-12-06T02:15:04Z')`,
	} {
		if _, err := svc.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	want[20], want[21] = ServerFailed, ServerNotTested
	if got := listNames(t, svc, Filter{Status: ServerUnreachable}); len(got) != 4 {
		t.Fatalf("the set-up did not record what 0010 writes: unreachable lists %q", got)
	}
	before := events(t, svc.db)

	started, err := New(svc.db, Config{KnownHostsFile: filepath.Join(dir, "known_hosts"), Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	for id, status := range want {
		srv, err := started.Get(ctx, 1, id)
		if err != nil {
			t.Fatal(err)
		}
		if srv.Status != status || srv.StatusReason != reasons[id] {
			t.Errorf("%s: status %q, reason %q; want %q, %q", srv.Name, srv.Status, srv.StatusReason, status, reasons[id])
		}
		if col := readColumns(t, svc.db, id).status; col != status {
			t.Errorf("%s: status column %q, want %q", srv.Name, col, status)
		}
	}
	for status, names := range map[string][]string{
		ServerUnreachable: {"refused"},
		ServerLoginFailed: {"denied"},
		ServerFailed:      {"reset", "hostkey", "odd"},
		ServerNotTested:   {"fresh"},
		ServerReady:       {},
	} {
		if got := listNames(t, started, Filter{Status: status}); !slices.Equal(got, names) {
			t.Errorf("status=%s lists %q, want %q", status, got, names)
		}
	}
	if got := events(t, svc.db); !slices.Equal(got, before) {
		t.Errorf("sorting the statuses recorded events: %q", got)
	}
}

// A retest answers the server as it is once its test is saved. A PATCH
// that lands while the test runs moves the server, and the answer says so,
// the environment's protected flag included.
func TestRetestAnswersTheServerAsSaved(t *testing.T) {
	svc, _, _ := newService(t)
	ctx := context.Background()
	addEnvironments(t, svc.db)
	ansibletest.FakeAnsible(t, recordedFor(t, "ping-refused", "web-1"), ansibletest.Reply{Exit: 99})
	srv, err := createTested(t, svc, 1, input("web-1", ConnectionSSH))
	if err != nil {
		t.Fatal(err)
	}
	if srv.Environment.ID != 1 || srv.Status != ServerUnreachable {
		t.Fatalf("created in %+v, %q", srv.Environment, srv.Status)
	}

	held := holdAnsible(t, recordedFor(t, "ping-ok", "web-1"))
	type result struct {
		srv Server
		err error
	}
	done, finished := make(chan result, 1), make(chan struct{})
	go func() {
		defer close(finished)
		s, err := svc.Retest(ctx, 1, srv.ID)
		done <- result{s, err}
	}()
	// However the test ends, the stand-in is let go and the retest is over
	// before the database closes.
	t.Cleanup(func() {
		held.release(t)
		<-finished
	})
	held.waitStarted(t)
	two := int64(2)
	if _, err := svc.Update(ctx, 1, srv.ID, Change{EnvironmentID: &two}); err != nil {
		t.Fatal(err)
	}
	held.release(t)
	var r result
	select {
	case r = <-done:
	case <-time.After(time.Minute):
		t.Fatal("the retest did not end")
	}
	if r.err != nil {
		t.Fatal(r.err)
	}
	if r.srv.Environment != (Environment{ID: 2, Name: "production", Protected: true}) ||
		r.srv.Status != ServerReady || r.srv.StatusReason != "" {
		t.Errorf("retest answered environment %+v, status %q, reason %q", r.srv.Environment, r.srv.Status, r.srv.StatusReason)
	}
	got, err := svc.Get(ctx, 1, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r.srv, got) {
		t.Errorf("retest answered\n%+v\nbut the server reads back\n%+v", r.srv, got)
	}
}

// heldAnsible is a stand-in ansible that answers only once the test lets
// it go.
type heldAnsible struct{ dir string }

// holdAnsible puts a heldAnsible first on PATH until the test ends. Every
// call notes that it started, waits for release, at most 30 seconds, and
// then prints reply.
func holdAnsible(t *testing.T, reply ansibletest.Reply) heldAnsible {
	t.Helper()
	h := heldAnsible{dir: t.TempDir()}
	if err := os.WriteFile(filepath.Join(h.dir, "stdout"), []byte(reply.Stdout), 0o600); err != nil {
		t.Fatal(err)
	}
	q := ansibletest.Quote
	script := "#!/bin/sh\n" +
		`[ "$1" = --warm-up ] && exit 0` + "\n" +
		": > " + q(filepath.Join(h.dir, "started")) + "\n" +
		"i=0\n" +
		"while [ ! -f " + q(filepath.Join(h.dir, "release")) + ` ] && [ "$i" -lt 600 ]; do sleep 0.05; i=$((i+1)); done` + "\n" +
		"cat " + q(filepath.Join(h.dir, "stdout")) + "\n" +
		"exit " + strconv.Itoa(reply.Exit) + "\n"
	bin := ansibletest.StandIn(t, "ansible", script)
	// macOS checks a new program the first time it runs; pay that now.
	if out, err := exec.Command(filepath.Join(bin, "ansible"), "--warm-up").CombinedOutput(); err != nil {
		t.Fatalf("start the stand-in ansible: %v\n%s", err, out)
	}
	return h
}

func (h heldAnsible) waitStarted(t *testing.T) {
	t.Helper()
	for range 400 {
		if _, err := os.Stat(filepath.Join(h.dir, "started")); err == nil {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("ansible was not started")
}

func (h heldAnsible) release(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(h.dir, "release"), nil, 0o600); err != nil {
		t.Error(err)
	}
}

// events lists project 1's events, oldest first, as "action changes".
func events(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT action, changes_json FROM audit_events WHERE project_id = 1 ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var action, changes string
		if err := rows.Scan(&action, &changes); err != nil {
			t.Fatal(err)
		}
		out = append(out, action+" "+changes)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
