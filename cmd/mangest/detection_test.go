package main

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"mangest/internal/api"
	"mangest/internal/sandbox"
)

func TestStartupIsolationUnbound(t *testing.T) {
	data := t.TempDir()
	for _, mode := range []sandbox.Mode{sandbox.ModeOff, sandbox.ModeAuto, sandbox.ModeRequired} {
		var log bytes.Buffer
		c, m := startupIsolation(t.Context(), slog.New(slog.NewTextHandler(&log, nil)), mode, data, "/not installed/mangest")
		h := api.NewRunnerIsolation(mode, c)
		if m != nil || h.Isolated || h.Available || h.Reason == "" || h.Mode != mode || bytes.Contains(log.Bytes(), []byte(data)) || !bytes.Contains(log.Bytes(), []byte("level=WARN")) {
			t.Fatalf("%+v %s", h, log.String())
		}
		if _, err := os.Lstat(filepath.Join(data, "runs")); !os.IsNotExist(err) {
			t.Fatal("unbound installation touched runs")
		}
	}
}
