package main

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"mangest/internal/store"
)

func TestBackupWritesDatabaseAndKnownHostsWithoutMasterKey(t *testing.T) {
	ctx := context.Background()
	data := filepath.Join(t.TempDir(), "data")
	st, err := store.Open(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	for p, body := range map[string]string{
		"master.key":             "secret-key-bytes",
		"known_hosts":            "host-a ssh-ed25519 AAAA\n",
		"projects/1/known_hosts": "host-b ssh-ed25519 BBBB\n",
		// A server's confirmed host key (docs/api-slice-7.md, "Host keys").
		"projects/1/known_hosts.d/3": "host-c ssh-ed25519 CCCC\n",
		// The project's confirmed git host keys.
		"projects/1/known_hosts.d/git": "host-d ssh-ed25519 DDDD\n",
	} {
		full := filepath.Join(data, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(t.TempDir(), "b.tar")
	var stdout, stderr bytes.Buffer
	if code := run(ctx, []string{"backup", "--data", data, "--out", out}, &stdout, &stderr, noListen(t)); code != 0 {
		t.Fatalf("backup exit %d: %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "master.key") {
		t.Errorf("stdout does not warn about master.key: %q", stdout.String())
	}
	info, err := os.Stat(out)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("backup mode %v, want 0600", info.Mode().Perm())
	}

	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	tr := tar.NewReader(f)
	var names []string
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
		if h.Name == store.FileName {
			// The snapshot opens as a mangest database.
			restored := t.TempDir()
			dst, err := os.Create(filepath.Join(restored, store.FileName))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.Copy(dst, tr); err != nil {
				t.Fatal(err)
			}
			dst.Close()
			rs, err := store.Open(ctx, restored)
			if err != nil {
				t.Fatalf("open restored database: %v", err)
			}
			rs.Close()
		}
	}
	slices.Sort(names)
	want := []string{"known_hosts", store.FileName, "projects/1/known_hosts", "projects/1/known_hosts.d/3", "projects/1/known_hosts.d/git"}
	if !slices.Equal(names, want) {
		t.Errorf("tar holds %v, want %v", names, want)
	}

	// An existing file is never overwritten.
	stderr.Reset()
	if code := run(ctx, []string{"backup", "--data", data, "--out", out}, &stdout, &stderr, noListen(t)); code != 1 {
		t.Errorf("backup over existing file exit %d, want 1", code)
	}
	if code := run(ctx, []string{"backup", "--data", data}, &stdout, &stderr, noListen(t)); code != 2 {
		t.Errorf("backup without --out exit %d, want 2", code)
	}
}
