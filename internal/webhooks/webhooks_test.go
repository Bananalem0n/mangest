package webhooks

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"mangest/internal/credentials"
	"mangest/internal/secrets"
	"mangest/internal/store"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestWebhookLifecycleSignatureAndCredentialInUse(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	db := st.DB()

	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	credSvc, err := credentials.New(db, key)
	if err != nil {
		t.Fatal(err)
	}

	urlCred, err := credSvc.Create(ctx, 1, "ops-hook-url", credentials.KindSecret, "https://hooks.example.test/services/T1/B2/secret")
	if err != nil {
		t.Fatal(err)
	}
	sigCred, err := credSvc.Create(ctx, 1, "ops-hook-hmac", credentials.KindSecret, "hmac-signing-key-999")
	if err != nil {
		t.Fatal(err)
	}
	loopbackCred, err := credSvc.Create(ctx, 1, "local-url", credentials.KindSecret, "http://127.0.0.1:9000/hook")
	if err != nil {
		t.Fatal(err)
	}

	var gotHeader http.Header
	var gotBody []byte
	svc := New(db, Config{
		Credentials: credSvc,
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			gotHeader = r.Header.Clone()
			gotBody, _ = io.ReadAll(r.Body)
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("ok")),
			}, nil
		}),
	})

	// Loopback URL must be rejected by default SSRF guard.
	if _, err := svc.Create(ctx, 1, Input{Name: "Bad", URLCredentialID: loopbackCred.ID}); err == nil {
		t.Fatal("expected loopback webhook URL to be rejected")
	}

	wh, err := svc.Create(ctx, 1, Input{
		Name:                "Pager Hook",
		Kind:                KindGeneric,
		URLCredentialID:     urlCred.ID,
		SigningCredentialID: &sigCred.ID,
		ProtectedOnly:       true,
	})
	if err != nil {
		t.Fatalf("Create webhook: %v", err)
	}

	// Deleting urlCred while referenced by project_webhooks must return InUseError.
	err = credSvc.Delete(ctx, 1, urlCred.ID)
	var inUse *credentials.InUseError
	if !errors.As(err, &inUse) || inUse.UsedBy.Webhooks != 1 {
		t.Fatalf("Delete webhook credential: %v, want InUseError with Webhooks=1", err)
	}

	// Seed a failed protected run and dispatch NotifyRun.
	const ts = "2026-12-10T03:00:00Z"
	if _, err := db.ExecContext(ctx, `INSERT INTO environments (id, project_id, name, protected, position) VALUES (2, 1, 'Production', 1, 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO servers (id, project_id, environment_id, name, connection, test_json, created_at)
		VALUES (1, 1, 2, 'prod-web-1', 'local', 'null', ?)`, ts); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO repositories (id, project_id, name, url, branch, commit_hash, synced_at, created_by, created_at)
		VALUES (1, 1, 'ops', '/tmp/ops', 'main', 'abc', ?, 1, ?)`, ts, ts); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO runs
		(id, project_id, repository_id, playbook, arguments_json, dry_run, tags_json, skip_tags_json, timeout_seconds, status, reason, message, notes_json, commit_hash, used_last_commit, ansible_version, started_by, started_at, finished_at, confirmed_protected, task_name)
		VALUES (55, 1, 1, 'playbooks/deploy.yml', '{}', 0, '[]', '[]', 600, 'failed', 'server_failed', 'Task failed on prod-web-1.', '[]', 'abc', 0, '2.21.4', 'Rina', ?, ?, 1, 'Deploy App')`, ts, ts); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO run_servers (run_id, position, server_id, server_name, status) VALUES (55, 0, 1, 'prod-web-1', 'failed')`); err != nil {
		t.Fatal(err)
	}

	if err := svc.NotifyRun(ctx, 55); err != nil {
		t.Fatalf("NotifyRun: %v", err)
	}
	if len(gotBody) == 0 {
		t.Fatal("webhook transport was not called")
	}

	// Verify HMAC-SHA256 signature matches body.
	mac := hmac.New(sha256.New, []byte("hmac-signing-key-999"))
	mac.Write(gotBody)
	wantSig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if gotHeader.Get("X-Mangest-Signature-256") != wantSig {
		t.Errorf("signature = %q, want %q", gotHeader.Get("X-Mangest-Signature-256"), wantSig)
	}

	var parsed map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(gotBody), &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed["event"] != "run.finished" {
		t.Errorf("payload event = %v", parsed["event"])
	}

	after, err := svc.Get(ctx, 1, wh.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.LastStatusCode == nil || *after.LastStatusCode != 200 || after.LastError != "" {
		t.Errorf("delivery status = %+v", after)
	}
}
