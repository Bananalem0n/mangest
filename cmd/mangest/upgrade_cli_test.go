package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mangest/internal/store"
)

// Upgrade impact (docs/api-execution.md, 8.8): on a database already
// upgraded it says so and changes no byte; with a write-ahead log holding
// content, or no database, it refuses. The exact list a 0031 database
// gives is proved in internal/store (TestUpgradeImpactMatchesTheMigration).
func TestUpgradeImpactCLI(t *testing.T) {
	ctx := context.Background()
	data := filepath.Join(t.TempDir(), "data")
	st, err := store.Open(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	entries := func() []string {
		list, err := os.ReadDir(data)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range list {
			out = append(out, e.Name())
		}
		return out
	}
	before, err := os.ReadFile(filepath.Join(data, store.FileName))
	if err != nil {
		t.Fatal(err)
	}
	files := strings.Join(entries(), ",")

	var out, errBuf bytes.Buffer
	if code := run(ctx, []string{"upgrade-impact", "--data", data}, &out, &errBuf, noListen(t)); code != 0 {
		t.Fatalf("upgrade-impact exit %d: %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "already has approvals that cover the exact code") {
		t.Errorf("stdout = %q, want the already-upgraded answer", out.String())
	}
	after, err := os.ReadFile(filepath.Join(data, store.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) || strings.Join(entries(), ",") != files {
		t.Errorf("the data folder changed: files %q -> %q, database equal: %v", files, strings.Join(entries(), ","), bytes.Equal(before, after))
	}

	if err := os.WriteFile(filepath.Join(data, store.FileName+"-wal"), []byte("pending"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	if code := run(ctx, []string{"upgrade-impact", "--data", data}, &out, &errBuf, noListen(t)); code != 1 || !strings.Contains(errBuf.String(), "Stop mangest first.") {
		t.Errorf("with a write-ahead log: exit %d, stderr %q, want 1 and Stop mangest first.", code, errBuf.String())
	}

	missing := filepath.Join(t.TempDir(), "nothing-here")
	errBuf.Reset()
	if code := run(ctx, []string{"upgrade-impact", "--data", missing}, &out, &errBuf, noListen(t)); code != 1 || !strings.Contains(errBuf.String(), "no mangest database") {
		t.Errorf("with no data folder: exit %d, stderr %q", code, errBuf.String())
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Errorf("upgrade-impact made the missing data folder")
	}
}

// The report names projects, schedules, tasks and requests by name and id,
// and says that nothing approved before runs until reviewed again.
func TestUpgradeImpactReport(t *testing.T) {
	var out bytes.Buffer
	printImpact(&out, "./data", store.Impact{Version: 31, Projects: []store.ProjectImpact{{
		ID: 1, Name: "Default project",
		Schedules: []store.HeldSchedule{{ID: 3, Name: "Nightly", Task: "Update packages", Enabled: true, Approval: "approved"},
			{ID: 4, Name: "Weekly", Task: "Reboot", Enabled: false}},
		Requests: []store.CancelledRequest{{ID: 7, Kind: "run", Task: "Reboot", Status: "approved"},
			{ID: 8, Kind: "schedule", Task: "Update packages", Status: "pending", ScheduleID: 3}},
	}}})
	got := out.String()
	for _, want := range []string{
		"nothing approved before can run until someone reviews it again",
		`Project "Default project" (id 1)`,
		`schedule 3 "Nightly" of task "Update packages" (on, approval approved)`,
		`schedule 4 "Weekly" of task "Reboot" (paused, never asked for)`,
		`request 7 for a run of task "Reboot" (approved, never started)`,
		`request 8 for schedule 3 of task "Update packages" (pending)`,
		"review queue",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("report lacks %q:\n%s", want, got)
		}
	}
	out.Reset()
	printImpact(&out, "./data", store.Impact{Version: 31})
	if !strings.Contains(out.String(), "holds no schedule and cancels no request") {
		t.Errorf("empty report = %q", out.String())
	}
}
