package servers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"mangest/internal/ansible/ansibletest"
	"mangest/internal/store"
)

// clock is a time a test moves by hand.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newService(t *testing.T) (*Service, *clock, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	clk := &clock{t: time.Date(2026, 12, 6, 2, 15, 4, 500, time.FixedZone("WIB", 7*3600))}
	svc, err := New(st.DB(), Config{KnownHostsFile: filepath.Join(dir, "known_hosts"), Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	return svc, clk, dir
}

func input(name, connection string) Input {
	in := sshInput()
	if connection == ConnectionLocal {
		in = localInput()
	}
	in.Name = str(name)
	return in
}

func TestNewNeedsAnAbsoluteKnownHostsPath(t *testing.T) {
	if _, err := New(nil, Config{KnownHostsFile: "data/known_hosts"}); err == nil {
		t.Fatal("New accepted a relative known-hosts path")
	}
}

func TestCreateGetListDelete(t *testing.T) {
	ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), ansibletest.Recorded(t, "id-root"))
	svc, clk, _ := newService(t)
	ctx := context.Background()

	in := input(ansibletest.RecordedHost, ConnectionSSH)
	in.Groups = Some([]string{"web"})
	in.UsesSudo = yes()
	in.SSHPort = num(2222)
	web, err := createTested(t, svc, 1, in)
	if err != nil {
		t.Fatal(err)
	}
	if web.ID != 1 || web.Test.Status != StatusPassed || len(web.Test.Checks) != 3 {
		t.Fatalf("created %+v", web)
	}
	if want := time.Date(2026, 12, 5, 19, 15, 4, 0, time.UTC); !web.CreatedAt.Equal(want) || web.CreatedAt.Location() != time.UTC {
		t.Errorf("created_at %v, want %v", web.CreatedAt, want)
	}

	got, err := svc.Get(ctx, 1, web.ID)
	if err != nil {
		t.Fatal(err)
	}
	if a, b := mustJSON(t, got), mustJSON(t, web); a != b {
		t.Errorf("Get returned\n%s\nCreate returned\n%s", a, b)
	}

	ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), ansibletest.Reply{})
	local, err := svc.Create(ctx, 1, input("this-machine", ConnectionLocal))
	if err != nil {
		t.Fatal(err)
	}
	list, err := svc.List(ctx, 1, Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].ID != web.ID || list[1].ID != local.ID {
		t.Fatalf("list %+v", list)
	}
	if string(mustJSON(t, list[1].Groups)) != "[]" {
		t.Errorf("groups of a server without groups: %s", mustJSON(t, list[1].Groups))
	}

	clk.Add(time.Minute)
	ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), ansibletest.Recorded(t, "id-sudo-password"))
	retested, err := svc.Retest(ctx, 1, web.ID)
	if err != nil {
		t.Fatal(err)
	}
	if retested.Test.Status != StatusFailed || !retested.Test.TestedAt.After(web.Test.TestedAt) {
		t.Errorf("retest %+v", retested.Test)
	}
	if got, _ := svc.Get(ctx, 1, web.ID); got.Test.Status != StatusFailed || !got.CreatedAt.Equal(web.CreatedAt) {
		t.Errorf("after the retest the record has %+v", got)
	}

	if err := svc.Delete(ctx, 1, web.ID); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"Get":    func() error { _, err := svc.Get(ctx, 1, web.ID); return err }(),
		"Retest": func() error { _, err := svc.Retest(ctx, 1, web.ID); return err }(),
		"Delete": svc.Delete(ctx, 1, web.ID),
	} {
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("%s after delete: %v, want ErrNotFound", name, err)
		}
	}

	// A deleted server's id is not given to a new one.
	again, err := svc.Create(ctx, 1, input(ansibletest.RecordedHost, ConnectionLocal))
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != 3 {
		t.Errorf("new server got id %d, want 3", again.ID)
	}
}

func TestEmptyList(t *testing.T) {
	svc, _, _ := newService(t)
	list, err := svc.List(context.Background(), 1, Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if list == nil || len(list) != 0 {
		t.Errorf("list %#v, want an empty list", list)
	}
}

func TestFailedTestStillCreates(t *testing.T) {
	ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-refused"), ansibletest.Reply{})
	svc, _, _ := newService(t)
	srv, err := createTested(t, svc, 1, input(ansibletest.RecordedHost, ConnectionSSH))
	if err != nil {
		t.Fatal(err)
	}
	if srv.ID == 0 || srv.Test.Status != StatusFailed {
		t.Fatalf("created %+v", srv)
	}
	if _, err := svc.Get(context.Background(), 1, srv.ID); err != nil {
		t.Fatal(err)
	}
}

func TestNameTaken(t *testing.T) {
	fake := ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), ansibletest.Reply{})
	svc, _, _ := newService(t)
	ctx := context.Background()
	if _, err := svc.Create(ctx, 1, input("web-1", ConnectionLocal)); err != nil {
		t.Fatal(err)
	}
	_, err := svc.Create(ctx, 1, input("web-1", ConnectionSSH))
	if !errors.Is(err, ErrNameTaken) {
		t.Fatalf("err %v, want ErrNameTaken", err)
	}
	if n := len(fake.Calls(t)); n != 1 {
		t.Errorf("ansible ran %d times, want once: a taken name is refused before testing", n)
	}
}

// Two servers with one name added at the same time: the database refuses
// the second.
func TestNameTakenWhileTesting(t *testing.T) {
	ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), ansibletest.Reply{})
	svc, _, _ := newService(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Go(func() { _, errs[i] = svc.Create(ctx, 1, input("web-1", ConnectionLocal)) })
	}
	wg.Wait()
	created := 0
	for _, err := range errs {
		switch {
		case err == nil:
			created++
		case !errors.Is(err, ErrNameTaken):
			t.Errorf("unexpected error %v", err)
		}
	}
	if created != 1 {
		t.Errorf("%d servers created with one name", created)
	}
}

func TestStoppedCreateRecordsNothing(t *testing.T) {
	ansibletest.FakeAnsible(t, ansibletest.Reply{Hang: true}, ansibletest.Reply{})
	svc, _, _ := newService(t)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := svc.Create(ctx, 1, input("web-1", ConnectionLocal)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err %v, want the context's deadline", err)
	}
	list, err := svc.List(context.Background(), 1, Filter{})
	if err != nil || len(list) != 0 {
		t.Errorf("after a stopped create the list is %+v, %v", list, err)
	}
}

func TestInvalidInputIsNotTested(t *testing.T) {
	fake := ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), ansibletest.Reply{})
	svc, _, _ := newService(t)
	in := input("web-1", ConnectionSSH)
	in.SSHPort = num(0)
	_, err := svc.Create(context.Background(), 1, in)
	var fe *FieldError
	if !errors.As(err, &fe) || fe.Field != "ssh_port" {
		t.Fatalf("err %v, want a FieldError for ssh_port", err)
	}
	if calls := fake.Calls(t); len(calls) != 0 {
		t.Errorf("ansible ran for an invalid server: %q", calls)
	}
}

// The key file's path is kept, never its contents.
func TestKeyContentsAreNeverStored(t *testing.T) {
	ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-denied"), ansibletest.Reply{})
	svc, _, dir := newService(t)
	marker := "MANGEST-TEST-KEY-CONTENTS-7f3a"
	key := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(key, []byte("-----BEGIN OPENSSH PRIVATE KEY-----\n"+marker+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	in := input(ansibletest.RecordedHost, ConnectionSSH)
	in.SSHKeyPath = str(key)
	srv, err := svc.Create(context.Background(), 1, in)
	if err != nil {
		t.Fatal(err)
	}
	if srv.SSHKeyPath != key {
		t.Errorf("ssh_key_path %q, want %q", srv.SSHKeyPath, key)
	}
	if bytes.Contains([]byte(mustJSON(t, srv)), []byte(marker)) {
		t.Error("the server object holds the key's contents")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte(marker)) {
			t.Errorf("%s holds the key's contents", e.Name())
		}
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestUpdateFields(t *testing.T) {
	ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), ansibletest.Recorded(t, "id-root"))
	svc, _, _ := newService(t)
	ctx := context.Background()

	in := input("web-1", ConnectionSSH)
	in.UsesSudo = yes()
	srv, err := svc.Create(ctx, 1, in)
	if err != nil {
		t.Fatal(err)
	}
	// Add a second environment in project 1.
	res, err := svc.db.ExecContext(ctx, `INSERT INTO environments (project_id, name, protected, position) VALUES (1, 'prod', 1, 2)`)
	if err != nil {
		t.Fatal(err)
	}
	prodID, _ := res.LastInsertId()

	newName := "web-1b"
	srv, err = svc.Update(ctx, 1, srv.ID, Change{Name: &newName})
	if err != nil || srv.Name != newName {
		t.Fatalf("update name: srv=%+v err=%v", srv, err)
	}

	newAddr := "192.0.2.55"
	srv, err = svc.Update(ctx, 1, srv.ID, Change{Address: &newAddr})
	if err != nil || srv.Address != newAddr {
		t.Fatalf("update address: srv=%+v err=%v", srv, err)
	}

	newUser := "ops"
	srv, err = svc.Update(ctx, 1, srv.ID, Change{SSHUser: &newUser})
	if err != nil || srv.SSHUser != newUser {
		t.Fatalf("update ssh_user: srv=%+v err=%v", srv, err)
	}

	newPort := 2222
	srv, err = svc.Update(ctx, 1, srv.ID, Change{SSHPort: &newPort})
	if err != nil || srv.SSHPort != newPort {
		t.Fatalf("update ssh_port: srv=%+v err=%v", srv, err)
	}

	newKey := "/tmp/other_ed25519"
	srv, err = svc.Update(ctx, 1, srv.ID, Change{SSHKeyPath: &newKey})
	if err != nil || srv.SSHKeyPath != newKey {
		t.Fatalf("update ssh_key_path: srv=%+v err=%v", srv, err)
	}

	newGroups := []string{"zeta", "alpha", "zeta"}
	srv, err = svc.Update(ctx, 1, srv.ID, Change{Groups: &newGroups})
	if err != nil || !slices.Equal(srv.Groups, []string{"alpha", "zeta"}) {
		t.Fatalf("update groups: srv=%+v err=%v", srv, err)
	}

	noSudo := false
	srv, err = svc.Update(ctx, 1, srv.ID, Change{UsesSudo: &noSudo})
	if err != nil || srv.UsesSudo {
		t.Fatalf("update uses_sudo: srv=%+v err=%v", srv, err)
	}

	srv, err = svc.Update(ctx, 1, srv.ID, Change{EnvironmentID: &prodID})
	if err != nil || srv.Environment.ID != prodID || srv.Environment.Name != "prod" {
		t.Fatalf("update environment_id: srv=%+v err=%v", srv, err)
	}

	got, err := svc.Get(ctx, 1, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != newName || got.Address != newAddr || got.SSHUser != newUser || got.SSHPort != newPort ||
		got.SSHKeyPath != newKey || !slices.Equal(got.Groups, []string{"alpha", "zeta"}) || got.UsesSudo || got.Environment.ID != prodID {
		t.Fatalf("readback mismatch: %+v", got)
	}
}

func TestUpdateResetsStatus(t *testing.T) {
	ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), ansibletest.Recorded(t, "id-root"))
	dir := t.TempDir()
	st, err := store.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	svc, err := New(st.DB(), Config{KnownHostsFile: filepath.Join(dir, "known_hosts")})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	in := input(ansibletest.RecordedHost, ConnectionSSH)
	in.UsesSudo = yes()
	srv, err := createTested(t, svc, 1, in)
	if err != nil || srv.Status != ServerReady {
		t.Fatalf("create: srv=%+v err=%v", srv, err)
	}

	// Name / group change preserves ready status and test details.
	renamed := "web-renamed"
	groups := []string{"app"}
	srv, err = svc.Update(ctx, 1, srv.ID, Change{Name: &renamed, Groups: &groups})
	if err != nil || srv.Status != ServerReady || srv.Test.Status != StatusPassed {
		t.Fatalf("non-connection change reset status: %+v, err=%v", srv, err)
	}

	// Disabling sudo preserves ready status.
	no := false
	srv, err = svc.Update(ctx, 1, srv.ID, Change{UsesSudo: &no})
	if err != nil || srv.Status != ServerReady {
		t.Fatalf("disabling sudo reset status: %+v, err=%v", srv, err)
	}

	// Enabling sudo (false -> true) resets status to not_tested.
	yesVal := true
	srv, err = svc.Update(ctx, 1, srv.ID, Change{UsesSudo: &yesVal})
	if err != nil || srv.Status != ServerNotTested || !srv.Test.TestedAt.IsZero() {
		t.Fatalf("enabling sudo did not reset status: %+v, err=%v", srv, err)
	}

	// Re-test to get back to ready, then verify address change resets status and survives servers.New reopen.
	back := ansibletest.RecordedHost
	srv, err = svc.Update(ctx, 1, srv.ID, Change{Name: &back})
	if err != nil {
		t.Fatal(err)
	}
	ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), ansibletest.Recorded(t, "id-root"))
	srv, err = svc.Retest(ctx, 1, srv.ID)
	if err != nil || srv.Status != ServerReady {
		t.Fatalf("retest: %+v, err=%v", srv, err)
	}
	addr2 := "192.0.2.88"
	srv, err = svc.Update(ctx, 1, srv.ID, Change{Address: &addr2})
	if err != nil || srv.Status != ServerNotTested || !srv.Test.TestedAt.IsZero() || len(srv.Test.Checks) != 0 {
		t.Fatalf("address change did not reset status: %+v, err=%v", srv, err)
	}

	reopened, err := New(st.DB(), Config{KnownHostsFile: filepath.Join(dir, "known_hosts")})
	if err != nil {
		t.Fatal(err)
	}
	got, err := reopened.Get(ctx, 1, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != ServerNotTested || !got.Test.TestedAt.IsZero() || got.StatusReason != "" {
		t.Fatalf("reopen changed status back from not_tested: %+v", got)
	}
}
