package credentials

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"strings"
	"testing"

	"mangest/internal/secrets"
	"mangest/internal/store"
)

func testEd25519PEM(t *testing.T) string {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

func TestCredentialLifecycleValidationAndInUse(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	svc, err := New(st.DB(), key)
	if err != nil {
		t.Fatal(err)
	}

	// Reject malformed names and secret values.
	badInputs := []struct {
		name, kind, val, wantField string
	}{
		{"   ", KindSecret, "abc12345", "name"},
		{"bad\x00name", KindSecret, "abc12345", "name"},
		{"bad\nname", KindSecret, "abc12345", "name"},
		{strings.Repeat("é", 121), KindSecret, "abc12345", "name"},
		{"ok", "unknown_kind", "abc12345", "kind"},
		{"ok", KindSecret, "", "value"},
		{"ok", KindSecret, "has\x00nul", "value"},
		{"ok", KindSecret, strings.Repeat("a", maxSecretBytes+1), "value"},
		{"ok", KindGitToken, "tok-line1\ntok-line2", "value"},
		{"ok", KindBecomePassword, "pw\r\n2", "value"},
		{"ok", KindVaultPassword, "vault\n2", "value"},
		{"ok", KindSSHKey, "not-a-pem-key", "value"},
	}
	for _, tc := range badInputs {
		_, err := svc.Create(ctx, store.DefaultProjectID, tc.name, tc.kind, tc.val)
		var fe *FieldError
		if !errors.As(err, &fe) || fe.Field != tc.wantField {
			t.Errorf("Create(%q, %q): err=%v, want FieldError on %q", tc.name, tc.kind, err, tc.wantField)
		}
	}

	// 120 multi-byte runes must be allowed (rune count, not byte length).
	longUTF8Name := strings.Repeat("é", 120)
	utfCred, err := svc.Create(ctx, store.DefaultProjectID, longUTF8Name, KindSecret, "utf8-secret-value")
	if err != nil {
		t.Fatalf("Create 120-rune UTF-8 name: %v", err)
	}
	if err := svc.Delete(ctx, store.DefaultProjectID, utfCred.ID); err != nil {
		t.Fatalf("Delete 120-rune credential: %v", err)
	}

	// SSH key credential extracts SHA256 fingerprint and resolves normalized PEM.
	pemKey := testEd25519PEM(t)
	sshCred, err := svc.Create(ctx, store.DefaultProjectID, "deploy-key", KindSSHKey, pemKey)
	if err != nil {
		t.Fatalf("Create SSH key: %v", err)
	}
	if !strings.HasPrefix(sshCred.Fingerprint, "SHA256:") {
		t.Errorf("fingerprint %q, want SHA256:...", sshCred.Fingerprint)
	}
	if _, err := svc.Create(ctx, store.DefaultProjectID, "deploy-key", KindSecret, "dup"); err == nil {
		t.Error("duplicate name succeeded")
	} else {
		var nt *NameTakenError
		if !errors.As(err, &nt) {
			t.Errorf("duplicate name err %v, want NameTakenError", err)
		}
	}

	kind, resolved, err := svc.Resolve(ctx, store.DefaultProjectID, sshCred.ID, KindSSHKey)
	if err != nil || kind != KindSSHKey || strings.TrimSpace(resolved) != strings.TrimSpace(pemKey) {
		t.Fatalf("Resolve SSH key: kind=%q err=%v", kind, err)
	}

	if _, _, err := svc.Resolve(ctx, store.DefaultProjectID, sshCred.ID, KindGitToken); err == nil {
		t.Error("Resolve with wrong expected kind succeeded")
	}

	// Attach credential to a server and verify Delete refuses with InUseError.
	if _, err := st.DB().ExecContext(ctx, `INSERT INTO servers
		(project_id, environment_id, name, connection, address, ssh_user, ssh_port, ssh_credential_id, test_json, created_at)
		VALUES (?, ?, 'app-1', 'ssh', '192.0.2.10', 'deploy', 22, ?, 'null', '2026-12-10T00:00:00Z')`,
		store.DefaultProjectID, store.DefaultEnvironmentID, sshCred.ID); err != nil {
		t.Fatal(err)
	}
	err = svc.Delete(ctx, store.DefaultProjectID, sshCred.ID)
	var inUse *InUseError
	if !errors.As(err, &inUse) || inUse.UsedBy.Servers != 1 {
		t.Fatalf("Delete in-use credential: %v, want InUseError with Servers=1", err)
	}
}
