package standards

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"mangest/internal/audit"
	"mangest/internal/tasks"
)

func (f *fixture) setCatalog(taskID int64, version int, check string, rev int, ctrls []tasks.CatalogControl) {
	f.t.Helper()
	def := struct {
		Playbook string         `json:"playbook"`
		Name     string         `json:"name"`
		Evidence *tasks.Catalog `json:"evidence,omitempty"`
	}{
		Playbook: "playbooks/a.yml",
		Name:     "Check",
		Evidence: &tasks.Catalog{
			Format:   tasks.EvidenceFormat,
			Check:    check,
			Revision: rev,
			Controls: ctrls,
		},
	}
	b, err := json.Marshal(def)
	if err != nil {
		f.t.Fatal(err)
	}
	f.exec(`INSERT INTO task_versions (task_id, version, definition_json, saved_by, saved_at)
		VALUES (?, ?, ?, 1, '2026-12-07T00:00:00Z')`, taskID, version, string(b))
}

func (f *fixture) report(runID, taskID int64, taskVer int, serverID int64, observedAt time.Time, status, reason, platformJSON string, obs ...struct{ id, outcome, obs, exp string }) int64 {
	f.t.Helper()
	if platformJSON == "" {
		platformJSON = "{}"
	}
	rid := f.exec(`INSERT INTO evidence_reports (
		project_id, run_id, task_id, task_version, commit_hash, server_id, server_name,
		dry_run, observed_at, status, reason, detail, check_id, check_revision, platform, sha256, size_bytes
	) VALUES (1, ?, ?, ?, 'abc123', ?, (SELECT name FROM servers WHERE id = ?), 1, ?, ?, ?, '', 'chk', 1, ?, 'deadbeef', 100)`,
		runID, taskID, taskVer, serverID, serverID, observedAt.UTC().Format(time.RFC3339), status, reason, platformJSON)
	for _, o := range obs {
		f.exec(`INSERT INTO control_observations (report_id, control_id, outcome, observed, expected)
			VALUES (?, ?, ?, ?, ?)`, rid, o.id, o.outcome, o.obs, o.exp)
	}
	return rid
}

func TestShownTable(t *testing.T) {
	cases := []struct {
		outcome   string
		hasReport bool
		activeExc bool
		applies   bool
		want      string
	}{
		{"met", true, false, true, "meets"},
		{"met", true, true, true, "meets"},
		{"not_met", true, false, true, "not_met"},
		{"not_met", true, true, true, "accepted_exception"},
		{"not_applicable", true, false, true, "not_applicable"},
		{"not_applicable", true, true, true, "not_applicable"},
		{"unknown", true, false, true, "not_judged"},
		{"unknown", true, true, true, "not_judged"},
		{"check_failed", true, false, true, "check_failed"},
		{"check_failed", true, true, true, "check_failed"},
		{"not_met", false, false, true, "not_reported"},
		{"not_met", false, true, true, "not_reported"},
		{"met", true, false, false, "not_reported"},
	}
	for _, tc := range cases {
		got := shown(tc.outcome, tc.hasReport, tc.activeExc, tc.applies)
		if got != tc.want {
			t.Errorf("shown(%q, report=%v, exc=%v, applies=%v) = %q, want %q",
				tc.outcome, tc.hasReport, tc.activeExc, tc.applies, got, tc.want)
		}
	}
}

func TestControlsCurrentAndOld(t *testing.T) {
	f := newFixture(t)
	ctx := audit.WithActor(context.Background(), audit.Actor{UserID: 1, Name: "Admin"})
	srv := f.server("web-1", 1, "web")
	otherSrv := f.server("web-2", 1, "web")
	std := f.standard("Sign-in", 2, 1, "web")
	ctrls := []tasks.CatalogControl{
		{ID: "c-met", Title: "Met control"},
		{ID: "c-exc", Title: "Accepted control"},
		{ID: "c-exp", Title: "Expired exc control"},
		{ID: "c-rev", Title: "Revoked exc control"},
		{ID: "c-other", Title: "Other server exc"},
		{ID: "c-unk", Title: "Unknown control"},
		{ID: "c-fail", Title: "Check failed control"},
		{ID: "c-missing", Title: "Not reported control"},
	}
	f.setCatalog(std, 2, "cis-sign-in", 1, ctrls)

	// Insert active, expired, revoked, and other-server exceptions.
	f.exec(`INSERT INTO control_exceptions (project_id, task_id, control_id, server_id, reason, owner_user_id, expires_at, created_by, created_at)
		VALUES (1, ?, 'c-exc', ?, 'active', 1, ?, 1, ?)`,
		std, srv, now.Add(24*time.Hour).Format(time.RFC3339), hourAgo.Format(time.RFC3339))
	f.exec(`INSERT INTO control_exceptions (project_id, task_id, control_id, server_id, reason, owner_user_id, expires_at, created_by, created_at)
		VALUES (1, ?, 'c-exp', ?, 'expired', 1, ?, 1, ?)`,
		std, srv, now.Add(-time.Minute).Format(time.RFC3339), hourAgo.Format(time.RFC3339))
	f.exec(`INSERT INTO control_exceptions (project_id, task_id, control_id, server_id, reason, owner_user_id, expires_at, created_by, created_at, revoked_by, revoked_at)
		VALUES (1, ?, 'c-rev', ?, 'revoked', 1, ?, 1, ?, 1, ?)`,
		std, srv, now.Add(24*time.Hour).Format(time.RFC3339), hourAgo.Format(time.RFC3339), hourAgo.Format(time.RFC3339))
	f.exec(`INSERT INTO control_exceptions (project_id, task_id, control_id, server_id, reason, owner_user_id, expires_at, created_by, created_at)
		VALUES (1, ?, 'c-other', ?, 'other', 1, ?, 1, ?)`,
		std, otherSrv, now.Add(24*time.Hour).Format(time.RFC3339), hourAgo.Format(time.RFC3339))
	f.exec(`INSERT INTO control_exceptions (project_id, task_id, control_id, server_id, reason, owner_user_id, expires_at, created_by, created_at)
		VALUES (1, ?, 'c-unk', ?, 'unk', 1, ?, 1, ?)`,
		std, srv, now.Add(24*time.Hour).Format(time.RFC3339), hourAgo.Format(time.RFC3339))
	f.exec(`INSERT INTO control_exceptions (project_id, task_id, control_id, server_id, reason, owner_user_id, expires_at, created_by, created_at)
		VALUES (1, ?, 'c-fail', ?, 'fail', 1, ?, 1, ?)`,
		std, srv, now.Add(24*time.Hour).Format(time.RFC3339), hourAgo.Format(time.RFC3339))

	// References: one generic, one Ubuntu 24.04, one AlmaLinux 9.
	f.exec(`INSERT INTO control_references (project_id, task_id, control_id, source, edition, profile, reference, platform)
		VALUES (1, ?, 'c-met', 'CIS', 'v1', 'L1', '1.1', ''),
		       (1, ?, 'c-met', 'CIS Ubuntu', 'v1', 'L1', '1.2', 'Ubuntu 24.04'),
		       (1, ?, 'c-met', 'CIS Alma', 'v1', 'L1', '1.3', 'AlmaLinux 9')`, std, std, std)

	r1 := f.run(run{task: std, version: 2, dry: true, status: "failed", reason: "server_failed", finished: hourAgo},
		result{server: srv, status: "failed"})
	f.report(r1, std, 2, srv, hourAgo, "accepted", "", `{"distribution":"Ubuntu","version":"24.04"}`,
		struct{ id, outcome, obs, exp string }{"c-met", "met", "ok", "ok"},
		struct{ id, outcome, obs, exp string }{"c-exc", "not_met", "bad", "good"},
		struct{ id, outcome, obs, exp string }{"c-exp", "not_met", "bad", "good"},
		struct{ id, outcome, obs, exp string }{"c-rev", "not_met", "bad", "good"},
		struct{ id, outcome, obs, exp string }{"c-other", "not_met", "bad", "good"},
		struct{ id, outcome, obs, exp string }{"c-unk", "unknown", "?", "good"},
		struct{ id, outcome, obs, exp string }{"c-fail", "check_failed", "err", "good"},
		struct{ id, outcome, obs, exp string }{"c-dropped", "met", "old", "old"},
	)

	reply, err := f.svc.Controls(ctx, 1, std, srv)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Report.Status != "accepted" || !reply.Report.Current || reply.Report.Earlier || reply.Report.Message != "" {
		t.Fatalf("unexpected report: %+v", reply.Report)
	}
	if len(reply.Controls) != len(ctrls) {
		t.Fatalf("got %d controls, want %d (dropped control must be omitted)", len(reply.Controls), len(ctrls))
	}
	wantShown := map[string]string{
		"c-met":     "meets",
		"c-exc":     "accepted_exception",
		"c-exp":     "not_met",
		"c-rev":     "not_met",
		"c-other":   "not_met",
		"c-unk":     "not_judged",
		"c-fail":    "check_failed",
		"c-missing": "not_reported",
	}
	for _, c := range reply.Controls {
		if c.Shown != wantShown[c.ID] {
			t.Errorf("control %s: shown=%q, want %q", c.ID, c.Shown, wantShown[c.ID])
		}
		if c.ID == "c-met" && len(c.References) != 2 {
			t.Errorf("c-met references = %d, want 2 (generic + Ubuntu 24.04)", len(c.References))
		}
	}

	// Grid counts must match: 1 met, 1 accepted, 3 not_met, 1 unknown, 1 check_failed, 1 not_reported.
	g := f.grid()
	cell := cellOf(t, g, std, srv)
	if cell.Evidence == nil || cell.Evidence.Status != "accepted" || !cell.Evidence.Current {
		t.Fatalf("cell evidence = %+v", cell.Evidence)
	}
	wantCounts := ControlCounts{Met: 1, Accepted: 1, NotMet: 3, Unknown: 1, CheckFailed: 1, NotReported: 1}
	if cell.Evidence.Counts != wantCounts {
		t.Errorf("counts = %+v, want %+v", cell.Evidence.Counts, wantCounts)
	}

	// Newer run rejected (too_large) -> earlier=true, current=false, keeps earlier observations + newer message.
	r2 := f.run(run{task: std, version: 2, dry: true, status: "succeeded", finished: now.Add(-10 * time.Minute)},
		result{server: srv, status: "ok"})
	f.report(r2, std, 2, srv, now.Add(-10*time.Minute), "rejected", "too_large", "{}")

	reply2, err := f.svc.Controls(ctx, 1, std, srv)
	if err != nil {
		t.Fatal(err)
	}
	if reply2.Report.Status != "rejected" || !reply2.Report.Earlier || reply2.Report.Current {
		t.Fatalf("earlier fallback report = %+v", reply2.Report)
	}
	if !strings.Contains(reply2.Report.Message, "1024 KiB") {
		t.Errorf("too_large message = %q, want 1024 KiB", reply2.Report.Message)
	}
	if reply2.Report.RunID == nil || *reply2.Report.RunID != r1 {
		t.Errorf("earlier run_id = %v, want %d", reply2.Report.RunID, r1)
	}
	if reply2.Controls[0].Shown != "meets" {
		t.Errorf("earlier control shown = %q, want meets", reply2.Controls[0].Shown)
	}

	// Grid cell for r2 has status=rejected, current=false, zero counts.
	g2 := f.grid()
	c2 := cellOf(t, g2, std, srv)
	if c2.Evidence == nil || c2.Evidence.Status != "rejected" || c2.Evidence.Current || c2.Evidence.Counts != (ControlCounts{}) {
		t.Errorf("grid cell after rejected run = %+v", c2.Evidence)
	}
}

func TestControlsOldByVersionAndAge(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	srv := f.server("web-1", 1, "web")
	std := f.standard("Sign-in", 2, 1, "web")
	f.setCatalog(std, 2, "cis-sign-in", 1, []tasks.CatalogControl{{ID: "c1", Title: "C1"}})

	// Older version (version 1 when task is at 2).
	rOldVer := f.run(run{task: std, version: 1, dry: true, status: "succeeded", finished: hourAgo}, result{server: srv, status: "ok"})
	f.report(rOldVer, std, 1, srv, hourAgo, "accepted", "", "{}")
	rep, err := f.svc.Controls(ctx, 1, std, srv)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Report.Current {
		t.Errorf("older task version should not be current")
	}

	// Current version but older than 7 days.
	eightDaysAgo := now.Add(-8 * 24 * time.Hour)
	rOldAge := f.run(run{task: std, version: 2, dry: true, status: "succeeded", finished: eightDaysAgo}, result{server: srv, status: "ok"})
	f.report(rOldAge, std, 2, srv, eightDaysAgo, "accepted", "", "{}")
	rep2, err := f.svc.Controls(ctx, 1, std, srv)
	if err != nil {
		t.Fatal(err)
	}
	if rep2.Report.Current {
		t.Errorf("report older than StaleAfter should not be current")
	}
}
