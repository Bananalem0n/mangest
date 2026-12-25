package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"mangest/internal/audit"
	"mangest/internal/projects"
	"mangest/internal/store"
)

func runEmergencyStop(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("mangest emergency-stop", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dataDir := flags.String("data", "", "existing data folder")
	projectID := flags.String("project", "", "project ID")
	reason := flags.String("reason", "", "reason for the emergency stop")
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), "Usage:\n  mangest emergency-stop --data DIR --project ID --reason TEXT")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 || *dataDir == "" || *projectID == "" || strings.TrimSpace(*reason) == "" {
		fmt.Fprintln(stderr, "mangest emergency-stop: --data, --project and --reason are required")
		return 2
	}
	id, err := strconv.ParseInt(*projectID, 10, 64)
	if err != nil || id <= 0 {
		fmt.Fprintf(stderr, "mangest emergency-stop: invalid project ID %q\n", *projectID)
		return 2
	}
	info, err := os.Stat(*dataDir)
	if err != nil || !info.IsDir() {
		fmt.Fprintf(stderr, "mangest emergency-stop: data folder does not exist: %s\n", *dataDir)
		return 1
	}
	unlock, err := lockDataDir(*dataDir)
	if errors.Is(err, errDataInUse) {
		fmt.Fprintln(stderr, "mangest emergency-stop: another mangest is using this data folder; stop it before engaging the emergency stop")
		return 1
	}
	if err != nil {
		fmt.Fprintf(stderr, "mangest emergency-stop: lock data folder: %v\n", err)
		return 1
	}
	defer func() { _ = unlock() }()

	// Opening a missing database would create a different project and report success.
	db, err := os.Stat(filepath.Join(*dataDir, store.FileName))
	if err != nil || !db.Mode().IsRegular() || db.Size() == 0 {
		fmt.Fprintln(stderr, "mangest emergency-stop: cannot find an existing database. Check --data.")
		return 1
	}
	st, err := store.Open(ctx, *dataDir)
	if err != nil {
		fmt.Fprintf(stderr, "mangest emergency-stop: open database: %v\n", err)
		return 1
	}
	defer func() { _ = st.Close() }()
	ctx = audit.WithActor(ctx, audit.Mangest)
	if _, err := projects.New(st.DB(), projects.Config{}).EngageStop(ctx, id, *reason); err != nil {
		if errors.Is(err, projects.ErrNotFound) {
			fmt.Fprintf(stderr, "mangest emergency-stop: project %d not found\n", id)
		} else {
			fmt.Fprintf(stderr, "mangest emergency-stop: %v\n", err)
		}
		return 1
	}
	fmt.Fprintf(stdout, "Emergency stop engaged for project %d.\n", id)
	return 0
}
