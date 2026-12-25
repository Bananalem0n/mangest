package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mangest/internal/sandbox"
)

func TestRunnerIsolationPrecedence(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
		env  string
		want sandbox.Mode
	}{
		{"flag beats variable", []string{"--runner-isolation", "off"}, "required", sandbox.ModeOff},
		{"variable alone", nil, "required", sandbox.ModeRequired},
		{"empty variable", nil, "", sandbox.ModeAuto},
		{"neither", nil, "unset", sandbox.ModeAuto},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.env == "unset" {
				t.Setenv(runnerIsolationEnv, "")
				os.Unsetenv(runnerIsolationEnv)
			} else {
				t.Setenv(runnerIsolationEnv, c.env)
			}
			flags := flag.NewFlagSet("t", flag.ContinueOnError)
			flags.SetOutput(io.Discard)
			value := flags.String("runner-isolation", "", "")
			if err := flags.Parse(c.args); err != nil {
				t.Fatal(err)
			}
			got, err := runnerIsolation(flags, *value)
			if err != nil || got != c.want {
				t.Errorf("runnerIsolation = %q, %v; want %q", got, err, c.want)
			}
		})
	}
}

func TestRefusesABadRunnerIsolation(t *testing.T) {
	for _, c := range []struct {
		name, source string
		args         []string
		env          string
	}{
		{"flag", "--runner-isolation", []string{"--runner-isolation", "Required"}, "auto"},
		{"empty flag", "--runner-isolation", []string{"--runner-isolation="}, ""},
		{"variable", runnerIsolationEnv, nil, "yes"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv(runnerIsolationEnv, c.env)
			data := filepath.Join(t.TempDir(), "data")
			var stdout, stderr syncBuffer
			code := run(context.Background(), append(c.args, "--data", data), &stdout, &stderr, noListen(t))
			if code != 2 {
				t.Errorf("exit status %d, want 2", code)
			}
			for _, want := range []string{c.source, "off", "auto", "required"} {
				if !strings.Contains(stderr.String(), want) {
					t.Errorf("stderr %q does not name %q", stderr.String(), want)
				}
			}
			if _, err := os.Stat(data); !errors.Is(err, os.ErrNotExist) {
				t.Error("the data folder was created on a refused start")
			}
		})
	}
}

func TestSubcommandsIgnoreRunnerIsolation(t *testing.T) {
	t.Setenv(runnerIsolationEnv, "nonsense")
	var stdout, stderr syncBuffer
	missing := filepath.Join(t.TempDir(), "nothing-here")
	code := run(context.Background(), []string{"upgrade-impact", "--data", missing}, &stdout, &stderr, noListen(t))
	if code != 1 || !strings.Contains(stderr.String(), "no mangest database") {
		t.Errorf("exit %d, stderr %q; want upgrade-impact's own answer", code, stderr.String())
	}
}
