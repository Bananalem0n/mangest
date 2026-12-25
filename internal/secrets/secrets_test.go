package secrets

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"mangest/internal/store"
)

func TestKeyParseSealOpenAndPermissions(t *testing.T) {
	t.Parallel()

	k, err := GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}

	aad := AAD(1, 42, "secret")
	plain := []byte("super-secret-value-123")
	ct, nonce, err := k.Seal(plain, aad)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if bytes.Contains(ct, plain) {
		t.Fatal("ciphertext contains plaintext")
	}

	got, err := k.Open(ct, nonce, aad)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if !bytes.Equal(got, plain) {
		t.Fatalf("Open = %q, want %q", got, plain)
	}

	// Tampered AAD (cross-project / cross-kind substitution) must fail.
	if _, err := k.Open(ct, nonce, AAD(2, 42, "secret")); !errors.Is(err, ErrDecrypt) {
		t.Errorf("Open with wrong project AAD: %v, want ErrDecrypt", err)
	}
	if _, err := k.Open(ct, nonce, AAD(1, 42, "git_token")); !errors.Is(err, ErrDecrypt) {
		t.Errorf("Open with wrong kind AAD: %v, want ErrDecrypt", err)
	}

	dir := t.TempDir()
	keyPath := filepath.Join(dir, "master.key")
	if err := SaveHex(keyPath, k); err != nil {
		t.Fatalf("SaveHex: %v", err)
	}
	loaded, err := Load(keyPath)
	if err != nil {
		t.Fatalf("Load 0600 key: %v", err)
	}
	got2, err := loaded.Open(ct, nonce, aad)
	if err != nil || !bytes.Equal(got2, plain) {
		t.Fatalf("Open with loaded key: %q, %v", got2, err)
	}

	if runtime.GOOS != "windows" {
		if err := os.Chmod(keyPath, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(keyPath); !errors.Is(err, ErrInsecurePermissions) {
			t.Errorf("Load 0644 key: %v, want ErrInsecurePermissions", err)
		}
	}
}

func TestRotateDBReEncryptsAtomically(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	oldKey, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	newKey, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}

	aad := AAD(1, 1, "secret")
	ct, nonce, err := oldKey.Seal([]byte("token-alpha-999"), aad)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().ExecContext(ctx, `INSERT INTO credentials
		(id, project_id, name, kind, ciphertext, nonce, fingerprint, created_at, updated_at)
		VALUES (1, 1, 'alpha', 'secret', ?, ?, '', '2026-12-10T00:00:00Z', '2026-12-10T00:00:00Z')`,
		ct, nonce); err != nil {
		t.Fatal(err)
	}

	n, err := RotateDB(ctx, st.DB(), oldKey, newKey)
	if err != nil {
		t.Fatalf("RotateDB: %v", err)
	}
	if n != 1 {
		t.Fatalf("rotated %d rows, want 1", n)
	}

	var rotCT, rotNonce []byte
	if err := st.DB().QueryRowContext(ctx, `SELECT ciphertext, nonce FROM credentials WHERE id = 1`).Scan(&rotCT, &rotNonce); err != nil {
		t.Fatal(err)
	}
	if _, err := oldKey.Open(rotCT, rotNonce, aad); !errors.Is(err, ErrDecrypt) {
		t.Errorf("oldKey still decrypts rotated row: %v", err)
	}
	dec, err := newKey.Open(rotCT, rotNonce, aad)
	if err != nil || string(dec) != "token-alpha-999" {
		t.Fatalf("newKey Open = %q, %v", dec, err)
	}
}
