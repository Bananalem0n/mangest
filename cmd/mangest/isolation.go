package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"mangest/internal/sandbox"
)

const runnerIsolationEnv = "MANGEST_RUNNER_ISOLATION"

// runnerIsolation is --runner-isolation when given on the command line,
// else MANGEST_RUNNER_ISOLATION when set and not empty, else auto.
func runnerIsolation(flags *flag.FlagSet, value string) (sandbox.Mode, error) {
	source, given := "--runner-isolation", false
	flags.Visit(func(f *flag.Flag) { given = given || f.Name == "runner-isolation" })
	if !given {
		source, value = runnerIsolationEnv, os.Getenv(runnerIsolationEnv)
		if value == "" {
			return sandbox.ModeAuto, nil
		}
	}
	mode, err := sandbox.ParseMode(value)
	if err != nil {
		return "", fmt.Errorf("%s is %q, which is not a runner isolation mode. Use off, auto or required.", source, value)
	}
	return mode, nil
}

// startupIsolation probes the backend and writes the one startup line
// about isolation.
func startupIsolation(ctx context.Context, log *slog.Logger, mode sandbox.Mode, data, bin string) (sandbox.Capability, *sandbox.Systemd) {
	c := sandbox.Detect()
	var manager *sandbox.Systemd
	if mode == sandbox.ModeOff {
		c.Reason = "runner isolation is off"
	} else if abs, err := filepath.Abs(data); err == nil && validRunnerPath(abs) == nil && validRunnerPath(bin) == nil && filepath.Dir(abs) != "/" {
		c, manager = sandbox.DetectSystemd(ctx, abs, bin, runnerUnit(abs, bin))
	}
	attrs := []any{"mode", mode, "backend", c.Backend, "available", c.Available, "reason", c.Reason}
	d := sandbox.Decide(mode, c)
	if d.Refuse {
		// Said at startup, not first found out from a failed run.
		log.Warn("Runner isolation is required but no sandbox works on this machine, so every run will be refused.", attrs...)
	} else if d.Warn {
		log.Warn("Runs are not isolated, so tasks run with mangest's own access to this machine.", attrs...)
	} else {
		log.Info("runner isolation", attrs...)
	}
	return c, manager
}
