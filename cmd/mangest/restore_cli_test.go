package main

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mangest/internal/credentials"
	"mangest/internal/secrets"
	"mangest/internal/store"
)

// A backup restored into a new folder, with its key, starts, and holds the
// project and the stored credential.
func TestRestoreRoundTrip(t *testing.T) {
	ctx := context.Background()
	data := filepath.Join(t.TempDir(), "data")
	st, err := store.Open(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	key, keyPath, err := secrets.LoadOrCreate(data, "")
	if err != nil {
		t.Fatal(err)
	}
	creds, err := credentials.New(st.DB(), key)
	if err != nil {
		t.Fatal(err)
	}
	c, err := creds.Create(ctx, 1, "deploy-token", credentials.KindSecret, "restored-secret-value")
	if err != nil {
		t.Fatal(err)
	}
	var project string
	if err := st.DB().QueryRow(`SELECT name FROM projects WHERE id = 1`).Scan(&project); err != nil {
		t.Fatal(err)
	}
	st.Close()

	backupFile := filepath.Join(t.TempDir(), "b.tar")
	var stdout, stderr bytes.Buffer
	if code := run(ctx, []string{"backup", "--data", data, "--out", backupFile}, &stdout, &stderr, noListen(t)); code != 0 {
		t.Fatalf("backup exit %d: %s", code, stderr.String())
	}
	restored := filepath.Join(t.TempDir(), "restored")
	if code := run(ctx, []string{"restore", backupFile, "--data", restored, "--key-file", keyPath}, &stdout, &stderr, noListen(t)); code != 0 {
		t.Fatalf("restore exit %d: %s", code, stderr.String())
	}
	for _, f := range []string{store.FileName, "master.key"} {
		info, err := os.Stat(filepath.Join(restored, f))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %v, want 0600", f, info.Mode().Perm())
		}
	}

	// mangest starts from the restored folder and lists the project.
	addr, _, stop := startRun(t, []string{"--listen", "127.0.0.1:0", "--data", restored})
	resp, err := http.Get("http://" + addr + "/api/projects")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if code := stop(); code != 0 {
		t.Errorf("exit %d after stop", code)
	}
	if !strings.Contains(string(body), project) {
		t.Errorf("the restored mangest does not list project %q: %s", project, body)
	}

	// The credential opens with the restored key.
	st2, err := store.Open(ctx, restored)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	key2, err := secrets.Load(filepath.Join(restored, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	creds2, err := credentials.New(st2.DB(), key2)
	if err != nil {
		t.Fatal(err)
	}
	if _, v, err := creds2.Resolve(ctx, 1, c.ID, credentials.KindSecret); err != nil || v != "restored-secret-value" {
		t.Errorf("restored credential: %q, %v", v, err)
	}

	// A folder that is not empty is refused.
	if code := run(ctx, []string{"restore", backupFile, "--data", restored}, &stdout, &stderr, noListen(t)); code != 1 {
		t.Errorf("restore into a folder that is not empty: exit %d", code)
	}
}

func TestRestoreRejectsWrongKeyAndCleansUp(t *testing.T) {
	ctx := context.Background()
	data := filepath.Join(t.TempDir(), "data")
	st, err := store.Open(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	key, _, err := secrets.LoadOrCreate(data, "")
	if err != nil {
		t.Fatal(err)
	}
	creds, err := credentials.New(st.DB(), key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`INSERT INTO projects (id, slug, name, created_by, created_at) VALUES (2, 'nondefault', 'Nondefault', 1, '2026-12-18T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.Create(ctx, 2, "secret", credentials.KindSecret, "value"); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(t.TempDir(), "backup.tar")
	var out, stderr bytes.Buffer
	if code := run(ctx, []string{"backup", "--data", data, "--out", backup}, &out, &stderr, noListen(t)); code != 0 {
		t.Fatalf("backup: %d: %s", code, stderr.String())
	}
	wrong := filepath.Join(t.TempDir(), "wrong.key")
	bad, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	if err := secrets.SaveHex(wrong, bad); err != nil {
		t.Fatal(err)
	}
	restored := filepath.Join(t.TempDir(), "restored")
	if code := run(ctx, []string{"restore", backup, "--data", restored, "--key-file", wrong}, &out, &stderr, noListen(t)); code == 0 {
		t.Fatal("wrong key accepted")
	}
	if entries, err := os.ReadDir(restored); err != nil || len(entries) != 0 {
		t.Fatalf("failed restore left data: %v, %d entries", err, len(entries))
	}

	var startupOut, startupErr syncBuffer
	if code := run(ctx, []string{"--data", data, "--key-file", wrong}, &startupOut, &startupErr, noListen(t)); code == 0 {
		t.Fatal("startup accepted wrong key")
	}
}

// An entry that would land outside the folder is refused, and nothing is
// written, there or outside.
func TestRestoreRefusesEntriesOutsideTheFolder(t *testing.T) {
	for _, name := range []string{"../escaped", "/tmp/escaped-abs", "projects/../../escaped", `..\escaped`, "master.key"} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			root := t.TempDir()
			archive := filepath.Join(root, "evil.tar")
			f, err := os.Create(archive)
			if err != nil {
				t.Fatal(err)
			}
			tw := tar.NewWriter(f)
			for _, e := range []string{store.FileName, name} {
				if err := tw.WriteHeader(&tar.Header{Name: e, Mode: 0o600, Size: 4, Typeflag: tar.TypeReg}); err != nil {
					t.Fatal(err)
				}
				_, _ = tw.Write([]byte("data"))
			}
			tw.Close()
			f.Close()
			dir := filepath.Join(root, "inner", "data")
			var stdout, stderr bytes.Buffer
			if code := run(ctx, []string{"restore", archive, "--data", dir}, &stdout, &stderr, noListen(t)); code != 1 {
				t.Fatalf("exit %d: %s", code, stderr.String())
			}
			if name != "master.key" && !strings.Contains(stderr.String(), "outside") {
				t.Errorf("stderr %q", stderr.String())
			}
			for _, p := range []string{filepath.Join(root, "inner", "escaped"), filepath.Join(root, "escaped"), "/tmp/escaped-abs"} {
				if _, err := os.Stat(p); err == nil {
					t.Errorf("%s was written", p)
				}
			}
			if entries, _ := os.ReadDir(dir); len(entries) != 0 {
				t.Errorf("the folder is left holding %d entries", len(entries))
			}
		})
	}
}
