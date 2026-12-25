package main

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mangest/internal/auth"
	"mangest/internal/store"

	_ "modernc.org/sqlite"
)

func TestAllowRemoteListenValidation(t *testing.T) {
	for _, listen := range []string{"0.0.0.0:8080", ":8080", "[::]:9090", "192.0.2.10:8080"} {
		t.Run(listen, func(t *testing.T) {
			data := t.TempDir()
			var stdout, stderr syncBuffer
			sentinel := errors.New("stop-after-listen-check")
			var gotAddr string
			code := run(context.Background(), []string{"--allow-remote", "--listen", listen, "--data", data}, &stdout, &stderr,
				func(_ string, address string) (net.Listener, error) {
					gotAddr = address
					return nil, sentinel
				})
			if code != 1 {
				t.Fatalf("code = %d, want 1 (stderr: %s)", code, stderr.String())
			}
			if gotAddr == "" {
				t.Fatalf("listen was not reached for --allow-remote %s: %s", listen, stderr.String())
			}
			if !strings.Contains(stderr.String(), "setup_token=") {
				t.Errorf("expected setup_token log on first remote start: %s", stderr.String())
			}
		})
	}
}

func TestPublicURLValidation(t *testing.T) {
	for _, bad := range []string{
		"ftp://example.com",
		"https:///no-host",
		"https://example.com/subpath",
		"https://example.com?a=1",
		"https://user:pass@example.com",
	} {
		t.Run(bad, func(t *testing.T) {
			data := filepath.Join(t.TempDir(), "data")
			var stdout, stderr syncBuffer
			code := run(context.Background(), []string{"--public-url", bad, "--data", data}, &stdout, &stderr, noListen(t))
			if code != 2 {
				t.Errorf("code = %d, want 2: %s", code, stderr.String())
			}
			if _, err := os.Stat(data); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("data folder created on invalid --public-url")
			}
		})
	}

	var stdout, stderr syncBuffer
	code := run(context.Background(), []string{"--public-url", "https://mangest.example.test/", "--data", t.TempDir()}, &stdout, &stderr,
		func(_ string, _ string) (net.Listener, error) {
			return nil, errors.New("stop")
		})
	if code != 1 {
		t.Fatalf("valid --public-url exited %d: %s", code, stderr.String())
	}
}

// Behind a proxy every request comes from loopback, so --public-url
// forces sign-in as --allow-remote does, with or without --require-auth.
// Before any password exists, the owner account is claimed only with the
// one-time setup token printed at start.
func TestPublicURLForcesSignIn(t *testing.T) {
	data := t.TempDir()
	var stdout, stderr syncBuffer
	var listened bool
	code := run(context.Background(), []string{"--public-url", "https://mangest.example.test", "--data", data}, &stdout, &stderr,
		func(_ string, _ string) (net.Listener, error) {
			listened = true
			return nil, errors.New("stop")
		})
	if code != 1 || !listened {
		t.Fatalf("code = %d, listen reached %v, want 1 after the listen (stderr: %s)", code, listened, stderr.String())
	}
	if !strings.Contains(stderr.String(), "setup_token=") {
		t.Errorf("--public-url without --require-auth left sign-in off: no setup_token in %s", stderr.String())
	}
}

func TestSetPasswordCommand(t *testing.T) {
	data := t.TempDir()
	// Initialize schema first.
	st, err := store.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()

	// Too-short password exits 2.
	var stdout, stderr syncBuffer
	code := runWithInput(context.Background(), []string{"set-password", "--data", data}, strings.NewReader("short\n"), &stdout, &stderr, noListen(t))
	if code != 2 {
		t.Fatalf("short password exit code = %d, want 2 (%s)", code, stderr.String())
	}

	// Valid password updates users.password_hash.
	stdout = syncBuffer{}
	stderr = syncBuffer{}
	code = runWithInput(context.Background(), []string{"set-password", "--data", data, "--email", "admin@localhost"}, strings.NewReader("super-secret-pass-2026\n"), &stdout, &stderr, noListen(t))
	if code != 0 {
		t.Fatalf("set-password exit code = %d, want 0 (%s)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Password updated") {
		t.Errorf("unexpected stdout: %q", stdout.String())
	}

	db, err := sql.Open("sqlite", filepath.Join(data, "mangest.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var hash string
	if err := db.QueryRow(`SELECT password_hash FROM users WHERE email = 'admin@localhost'`).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	if !auth.VerifyPassword(hash, "super-secret-pass-2026") {
		t.Fatalf("stored hash %q did not verify", hash)
	}
}

// docs/api-slice-7.md, "The address": loopback webhooks are for one machine,
// so the flag is refused with --allow-remote, before anything starts.
func TestLoopbackWebhooksRefusedWithAllowRemote(t *testing.T) {
	var stdout, stderr syncBuffer
	code := run(context.Background(), []string{"--allow-remote", "--allow-loopback-webhooks", "--listen", "0.0.0.0:0", "--data", t.TempDir()},
		&stdout, &stderr, noListen(t))
	if code != 2 || !strings.Contains(stderr.String(), "--allow-loopback-webhooks") {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
}
