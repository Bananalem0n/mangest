package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"mangest/internal/store"
)

// runUpgradeImpact is `mangest upgrade-impact` (docs/api-execution.md, 8.8;
// owner ruling 1A, "tell people beforehand"): before the upgrade to bound
// approvals, it lists by project the schedules that will hold for a fresh
// review and the requests that will be cancelled. It never migrates and
// writes nothing to the data folder.
func runUpgradeImpact(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("mangest upgrade-impact", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dataDir := flags.String("data", "./data", "`folder` holding the database to look at")
	flags.Usage = func() {
		fmt.Fprintf(flags.Output(), "Usage:\n  mangest upgrade-impact [--data ./data]\n\nLists what the upgrade to approvals that cover the exact code will hold or cancel. Run it with mangest stopped; it changes nothing.\n")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "mangest upgrade-impact: unexpected argument %q\n", flags.Arg(0))
		return 2
	}
	if *dataDir == "" {
		fmt.Fprintln(stderr, "mangest upgrade-impact: --data is empty")
		return 2
	}
	// The lock is taken only on a folder that exists: lockDataDir would
	// make a missing one.
	if info, err := os.Stat(*dataDir); err != nil || !info.IsDir() {
		fmt.Fprintf(stderr, "mangest upgrade-impact: there is no mangest database in %s. Check the --data folder.\n", *dataDir)
		return 1
	}
	unlock, err := lockDataDir(*dataDir)
	if errors.Is(err, errDataInUse) {
		fmt.Fprintf(stderr, "mangest upgrade-impact: mangest is using %s. Stop mangest first.\n", *dataDir)
		return 1
	}
	if err != nil {
		fmt.Fprintf(stderr, "mangest upgrade-impact: lock data folder: %v\n", err)
		return 1
	}
	defer func() { _ = unlock() }()

	impact, err := store.UpgradeImpact(ctx, *dataDir)
	var tooOld *store.TooOldError
	switch {
	case errors.Is(err, store.ErrRunning):
		fmt.Fprintf(stderr, "mangest upgrade-impact: the database in %s has changes not yet written to it. Stop mangest first.\n", *dataDir)
		return 1
	case errors.Is(err, store.ErrNoDatabase):
		fmt.Fprintf(stderr, "mangest upgrade-impact: there is no mangest database in %s. Check the --data folder.\n", *dataDir)
		return 1
	case errors.As(err, &tooOld):
		fmt.Fprintf(stderr, "mangest upgrade-impact: the database in %s was last used by an older mangest (migration %d). Start the release before this one once, stop it, then run this again.\n", *dataDir, tooOld.Version)
		return 1
	case err != nil:
		fmt.Fprintf(stderr, "mangest upgrade-impact: %v\n", err)
		return 1
	}
	printImpact(stdout, *dataDir, impact)
	return 0
}

// printImpact writes the report: names and ids only, never a value, a
// server address or a credential.
func printImpact(w io.Writer, dataDir string, im store.Impact) {
	if im.Upgraded {
		fmt.Fprintf(w, "The database in %s already has approvals that cover the exact code. Nothing more will be held or cancelled. Held schedules are in the review queue.\n", dataDir)
		return
	}
	if len(im.Projects) == 0 {
		fmt.Fprintf(w, "Upgrading the database in %s holds no schedule and cancels no request: nothing needs two-person approval now.\n", dataDir)
		return
	}
	fmt.Fprintf(w, "Upgrading the database in %s changes the following. Approvals will cover the exact code and servers, so nothing approved before can run until someone reviews it again. Missed starts are not caught up.\n", dataDir)
	for _, p := range im.Projects {
		name := p.Name
		if name == "" {
			name = "(no name)"
		}
		fmt.Fprintf(w, "\nProject %q (id %d)\n", name, p.ID)
		if len(p.Schedules) > 0 {
			fmt.Fprintf(w, "  Schedules that will hold until approved again (%d):\n", len(p.Schedules))
			for _, s := range p.Schedules {
				state := "on"
				if !s.Enabled {
					state = "paused"
				}
				asked := "never asked for"
				if s.Approval != "" {
					asked = "approval " + s.Approval
				}
				fmt.Fprintf(w, "    - schedule %d %q of task %q (%s, %s)\n", s.ID, s.Name, s.Task, state, asked)
			}
		}
		if len(p.Requests) > 0 {
			fmt.Fprintf(w, "  Requests that will be cancelled (%d):\n", len(p.Requests))
			for _, r := range p.Requests {
				what := "a run"
				if r.Kind == "schedule" {
					what = fmt.Sprintf("schedule %d", r.ScheduleID)
				}
				state := r.Status
				if r.Status == "approved" {
					state = "approved, never started"
				}
				fmt.Fprintf(w, "    - request %d for %s of task %q (%s)\n", r.ID, what, r.Task, state)
			}
		}
	}
	fmt.Fprintln(w, "\nAfter the upgrade, each held schedule is listed in the review queue.")
}
