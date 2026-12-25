package main

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"mangest/internal/api"
	"mangest/internal/sandbox"
)

// Only the disposable staging installation, never the service's data.
func TestIsolationProductionDetection(t *testing.T) {
	if os.Getenv("MANGEST_TEST_RUNNER") != "systemd" {
		t.Skip("requires disposable systemd installation")
	}
	const data = "/var/lib/mangest-ci/data"
	const bin = "/opt/mangest-ci/bin/mangest"
	if os.Geteuid() == 0 || os.Getenv("MANGEST_TEST_DATA") != data {
		t.Fatal("run unprivileged with the disposable staging data path")
	}
	if path, err := filepath.EvalSymlinks(data); err != nil || path != data {
		t.Fatal("staging data must already exist and must not follow links")
	}
	unlock, err := lockDataDir(data)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := unlock(); err != nil {
			t.Error(err)
		}
	}()
	for _, wrong := range [][2]string{{data, bin + ".other"}, {t.TempDir(), bin}} {
		c, m := startupIsolation(t.Context(), slog.Default(), sandbox.ModeRequired, wrong[0], wrong[1])
		if c.Available || m != nil {
			t.Fatal("accepted a different installation")
		}
	}
	for _, mode := range []sandbox.Mode{sandbox.ModeOff, sandbox.ModeAuto, sandbox.ModeRequired} {
		c, m := startupIsolation(t.Context(), slog.Default(), mode, data, bin)
		h := api.NewRunnerIsolation(mode, c)
		want := mode != sandbox.ModeOff
		if h.Backend != "systemd" || h.Mode != mode || h.Available != want || h.Isolated != want || (m != nil) != want {
			t.Fatalf("health %+v manager present %v", h, m != nil)
		}
	}
}
