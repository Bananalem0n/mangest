package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// runRunnerUnit prints the systemd template for mangest-run@.service or
// its polkit rule. Root installs the output, so every path is checked here
// and nothing reaches stdout unless all of it is valid.
func runRunnerUnit(_ context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("mangest runner-unit", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dataDir := flags.String("data", "", "absolute `folder` mangest keeps its data in, as the service uses it")
	// An explicit --bin "" must fail the check, not fall back to the default.
	exe, _ := os.Executable()
	bin := flags.String("bin", exe, "absolute `path` of the mangest binary the unit runs")
	what := flags.String("print", "", "`unit` for mangest-run@.service or polkit for its rule")
	flags.Usage = func() {
		fmt.Fprintf(flags.Output(), "Usage:\n  mangest runner-unit --data /var/lib/mangest/data [--bin /opt/mangest/bin/mangest] --print unit|polkit\n\nPrints the run unit or its polkit rule for deploy/host/install.sh. Reads and writes no file.\n")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "mangest runner-unit: unexpected argument %q.\n", flags.Arg(0))
		return 2
	}
	if *what != "unit" && *what != "polkit" {
		fmt.Fprintln(stderr, "mangest runner-unit: give --print unit or --print polkit.")
		return 2
	}
	if validRunnerPath(*dataDir) != nil {
		fmt.Fprintf(stderr, "mangest runner-unit: --data %q must be an absolute, clean path of letters, digits and . _ - / only.\n", *dataDir)
		return 2
	}
	// The unit hides the folder that holds the data folder; that must not be /.
	if filepath.Dir(*dataDir) == "/" {
		fmt.Fprintf(stderr, "mangest runner-unit: --data %q is directly under /. Keep the data folder inside a folder of its own, for example /var/lib/mangest/data.\n", *dataDir)
		return 2
	}
	if validRunnerPath(*bin) != nil {
		fmt.Fprintf(stderr, "mangest runner-unit: --bin %q must be an absolute, clean path of letters, digits and . _ - / only.\n", *bin)
		return 2
	}
	text := runnerPolkitRule
	if *what == "unit" {
		text = runnerUnit(*dataDir, *bin)
	}
	if _, err := io.WriteString(stdout, text); err != nil {
		fmt.Fprintf(stderr, "mangest runner-unit: %v\n", err)
		return 1
	}
	return 0
}
