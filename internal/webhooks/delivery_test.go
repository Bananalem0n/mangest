package webhooks

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mangest/internal/credentials"
	"mangest/internal/secrets"
	"mangest/internal/store"
)

// The tests here reach only loopback test servers. A name such as
// hooks.example.test is made to resolve to 127.0.0.1 through Config.LookupIP,
// so no lookup leaves this machine either.

const marker = "zz-secret-marker-41f7"

type rig struct {
	db    *sql.DB
	creds *credentials.Service
}

func newRig(t *testing.T) rig {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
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
	r := rig{db: st.DB(), creds: creds}
	const ts = "2026-12-10T03:00:00Z"
	for _, q := range []string{
		`INSERT INTO servers (id, project_id, environment_id, name, connection, test_json, created_at) VALUES (1, 1, 1, 'web-1', 'local', 'null', '` + ts + `')`,
		`INSERT INTO repositories (id, project_id, name, url, branch, commit_hash, synced_at, created_by, created_at) VALUES (1, 1, 'ops', '/tmp/ops', 'main', 'abc', '` + ts + `', 1, '` + ts + `')`,
	} {
		if _, err := r.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

// run records a finished run with a message, a task name and a server, none
// of which may reach a webhook (D4).
func (r rig) run(t *testing.T, id int64, status string) {
	t.Helper()
	const ts = "2026-12-10T03:00:00Z"
	if _, err := r.db.Exec(`INSERT INTO runs
		(id, project_id, repository_id, playbook, arguments_json, dry_run, tags_json, skip_tags_json, timeout_seconds, status, reason, message, notes_json, commit_hash, used_last_commit, ansible_version, started_by, started_at, finished_at, confirmed_protected, task_name)
		VALUES (?, 1, 1, 'playbooks/deploy.yml', '{}', 0, '[]', '[]', 600, ?, NULL, 'Secret-ish message about web-1.', '[]', 'abc', 0, '2.21.4', 'Rina Halim', ?, ?, 0, 'Deploy App')`,
		id, status, ts, ts); err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.Exec(`INSERT INTO run_servers (run_id, position, server_id, server_name, status) VALUES (?, 0, 1, 'web-1', 'ok')`, id); err != nil {
		t.Fatal(err)
	}
}

func (r rig) secret(t *testing.T, name, value string) int64 {
	t.Helper()
	c, err := r.creds.Create(context.Background(), 1, name, credentials.KindSecret, value)
	if err != nil {
		t.Fatal(err)
	}
	return c.ID
}

// resolveTo makes every name resolve to ip.
func resolveTo(ip string) func(context.Context, string) ([]net.IPAddr, error) {
	return func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP(ip)}}, nil
	}
}

// hookURL is srv's address written with a name that is not loopback as text.
func hookURL(t *testing.T, srv *httptest.Server, path string) string {
	t.Helper()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return "http://hooks.example.test:" + u.Port() + path
}

func quick() []time.Duration {
	return []time.Duration{5 * time.Millisecond, 5 * time.Millisecond, 5 * time.Millisecond}
}

// A name that resolves to loopback is not connected to.
func TestDialRefusesANameThatResolvesToLoopback(t *testing.T) {
	r := newRig(t)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits.Add(1) }))
	defer srv.Close()
	svc := New(r.db, Config{Credentials: r.creds, LookupIP: resolveTo("127.0.0.1"), RetryDelays: quick()})
	defer svc.Shutdown(context.Background())
	wh, err := svc.Create(context.Background(), 1, Input{Name: "x", URLCredentialID: r.secret(t, "u", hookURL(t, srv, "/hook"))})
	if err != nil {
		t.Fatalf("a name that is not loopback as text is saved: %v", err)
	}
	r.run(t, 7, "failed")
	if err := svc.NotifyRun(context.Background(), 7); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 0 {
		t.Fatalf("the loopback server was reached %d times", hits.Load())
	}
	got, _ := svc.Get(context.Background(), 1, wh.ID)
	if got.LastError == "" || got.LastStatusCode != nil || len(got.Attempts) != 4 {
		t.Fatalf("a refused address is a failed attempt, retried: %+v", got)
	}
	for _, ip := range []string{"169.254.169.254", "::1", "::ffff:127.0.0.1", "0.0.0.0", "224.0.0.1", "fe80::1"} {
		if err := checkIP(net.ParseIP(ip), false); err == nil {
			t.Errorf("%s is not refused", ip)
		}
	}
	if err := checkIP(net.ParseIP("::ffff:127.0.0.1"), true); err != nil {
		t.Errorf("loopback allowed, but ::ffff:127.0.0.1 is refused: %v", err)
	}
	if err := checkIP(net.ParseIP("169.254.169.254"), true); err == nil {
		t.Error("allowing loopback must not allow link-local")
	}
	if err := checkIP(net.ParseIP("203.0.113.9"), false); err != nil {
		t.Errorf("a public address is refused: %v", err)
	}
}

// A redirect, here to the metadata address, is not followed; the 3xx is a failure.
func TestRedirectIsNotFollowed(t *testing.T) {
	r := newRig(t)
	var followed atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { followed.Add(1) }))
	defer target.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, target.URL+"/latest/meta-data", http.StatusFound)
	}))
	defer srv.Close()
	svc := New(r.db, Config{Credentials: r.creds, AllowLoopback: true, LookupIP: resolveTo("127.0.0.1"), RetryDelays: quick()})
	defer svc.Shutdown(context.Background())
	wh, err := svc.Create(context.Background(), 1, Input{Name: "x", URLCredentialID: r.secret(t, "u", hookURL(t, srv, "/hook"))})
	if err != nil {
		t.Fatal(err)
	}
	r.run(t, 8, "failed")
	if err := svc.NotifyRun(context.Background(), 8); err != nil {
		t.Fatal(err)
	}
	got, _ := svc.Get(context.Background(), 1, wh.ID)
	if followed.Load() != 0 {
		t.Fatal("the redirect was followed")
	}
	if got.LastStatusCode == nil || *got.LastStatusCode != http.StatusFound || got.LastError == "" {
		t.Fatalf("a 302 is a failed attempt: %+v", got)
	}
}

// Failures are retried, at most 4 attempts, one delivery id; the attempts
// are kept newest first; a success ends it.
func TestRetriesUntilSuccess(t *testing.T) {
	r := newRig(t)
	var n atomic.Int32
	var ids sync.Map
	var agent atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		ids.Store(req.Header.Get("X-Mangest-Delivery"), true)
		agent.Store(req.Header.Get("User-Agent"))
		if n.Add(1) < 3 {
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()
	svc := New(r.db, Config{Credentials: r.creds, AllowLoopback: true, LookupIP: resolveTo("127.0.0.1"), RetryDelays: quick(), Version: "0.6.0-alpha"})
	defer svc.Shutdown(context.Background())
	wh, err := svc.Create(context.Background(), 1, Input{Name: "x", URLCredentialID: r.secret(t, "u", hookURL(t, srv, "/hook"))})
	if err != nil {
		t.Fatal(err)
	}
	r.run(t, 9, "failed")
	if err := svc.NotifyRun(context.Background(), 9); err != nil {
		t.Fatal(err)
	}
	got, _ := svc.Get(context.Background(), 1, wh.ID)
	if n.Load() != 3 || len(got.Attempts) != 3 {
		t.Fatalf("attempts: server saw %d, recorded %d", n.Load(), len(got.Attempts))
	}
	if a := got.Attempts[0]; a.Attempt != 3 || a.StatusCode == nil || *a.StatusCode != 200 || a.RunID == nil || *a.RunID != 9 {
		t.Errorf("newest attempt %+v", a)
	}
	if a := got.Attempts[2]; a.Attempt != 1 || *a.StatusCode != 500 || a.Error == "" {
		t.Errorf("first attempt %+v", a)
	}
	count := 0
	ids.Range(func(k, _ any) bool { count++; return k.(string) != "" })
	if count != 1 || got.Attempts[0].DeliveryID != got.Attempts[2].DeliveryID {
		t.Errorf("one delivery id across its attempts: %d ids", count)
	}
	if agent.Load() != "mangest/0.6.0-alpha" {
		t.Errorf("User-Agent %v", agent.Load())
	}

	// Always failing: 4 attempts and no more.
	n.Store(-100)
	r.run(t, 10, "failed")
	if err := svc.NotifyRun(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	got, _ = svc.Get(context.Background(), 1, wh.ID)
	tries := 0
	for _, a := range got.Attempts {
		if a.RunID != nil && *a.RunID == 10 {
			tries++
		}
	}
	if tries != 4 {
		t.Errorf("a delivery that always fails: %d attempts, want 4", tries)
	}
}

// Each webhook has its own time; a slow one does not hold up another.
func TestSlowWebhookDoesNotDelayAnother(t *testing.T) {
	r := newRig(t)
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { <-release }))
	defer slow.Close()
	defer close(release)
	fastHit := make(chan time.Time, 4)
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fastHit <- time.Now() }))
	defer fast.Close()
	svc := New(r.db, Config{Credentials: r.creds, AllowLoopback: true, LookupIP: resolveTo("127.0.0.1"),
		Timeout: 2 * time.Second, RetryDelays: []time.Duration{time.Hour}})
	defer svc.Shutdown(context.Background())
	if _, err := svc.Create(context.Background(), 1, Input{Name: "slow", URLCredentialID: r.secret(t, "s", hookURL(t, slow, "/a"))}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(context.Background(), 1, Input{Name: "fast", URLCredentialID: r.secret(t, "f", hookURL(t, fast, "/b"))}); err != nil {
		t.Fatal(err)
	}
	r.run(t, 11, "failed")
	start := time.Now()
	svc.NotifyRunAsync(11)
	select {
	case at := <-fastHit:
		if at.Sub(start) > time.Second {
			t.Errorf("the fast webhook waited %v behind the slow one", at.Sub(start))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the fast webhook was not sent while the slow one hung")
	}
}

// Retries waiting at shutdown are dropped, and nothing is left running.
func TestShutdownDropsWaitingRetries(t *testing.T) {
	r := newRig(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
	defer srv.Close()
	svc := New(r.db, Config{Credentials: r.creds, AllowLoopback: true, LookupIP: resolveTo("127.0.0.1"), RetryDelays: []time.Duration{time.Hour, time.Hour, time.Hour}})
	wh, err := svc.Create(context.Background(), 1, Input{Name: "x", URLCredentialID: r.secret(t, "u", hookURL(t, srv, "/hook"))})
	if err != nil {
		t.Fatal(err)
	}
	r.run(t, 12, "failed")
	svc.NotifyRunAsync(12)
	deadline := time.Now().Add(3 * time.Second)
	for {
		got, _ := svc.Get(context.Background(), 1, wh.ID)
		if len(got.Attempts) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the first attempt was not made")
		}
		time.Sleep(10 * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := svc.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown waited on a retry an hour away: %v", err)
	}
	got, _ := svc.Get(context.Background(), 1, wh.ID)
	if len(got.Attempts) != 1 {
		t.Errorf("attempts after shutdown: %d", len(got.Attempts))
	}
	svc.NotifyRunAsync(12) // after shutdown: nothing starts
}

// A webhook disabled while a retry waits gets no further attempt.
func TestDisabledWebhookGetsNoRetry(t *testing.T) {
	r := newRig(t)
	var hits atomic.Int32
	var svc *Service
	var id int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if hits.Add(1) == 1 {
			off := false
			if _, err := svc.Update(context.Background(), 1, id, Change{Enabled: &off}); err != nil {
				t.Error(err)
			}
		}
		w.WriteHeader(500)
	}))
	defer srv.Close()
	svc = New(r.db, Config{Credentials: r.creds, AllowLoopback: true, LookupIP: resolveTo("127.0.0.1"), RetryDelays: quick()})
	defer svc.Shutdown(context.Background())
	wh, err := svc.Create(context.Background(), 1, Input{Name: "x", URLCredentialID: r.secret(t, "u", hookURL(t, srv, "/hook"))})
	if err != nil {
		t.Fatal(err)
	}
	id = wh.ID
	r.run(t, 13, "failed")
	if err := svc.NotifyRun(context.Background(), 13); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 1 {
		t.Errorf("a disabled webhook was tried %d times", hits.Load())
	}
}

// Only the last 20 attempts are kept.
func TestOnlyTwentyAttemptsAreKept(t *testing.T) {
	r := newRig(t)
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	svc := New(r.db, Config{Credentials: r.creds, AllowLoopback: true, LookupIP: resolveTo("127.0.0.1"), RetryDelays: quick()})
	defer svc.Shutdown(context.Background())
	wh, err := svc.Create(context.Background(), 1, Input{Name: "x", OnSucceeded: ptr(true), URLCredentialID: r.secret(t, "u", hookURL(t, srv, "/hook"))})
	if err != nil {
		t.Fatal(err)
	}
	for i := int64(100); i < 125; i++ {
		r.run(t, i, "succeeded")
		if err := svc.NotifyRun(context.Background(), i); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := svc.Get(context.Background(), 1, wh.ID)
	if len(got.Attempts) != 20 || *got.Attempts[0].RunID != 124 || *got.Attempts[19].RunID != 105 {
		t.Fatalf("kept %d attempts, newest %v", len(got.Attempts), got.Attempts[0].RunID)
	}
	var rows int
	_ = r.db.QueryRow(`SELECT count(*) FROM webhook_attempts WHERE webhook_id = ?`, wh.ID).Scan(&rows)
	if rows != 20 {
		t.Errorf("%d attempt rows in the database, want 20", rows)
	}
}

func ptr[T any](v T) *T { return &v }

// D4: the body holds the event, the result and the link, nothing else;
// Slack and Teams get the fixed sentence.
func TestPayloadIsTheResultAndTheLink(t *testing.T) {
	r := newRig(t)
	bodies := make(chan []byte, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		bodies <- b
	}))
	defer srv.Close()
	svc := New(r.db, Config{Credentials: r.creds, AllowLoopback: true, LookupIP: resolveTo("127.0.0.1"), RetryDelays: quick(), PublicURL: "https://mangest.example.com"})
	defer svc.Shutdown(context.Background())
	if _, err := svc.Create(context.Background(), 1, Input{Name: "g", URLCredentialID: r.secret(t, "g", hookURL(t, srv, "/g"))}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(context.Background(), 1, Input{Name: "s", Kind: KindSlack, URLCredentialID: r.secret(t, "s", hookURL(t, srv, "/s"))}); err != nil {
		t.Fatal(err)
	}
	r.run(t, 41, "timed_out")
	if err := svc.NotifyRun(context.Background(), 41); err != nil {
		t.Fatal(err)
	}
	var generic, slack map[string]any
	for range 2 {
		var m map[string]any
		if err := json.Unmarshal(<-bodies, &m); err != nil {
			t.Fatal(err)
		}
		if _, ok := m["text"]; ok {
			slack = m
		} else {
			generic = m
		}
	}
	if fmt.Sprint(generic) != fmt.Sprint(map[string]any{"event": "run.finished", "result": "timed_out", "link": "https://mangest.example.com/projects/1/runs/41"}) {
		t.Errorf("generic body %v", generic)
	}
	if slack["text"] != "mangest: a run timed out. https://mangest.example.com/projects/1/runs/41" || len(slack) != 1 {
		t.Errorf("slack body %v", slack)
	}
	for _, m := range []map[string]any{generic, slack} {
		s := fmt.Sprint(m)
		for _, leak := range []string{"web-1", "Rina", "Deploy App", "message", "deploy.yml"} {
			if strings.Contains(s, leak) {
				t.Errorf("the body names %q: %s", leak, s)
			}
		}
	}
}

// No secret (the address, the signing key) reaches the database outside
// credentials, the attempts, or an error text, whether a delivery works or not.
func TestNoSecretOutsideCredentials(t *testing.T) {
	r := newRig(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) }))
	defer srv.Close()
	svc := New(r.db, Config{Credentials: r.creds, LookupIP: resolveTo("127.0.0.1"), RetryDelays: quick()})
	defer svc.Shutdown(context.Background())
	refused := r.secret(t, "refused", hookURL(t, srv, "/"+marker))
	sig := r.secret(t, "sig", "key-"+marker)
	if _, err := svc.Create(context.Background(), 1, Input{Name: "x", URLCredentialID: refused, SigningCredentialID: &sig}); err != nil {
		t.Fatal(err)
	}
	loop := New(r.db, Config{Credentials: r.creds, AllowLoopback: true, LookupIP: resolveTo("127.0.0.1"), RetryDelays: quick()})
	defer loop.Shutdown(context.Background())
	failing := r.secret(t, "failing", hookURL(t, srv, "/"+marker+"/b"))
	if _, err := loop.Create(context.Background(), 1, Input{Name: "y", URLCredentialID: failing, SigningCredentialID: &sig}); err != nil {
		t.Fatal(err)
	}
	r.run(t, 50, "failed")
	_ = svc.NotifyRun(context.Background(), 50)
	_ = loop.NotifyRun(context.Background(), 50)

	tables, err := r.db.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT IN ('credentials')`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for tables.Next() {
		var n string
		_ = tables.Scan(&n)
		names = append(names, n)
	}
	tables.Close()
	for _, n := range names {
		rows, err := r.db.Query(`SELECT * FROM "` + n + `"`)
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			_ = rows.Scan(ptrs...)
			for i, v := range vals {
				if strings.Contains(fmt.Sprint(v), marker) || strings.Contains(fmt.Sprintf("%s", v), marker) {
					t.Errorf("table %s column %s holds the secret", n, cols[i])
				}
			}
		}
		rows.Close()
	}
	whs, _ := svc.List(context.Background(), 1)
	b, _ := json.Marshal(whs)
	if strings.Contains(string(b), marker) {
		t.Error("the webhook objects hold the secret")
	}
	if !strings.Contains(string(b), `"attempts":[{`) {
		t.Error("no attempt was recorded")
	}
}

// docs/api-slice-7.md, "Send a test": the body, one attempt even when it
// fails, kept with no run.
func TestSendTest(t *testing.T) {
	r := newRig(t)
	bodies := make(chan []byte, 4)
	var events atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		events.Store(req.Header.Get("X-Mangest-Event"))
		bodies <- b
		w.WriteHeader(500)
	}))
	defer srv.Close()
	svc := New(r.db, Config{Credentials: r.creds, AllowLoopback: true, LookupIP: resolveTo("127.0.0.1"), RetryDelays: quick(), PublicURL: "https://m.example.com/"})
	defer svc.Shutdown(context.Background())
	g, err := svc.Create(context.Background(), 1, Input{Name: "g", URLCredentialID: r.secret(t, "g", hookURL(t, srv, "/g"))})
	if err != nil {
		t.Fatal(err)
	}
	s, err := svc.Create(context.Background(), 1, Input{Name: "s", Kind: KindTeams, URLCredentialID: r.secret(t, "s", hookURL(t, srv, "/s"))})
	if err != nil {
		t.Fatal(err)
	}
	a, err := svc.SendTest(context.Background(), 1, g.ID)
	if err != nil {
		t.Fatal(err)
	}
	if string(<-bodies) != `{"event":"test","link":"https://m.example.com/projects/1/settings/webhooks","result":"succeeded"}` || events.Load() != "test" {
		t.Error("generic test body or event")
	}
	if a.StatusCode == nil || *a.StatusCode != 500 || a.Error == "" || a.RunID != nil {
		t.Errorf("attempt %+v", a)
	}
	if _, err := svc.SendTest(context.Background(), 1, s.ID); err != nil {
		t.Fatal(err)
	}
	if string(<-bodies) != `{"text":"mangest: a test message. https://m.example.com/projects/1/settings/webhooks"}` {
		t.Error("teams test body")
	}
	got, _ := svc.Get(context.Background(), 1, g.ID)
	if len(got.Attempts) != 1 || got.Attempts[0].RunID != nil {
		t.Errorf("a failing test is one attempt, no run: %+v", got.Attempts)
	}
	if _, err := svc.SendTest(context.Background(), 1, 999); err == nil {
		t.Error("no error for a missing webhook")
	}
}
