package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mangest/internal/runs"
)

func TestParseEvidenceMaxBytes(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  int64
		bad   bool
	}{
		{"64", 64 << 10, false},
		{"8192", 8192 << 10, false},
		{"63", 0, true},
		{"8193", 0, true},
		{"0", 0, true},
		{"-1", 0, true},
		{"abc", 0, true},
		{"12.5", 0, true},
	} {
		t.Run(tc.value, func(t *testing.T) {
			got, err := parseEvidenceMaxBytes(tc.value)
			if tc.bad {
				if err == nil {
					t.Fatalf("parseEvidenceMaxBytes(%q) accepted %d", tc.value, got)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("parseEvidenceMaxBytes(%q) = %d, %v; want %d", tc.value, got, err, tc.want)
			}
		})
	}
	got, err := parseEvidenceMaxBytes("1024")
	if err != nil || got != runs.DefaultEvidenceMaxBytes {
		t.Fatalf("default limit = %d, %v; want %d", got, err, runs.DefaultEvidenceMaxBytes)
	}
}

func TestEvidenceMaxKiBStartupFlag(t *testing.T) {
	const wantMsg = "mangest: --evidence-max-kib must be a whole number between 64 and 8192."
	for _, bad := range []string{"63", "8193", "0", "-1", "abc", "12.5"} {
		t.Run("refuses_"+bad, func(t *testing.T) {
			data := filepath.Join(t.TempDir(), "data")
			var stdout, stderr syncBuffer
			code := run(context.Background(), []string{"--evidence-max-kib", bad, "--data", data}, &stdout, &stderr, noListen(t))
			if code != 2 {
				t.Errorf("exit status %d, want 2 (stderr: %s)", code, stderr.String())
			}
			if strings.TrimSpace(stderr.String()) != wantMsg {
				t.Errorf("stderr = %q, want %q", stderr.String(), wantMsg)
			}
			if _, err := os.Stat(data); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("data folder was created on refused start")
			}
		})
	}
	for _, good := range []string{"64", "8192"} {
		t.Run("accepts_"+good, func(t *testing.T) {
			addr, _, stop := startRun(t, []string{"--listen", "127.0.0.1:0", "--data", t.TempDir(), "--evidence-max-kib", good})
			getHealth(t, addr)
			if code := stop(); code != 0 {
				t.Errorf("exit status %d after stop, want 0", code)
			}
		})
	}
}
