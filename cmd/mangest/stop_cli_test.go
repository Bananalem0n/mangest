package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"mangest/internal/store"
)

func TestEmergencyStopCLI(t *testing.T) {
	t.Run("missing directory not initialized", func(t *testing.T) {
		data := t.TempDir() + "/missing"
		var out, errOut strings.Builder
		if got := runEmergencyStop(context.Background(), []string{"--data", data, "--project", "1", "--reason", "disk full"}, &out, &errOut); got != 1 {
			t.Fatalf("exit status %d, want 1", got)
		}
		if !strings.Contains(errOut.String(), "data folder does not exist") {
			t.Fatalf("error: %q", errOut.String())
		}
		if _, err := os.Stat(data); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected directory; stat returned %v", err)
		}
	})

	t.Run("empty directory not initialized", func(t *testing.T) {
		data := t.TempDir()
		var out, errOut strings.Builder
		if got := runEmergencyStop(context.Background(), []string{"--data", data, "--project", "1", "--reason", "disk full"}, &out, &errOut); got != 1 {
			t.Errorf("exit status %d, want 1", got)
		}
		if _, err := os.Stat(data + "/" + store.FileName); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected database; stat returned %v", err)
		}
	})

	t.Run("invalid id", func(t *testing.T) {
		var out, errOut strings.Builder
		if got := runEmergencyStop(context.Background(), []string{"--data", t.TempDir(), "--project", "nope", "--reason", "disk full"}, &out, &errOut); got != 2 {
			t.Fatalf("exit status %d, want 2", got)
		}
		if !strings.Contains(errOut.String(), "invalid project ID") {
			t.Fatalf("error: %q", errOut.String())
		}
	})

	t.Run("unknown project", func(t *testing.T) {
		data := t.TempDir()
		st, err := store.Open(context.Background(), data)
		if err != nil {
			t.Fatal(err)
		}
		st.Close()
		var out, errOut strings.Builder
		if got := runEmergencyStop(context.Background(), []string{"--data", data, "--project", "999", "--reason", "disk full"}, &out, &errOut); got != 1 {
			t.Fatalf("exit status %d, want 1", got)
		}
		if !strings.Contains(errOut.String(), "project 999 not found") {
			t.Fatalf("error: %q", errOut.String())
		}
	})

	t.Run("exclusive lock refusal", func(t *testing.T) {
		data := t.TempDir()
		unlock, err := lockDataDir(data)
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		var out, errOut strings.Builder
		if got := runEmergencyStop(context.Background(), []string{"--data", data, "--project", "1", "--reason", "disk full"}, &out, &errOut); got != 1 {
			t.Fatalf("exit status %d, want 1", got)
		}
		if !strings.Contains(errOut.String(), "another mangest is using") {
			t.Fatalf("error: %q", errOut.String())
		}
	})

	t.Run("successful persisted stop reopened, audit actor and reason", func(t *testing.T) {
		data := t.TempDir()
		st, err := store.Open(context.Background(), data)
		if err != nil {
			t.Fatal(err)
		}
		st.Close()
		var out, errOut strings.Builder
		if got := runEmergencyStop(context.Background(), []string{"--data", data, "--project", "1", "--reason", "disk full"}, &out, &errOut); got != 0 {
			t.Fatalf("exit status %d: %s", got, errOut.String())
		}
		if out.String() != "Emergency stop engaged for project 1.\n" {
			t.Fatalf("output %q", out.String())
		}
		st, err = store.Open(context.Background(), data)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		var reason, actor, action string
		if err := st.DB().QueryRow(`SELECT emergency_stop_reason FROM projects WHERE id = 1`).Scan(&reason); err != nil {
			t.Fatal(err)
		}
		if reason != "disk full" {
			t.Fatalf("reason %q", reason)
		}
		if err := st.DB().QueryRow(`SELECT actor_name, action FROM audit_events WHERE project_id = 1 ORDER BY id DESC LIMIT 1`).Scan(&actor, &action); err != nil {
			t.Fatal(err)
		}
		if actor != "mangest" || action != "project.emergency_stop_engaged" {
			t.Fatalf("audit actor=%q action=%q", actor, action)
		}
	})
}
