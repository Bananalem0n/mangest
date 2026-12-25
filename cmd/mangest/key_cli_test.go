package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mangest/internal/credentials"
	"mangest/internal/secrets"
	"mangest/internal/store"
)

func TestV100RotateKeyStagesBackupAndRefusesOrphanStartup(t *testing.T) {
	ctx := context.Background()
	data := filepath.Join(t.TempDir(), "data")

	// Seed database + master.key + one encrypted credential.
	st, err := store.Open(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	origKey, keyPath, err := secrets.LoadOrCreate(data, "")
	if err != nil {
		st.Close()
		t.Fatal(err)
	}
	credSvc, err := credentials.New(st.DB(), origKey)
	if err != nil {
		st.Close()
		t.Fatal(err)
	}
	created, err := credSvc.Create(ctx, store.DefaultProjectID, "prod-token", credentials.KindGitToken, "ghp_supersecret999")
	if err != nil {
		st.Close()
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	// Run rotate-key in-place.
	var out, errBuf bytes.Buffer
	code := run(ctx, []string{"rotate-key", "--data", data}, &out, &errBuf, noListen(t))
	if code != 0 {
		t.Fatalf("rotate-key exit %d: %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "Rotated 1 credentials.") {
		t.Errorf("rotate-key stdout %q", out.String())
	}

	// Verify master.key.old backup exists and rotated master.key decrypts the credential.
	backupKey, err := secrets.Load(keyPath + ".old")
	if err != nil {
		t.Fatalf("load backup master.key.old: %v", err)
	}
	newKey, err := secrets.Load(keyPath)
	if err != nil {
		t.Fatalf("load rotated master.key: %v", err)
	}

	st2, err := store.Open(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := credentials.New(st2.DB(), backupKey); err == nil {
		oldSvc, _ := credentials.New(st2.DB(), backupKey)
		if _, _, rerr := oldSvc.Resolve(ctx, store.DefaultProjectID, created.ID); rerr == nil {
			st2.Close()
			t.Fatal("old backup key still decrypted rotated credential")
		}
	}
	newSvc, err := credentials.New(st2.DB(), newKey)
	if err != nil {
		st2.Close()
		t.Fatal(err)
	}
	_, val, err := newSvc.Resolve(ctx, store.DefaultProjectID, created.ID)
	st2.Close()
	if err != nil || val != "ghp_supersecret999" {
		t.Fatalf("Resolve with rotated key = %q, %v", val, err)
	}

	// Removing master.key when credentials exist in SQLite must refuse startup
	// instead of silently generating a new key that orphans existing secrets.
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	var startOut, startErr syncBuffer
	startCode := run(ctx, []string{"--listen", "127.0.0.1:0", "--data", data}, &startOut, &startErr, noListen(t))
	if startCode != 1 {
		t.Fatalf("startup with missing master.key and stored credentials exited %d, want 1", startCode)
	}
	if !strings.Contains(startErr.String(), "credential master key is missing while encrypted credentials exist") {
		t.Errorf("stderr %q did not explain missing master.key", startErr.String())
	}
	if _, err := os.Stat(keyPath); !os.IsNotExist(err) {
		t.Errorf("master.key was auto-generated despite existing encrypted credentials")
	}
}
