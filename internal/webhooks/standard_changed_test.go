package webhooks

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestStandardChangedBodiesAndDisabled(t *testing.T) {
	r := newRig(t)
	type gotReq struct {
		event    string
		delivery string
		ctype    string
		body     []byte
	}
	reqs := make(chan gotReq, 6)
	var disabledHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/disabled" {
			disabledHits.Add(1)
			return
		}
		b, _ := io.ReadAll(req.Body)
		reqs <- gotReq{
			event:    req.Header.Get("X-Mangest-Event"),
			delivery: req.Header.Get("X-Mangest-Delivery"),
			ctype:    req.Header.Get("Content-Type"),
			body:     b,
		}
	}))
	defer srv.Close()

	svc := New(r.db, Config{
		Credentials:   r.creds,
		AllowLoopback: true,
		LookupIP:      resolveTo("127.0.0.1"),
		RetryDelays:   quick(),
		PublicURL:     "https://mangest.example.com/",
	})
	defer svc.Shutdown(context.Background())

	// Enable even when ProtectedOnly=true and OnSucceeded/OnFailed=false: notices
	// go to every enabled webhook regardless of run switches.
	if _, err := svc.Create(context.Background(), 1, Input{
		Name: "gen", Kind: KindGeneric, ProtectedOnly: true,
		OnSucceeded: ptr(false), OnFailed: ptr(false), OnCancelled: ptr(true),
		URLCredentialID: r.secret(t, "u-gen", hookURL(t, srv, "/gen")),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(context.Background(), 1, Input{
		Name: "slk", Kind: KindSlack,
		URLCredentialID: r.secret(t, "u-slk", hookURL(t, srv, "/slk")),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(context.Background(), 1, Input{
		Name: "tms", Kind: KindTeams,
		URLCredentialID: r.secret(t, "u-tms", hookURL(t, srv, "/tms")),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(context.Background(), 1, Input{
		Name: "off", Kind: KindGeneric, Enabled: ptr(false),
		URLCredentialID: r.secret(t, "u-off", hookURL(t, srv, "/disabled")),
	}); err != nil {
		t.Fatal(err)
	}

	svc.NotifyStandardChangedAsync(1, 7, StandardCounts{NotMet: 3, CheckFailed: 0, Unknown: 1}, 2)

	var genericBody []byte
	var texts []string
	for range 3 {
		select {
		case got := <-reqs:
			if got.event != "standard.changed" {
				t.Errorf("X-Mangest-Event = %q, want standard.changed", got.event)
			}
			if got.delivery == "" {
				t.Error("missing X-Mangest-Delivery")
			}
			if got.ctype != "application/json" {
				t.Errorf("Content-Type = %q", got.ctype)
			}
			var m map[string]any
			if err := json.Unmarshal(got.body, &m); err != nil {
				t.Fatal(err)
			}
			if txt, ok := m["text"].(string); ok {
				if len(m) != 1 {
					t.Errorf("slack/teams extra keys: %v", m)
				}
				texts = append(texts, txt)
			} else {
				genericBody = got.body
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for webhook deliveries")
		}
	}
	if disabledHits.Load() != 0 {
		t.Errorf("disabled webhook was called %d times", disabledHits.Load())
	}

	var gen map[string]any
	if err := json.Unmarshal(genericBody, &gen); err != nil {
		t.Fatal(err)
	}
	if len(gen) != 4 || gen["event"] != "standard.changed" || gen["servers_changed"] != float64(2) ||
		gen["link"] != "https://mangest.example.com/projects/1/standards/7" {
		t.Errorf("generic body = %s", genericBody)
	}
	counts, ok := gen["counts"].(map[string]any)
	if !ok || len(counts) != 3 || counts["not_met"] != float64(3) || counts["check_failed"] != float64(0) || counts["unknown"] != float64(1) {
		t.Errorf("generic counts = %s", genericBody)
	}

	wantPlural := "mangest: a check found changes on 2 servers: 3 settings not met, 0 could not be read, 1 not judged. https://mangest.example.com/projects/1/standards/7"
	if len(texts) != 2 || texts[0] != wantPlural || texts[1] != wantPlural {
		t.Errorf("slack/teams plural texts = %q, want %q", texts, wantPlural)
	}

	// Singular: 1 server, 1 setting.
	svc.NotifyStandardChangedAsync(1, 7, StandardCounts{NotMet: 1, CheckFailed: 0, Unknown: 0}, 1)
	wantSingular := "mangest: a check found changes on 1 server: 1 setting not met, 0 could not be read, 0 not judged. https://mangest.example.com/projects/1/standards/7"
	for range 3 {
		select {
		case got := <-reqs:
			var m map[string]any
			if err := json.Unmarshal(got.body, &m); err != nil {
				t.Fatal(err)
			}
			if txt, ok := m["text"].(string); ok && txt != wantSingular {
				t.Errorf("singular text = %q, want %q", txt, wantSingular)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for singular deliveries")
		}
	}
}

func TestStandardChangedSignatureRetryAndAttempt(t *testing.T) {
	r := newRig(t)
	var hits atomic.Int32
	var gotSig atomic.Value
	var gotBody atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		gotSig.Store(req.Header.Get("X-Mangest-Signature-256"))
		gotBody.Store(b)
		if hits.Add(1) == 1 {
			w.WriteHeader(500)
			return
		}
		w.WriteHeader(200)
	}))
	defer srv.Close()

	svc := New(r.db, Config{
		Credentials:   r.creds,
		AllowLoopback: true,
		LookupIP:      resolveTo("127.0.0.1"),
		RetryDelays:   quick(),
		PublicURL:     "https://mangest.example.com",
	})
	defer svc.Shutdown(context.Background())

	sigID := r.secret(t, "sig", "signing-secret-123")
	wh, err := svc.Create(context.Background(), 1, Input{
		Name:                "signed",
		URLCredentialID:     r.secret(t, "url", hookURL(t, srv, "/hook")),
		SigningCredentialID: &sigID,
	})
	if err != nil {
		t.Fatal(err)
	}

	svc.NotifyStandardChangedAsync(1, 3, StandardCounts{NotMet: 1}, 1)

	deadline := time.Now().Add(3 * time.Second)
	var got Webhook
	for {
		got, _ = svc.Get(context.Background(), 1, wh.ID)
		if len(got.Attempts) == 2 && got.LastStatusCode != nil && *got.LastStatusCode == 200 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for retry; attempts=%+v", got.Attempts)
		}
		time.Sleep(10 * time.Millisecond)
	}

	body, _ := gotBody.Load().([]byte)
	mac := hmac.New(sha256.New, []byte("signing-secret-123"))
	mac.Write(body)
	wantSig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if gotSig.Load() != wantSig {
		t.Errorf("signature = %v, want %q", gotSig.Load(), wantSig)
	}
	if got.Attempts[0].RunID != nil || got.Attempts[1].RunID != nil {
		t.Errorf("attempts RunID = %v, %v, want nil", got.Attempts[0].RunID, got.Attempts[1].RunID)
	}
	if got.Attempts[0].DeliveryID == "" || got.Attempts[0].DeliveryID != got.Attempts[1].DeliveryID {
		t.Errorf("delivery ids did not match across retry: %+v", got.Attempts)
	}
}

func TestStandardChangedBodyHoldsNoFixtureValues(t *testing.T) {
	r := newRig(t)
	const ts = "2026-12-21T00:00:00Z"
	for _, q := range []string{
		`INSERT INTO servers (id, project_id, environment_id, name, connection, test_json, created_at) VALUES (2, 1, 1, 'prod-secret-host-99', 'local', 'null', '` + ts + `')`,
		`INSERT INTO tasks (id, project_id, repository_id, playbook, slug, name, created_at, updated_at) VALUES (9, 1, 1, 'check.yml', 'check', 'Check', '` + ts + `', '` + ts + `')`,
		`INSERT INTO runs (id, project_id, repository_id, task_id, task_version, playbook, arguments_json, dry_run, tags_json, skip_tags_json, timeout_seconds, status, message, notes_json, commit_hash, used_last_commit, ansible_version, started_by, started_at, finished_at, confirmed_protected, task_name) VALUES (99, 1, 1, 9, 1, 'check.yml', '{}', 0, '[]', '[]', 600, 'failed', '', '[]', 'abc', 0, '2.21.4', 'Alex', '` + ts + `', '` + ts + `', 0, 'Check')`,
		`INSERT INTO evidence_reports (id, project_id, run_id, task_id, task_version, commit_hash, server_id, server_name, dry_run, observed_at, status, reason, detail, check_id, check_revision, platform, sha256, size_bytes) VALUES (1, 1, 99, 9, 1, 'abc', 2, 'prod-secret-host-99', 0, '` + ts + `', 'accepted', '', '', 'cis-check', 1, '{}', 'deadbeef', 100)`,
		`INSERT INTO control_observations (report_id, control_id, outcome, observed, expected) VALUES (1, 'ssh-secret-ctrl', 'not_met', 'secret-observed-value-42', 'secret-expected-value-99')`,
	} {
		if _, err := r.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}

	bodies := make(chan []byte, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		bodies <- b
	}))
	defer srv.Close()

	svc := New(r.db, Config{Credentials: r.creds, AllowLoopback: true, LookupIP: resolveTo("127.0.0.1"), RetryDelays: quick(), PublicURL: "https://mangest.example.com"})
	defer svc.Shutdown(context.Background())

	if _, err := svc.Create(context.Background(), 1, Input{Name: "g", URLCredentialID: r.secret(t, "ug", hookURL(t, srv, "/g"))}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(context.Background(), 1, Input{Name: "s", Kind: KindSlack, URLCredentialID: r.secret(t, "us", hookURL(t, srv, "/s"))}); err != nil {
		t.Fatal(err)
	}

	svc.NotifyStandardChangedAsync(1, 9, StandardCounts{NotMet: 1}, 1)

	for range 2 {
		select {
		case b := <-bodies:
			s := string(b)
			for _, forbidden := range []string{"prod-secret-host-99", "web-1", "ssh-secret-ctrl", "secret-observed-value-42", "secret-expected-value-99"} {
				if strings.Contains(s, forbidden) {
					t.Errorf("body contains %q: %s", forbidden, s)
				}
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for bodies")
		}
	}
}

func TestStandardChangedShutdownDropsWaitingRetries(t *testing.T) {
	r := newRig(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
	defer srv.Close()
	svc := New(r.db, Config{
		Credentials:   r.creds,
		AllowLoopback: true,
		LookupIP:      resolveTo("127.0.0.1"),
		RetryDelays:   []time.Duration{time.Hour, time.Hour, time.Hour},
	})
	wh, err := svc.Create(context.Background(), 1, Input{Name: "x", URLCredentialID: r.secret(t, "u", hookURL(t, srv, "/hook"))})
	if err != nil {
		t.Fatal(err)
	}
	svc.NotifyStandardChangedAsync(1, 2, StandardCounts{NotMet: 1}, 1)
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
	svc.NotifyStandardChangedAsync(1, 2, StandardCounts{NotMet: 2}, 1)
}
