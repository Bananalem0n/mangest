package runs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"mangest/internal/tasks"
)

type seededRunServer struct {
	id     int64
	name   string
	status string
}

type seededRunOpts struct {
	taskID      sql.NullInt64
	taskVersion sql.NullInt64
	status      string
	reason      sql.NullString
	servers     []seededRunServer
}

func seedEvidenceTask(t *testing.T, f fixture, slug string, versions map[int]*tasks.Catalog) int64 {
	t.Helper()
	ctx := context.Background()
	latest := 0
	for v := range versions {
		if v > latest {
			latest = v
		}
	}
	res, err := f.db.DB().ExecContext(ctx, `INSERT INTO tasks (
		project_id, repository_id, playbook, slug, name, summary, guidance,
		changes_servers, timeout_seconds, playbook_status, run_access,
		created_by, created_at, updated_by, updated_at, origin, version
	) VALUES (1, ?, 'playbooks/ping.yml', ?, 'Check', '', '', 0, 300, 'present', 'operators', 1, '2026-12-21T00:00:00Z', 1, '2026-12-21T00:00:00Z', 'app', ?)`,
		f.repo.ID, slug, latest)
	if err != nil {
		t.Fatalf("insert task: %v", err)
	}
	taskID, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	for v, cat := range versions {
		def := struct {
			Playbook       string         `json:"playbook"`
			Name           string         `json:"name"`
			Summary        string         `json:"summary"`
			Guidance       string         `json:"guidance"`
			ChangesServers bool           `json:"changes_servers"`
			TimeoutSeconds int            `json:"timeout_seconds"`
			Fields         []any          `json:"fields"`
			Evidence       *tasks.Catalog `json:"evidence,omitempty"`
		}{
			Playbook:       "playbooks/ping.yml",
			Name:           "Check",
			TimeoutSeconds: 300,
			Fields:         []any{},
			Evidence:       cat,
		}
		raw, err := json.Marshal(def)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.DB().ExecContext(ctx, `INSERT INTO task_versions (
			task_id, version, definition_json, note, source_commit, saved_by, saved_at
		) VALUES (?, ?, ?, '', '', 1, '2026-12-21T00:00:00Z')`,
			taskID, v, string(raw)); err != nil {
			t.Fatalf("insert task version %d: %v", v, err)
		}
	}
	return taskID
}

func seedFinishedRun(t *testing.T, f fixture, opts seededRunOpts) int64 {
	t.Helper()
	ctx := context.Background()
	res, err := f.db.DB().ExecContext(ctx, `INSERT INTO runs (
		project_id, repository_id, playbook, arguments_json, dry_run, show_diff,
		tags_json, skip_tags_json, timeout_seconds, status, reason, message, notes_json,
		commit_hash, used_last_commit, ansible_version, started_by, started_by_user_id,
		inventory_path, confirmed_protected, started_at, finished_at, exit_code,
		ran_for_real_json, task_id, task_name, task_version
	) VALUES (
		1, ?, 'playbooks/ping.yml', '{}', 0, 0,
		'[]', '[]', 300, ?, ?, 'done', '[]',
		?, 0, '2.21.0', 'admin', 1,
		'', 0, '2026-12-21T00:00:00Z', '2026-12-21T00:01:00Z', 0,
		'[]', ?, 'Check', ?
	)`, f.repo.ID, opts.status, opts.reason, f.scan.Commit, opts.taskID, opts.taskVersion)
	if err != nil {
		t.Fatalf("insert run: %v", err)
	}
	runID, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	for i, srv := range opts.servers {
		if _, err := f.db.DB().ExecContext(ctx, `INSERT INTO run_servers (
			run_id, position, server_id, server_name, environment, address, status
		) VALUES (?, ?, ?, ?, 'prod', '127.0.0.1', ?)`,
			runID, i, srv.id, srv.name, srv.status); err != nil {
			t.Fatalf("insert run_server %d: %v", i, err)
		}
	}
	if err := os.MkdirAll(f.svc.ArtifactsDir(runID), 0o700); err != nil {
		t.Fatal(err)
	}
	return runID
}

func testCatalog(check string, ids ...string) *tasks.Catalog {
	ctrls := make([]tasks.CatalogControl, len(ids))
	for i, id := range ids {
		ctrls[i] = tasks.CatalogControl{ID: id, Title: "Title " + id}
	}
	cat, err := (&tasks.Catalog{
		Format:   tasks.EvidenceFormat,
		Check:    check,
		Revision: 1,
		Controls: ctrls,
	}).Validate()
	if err != nil {
		panic(err)
	}
	return cat
}

type storedReport struct {
	id       int64
	status   string
	reason   string
	detail   string
	platform string
	sha256   string
	size     int
	obsCount int
}

func queryReport(t *testing.T, db *sql.DB, runID, serverID int64) (storedReport, bool) {
	t.Helper()
	var r storedReport
	err := db.QueryRow(`SELECT id, status, reason, detail, platform, sha256, size_bytes
		FROM evidence_reports WHERE run_id = ? AND server_id = ?`, runID, serverID).Scan(
		&r.id, &r.status, &r.reason, &r.detail, &r.platform, &r.sha256, &r.size)
	if errors.Is(err, sql.ErrNoRows) {
		return storedReport{}, false
	}
	if err != nil {
		t.Fatalf("query report: %v", err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM control_observations WHERE report_id = ?`, r.id).Scan(&r.obsCount); err != nil {
		t.Fatalf("count observations: %v", err)
	}
	return r, true
}

func countReports(t *testing.T, db *sql.DB, runID int64) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM evidence_reports WHERE run_id = ?`, runID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func writeFindingsFile(t *testing.T, svc *Service, runID int64, serverName, body string) string {
	t.Helper()
	p := filepath.Join(svc.ArtifactsDir(runID), EvidenceArtifactsDir, serverName+".json")
	if err := writeFile(p, body); err != nil {
		t.Fatal(err)
	}
	return p
}

func findingsJSON(check, host, observed string) string {
	b, _ := json.Marshal(map[string]any{
		"format":   tasks.EvidenceFormat,
		"check":    check,
		"revision": 1,
		"host":     host,
		"platform": map[string]string{"distribution": "Debian", "version": "12"},
		"controls": []map[string]string{
			{"id": "c1", "outcome": OutcomeMet, "observed": observed, "expected": "ok"},
		},
	})
	return string(b)
}

func evidenceContainsMarker(t *testing.T, db *sql.DB, marker string) bool {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM evidence_reports
		WHERE instr(reason, ?) > 0 OR instr(detail, ?) > 0 OR instr(check_id, ?) > 0
		OR instr(platform, ?) > 0 OR instr(server_name, ?) > 0`,
		marker, marker, marker, marker, marker).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n > 0 {
		return true
	}
	if err := db.QueryRow(`SELECT count(*) FROM control_observations
		WHERE instr(control_id, ?) > 0 OR instr(observed, ?) > 0 OR instr(expected, ?) > 0`,
		marker, marker, marker).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

func mkfifoOrSkip(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		if errors.Is(err, syscall.ENOSYS) || errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.ENOTSUP) {
			t.Skipf("FIFOs not supported: %v", err)
		}
		t.Fatal(err)
	}
}

func TestIngestFindingsCoreAndFilesystemGuards(t *testing.T) {
	ctx := context.Background()

	t.Run("valid", func(t *testing.T) {
		f := newFixture(t)
		tid := seedEvidenceTask(t, f, "chk-valid", map[int]*tasks.Catalog{1: testCatalog("chk", "c1", "c2")})
		rid := seedFinishedRun(t, f, seededRunOpts{
			taskID:      sql.NullInt64{Int64: tid, Valid: true},
			taskVersion: sql.NullInt64{Int64: 1, Valid: true},
			status:      StatusSucceeded,
			servers:     []seededRunServer{{1, "web-1", ResultOK}},
		})
		writeFindingsFile(t, f.svc, rid, "web-1", findingsJSON("chk", "web-1", "seen"))
		if err := f.svc.ingestFindings(ctx, rid, nil, true); err != nil {
			t.Fatalf("ingestFindings: %v", err)
		}
		rep, ok := queryReport(t, f.db.DB(), rid, 1)
		if !ok || rep.status != ReportStatusAccepted || rep.reason != "" || rep.obsCount != 1 || rep.sha256 == "" || rep.size == 0 {
			t.Fatalf("unexpected report: ok=%v %+v", ok, rep)
		}
	})

	t.Run("missing file", func(t *testing.T) {
		f := newFixture(t)
		tid := seedEvidenceTask(t, f, "chk-miss", map[int]*tasks.Catalog{1: testCatalog("chk", "c1")})
		rid := seedFinishedRun(t, f, seededRunOpts{
			taskID:      sql.NullInt64{Int64: tid, Valid: true},
			taskVersion: sql.NullInt64{Int64: 1, Valid: true},
			status:      StatusSucceeded,
			servers:     []seededRunServer{{1, "web-1", ResultOK}},
		})
		if err := f.svc.ingestFindings(ctx, rid, nil, true); err != nil {
			t.Fatalf("ingestFindings: %v", err)
		}
		rep, ok := queryReport(t, f.db.DB(), rid, 1)
		if !ok || rep.status != ReportStatusMissing || rep.reason != "" || rep.obsCount != 0 {
			t.Fatalf("unexpected report: ok=%v %+v", ok, rep)
		}
	})

	t.Run("symlink outside run folder", func(t *testing.T) {
		f := newFixture(t)
		tid := seedEvidenceTask(t, f, "chk-link-out", map[int]*tasks.Catalog{1: testCatalog("chk", "c1")})
		rid := seedFinishedRun(t, f, seededRunOpts{
			taskID:      sql.NullInt64{Int64: tid, Valid: true},
			taskVersion: sql.NullInt64{Int64: 1, Valid: true},
			status:      StatusSucceeded,
			servers:     []seededRunServer{{1, "web-1", ResultOK}},
		})
		const marker = "OUTSIDE_SECRET_MARKER_991"
		outside := filepath.Join(t.TempDir(), "outside.json")
		if err := os.WriteFile(outside, []byte(findingsJSON("chk", "web-1", marker)), 0o600); err != nil {
			t.Fatal(err)
		}
		evDir := filepath.Join(f.svc.ArtifactsDir(rid), EvidenceArtifactsDir)
		if err := os.MkdirAll(evDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(evDir, "web-1.json")); err != nil {
			t.Fatal(err)
		}
		if err := f.svc.ingestFindings(ctx, rid, nil, true); err != nil {
			t.Fatalf("ingestFindings: %v", err)
		}
		rep, ok := queryReport(t, f.db.DB(), rid, 1)
		if !ok || rep.status != ReportStatusRejected || rep.reason != ReasonNotAFile || rep.obsCount != 0 {
			t.Fatalf("unexpected report: ok=%v %+v", ok, rep)
		}
		if evidenceContainsMarker(t, f.db.DB(), marker) {
			t.Fatal("marker from outside symlink target leaked into evidence tables")
		}
	})

	t.Run("symlink inside run folder", func(t *testing.T) {
		f := newFixture(t)
		tid := seedEvidenceTask(t, f, "chk-link-in", map[int]*tasks.Catalog{1: testCatalog("chk", "c1")})
		rid := seedFinishedRun(t, f, seededRunOpts{
			taskID:      sql.NullInt64{Int64: tid, Valid: true},
			taskVersion: sql.NullInt64{Int64: 1, Valid: true},
			status:      StatusSucceeded,
			servers:     []seededRunServer{{1, "web-1", ResultOK}},
		})
		target := filepath.Join(f.svc.ArtifactsDir(rid), "real.json")
		if err := writeFile(target, findingsJSON("chk", "web-1", "seen")); err != nil {
			t.Fatal(err)
		}
		evDir := filepath.Join(f.svc.ArtifactsDir(rid), EvidenceArtifactsDir)
		if err := os.MkdirAll(evDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../real.json", filepath.Join(evDir, "web-1.json")); err != nil {
			t.Fatal(err)
		}
		if err := f.svc.ingestFindings(ctx, rid, nil, true); err != nil {
			t.Fatalf("ingestFindings: %v", err)
		}
		rep, ok := queryReport(t, f.db.DB(), rid, 1)
		if !ok || rep.status != ReportStatusRejected || rep.reason != ReasonNotAFile || rep.obsCount != 0 {
			t.Fatalf("unexpected report: ok=%v %+v", ok, rep)
		}
	})

	t.Run("fifo in file place", func(t *testing.T) {
		f := newFixture(t)
		tid := seedEvidenceTask(t, f, "chk-fifo", map[int]*tasks.Catalog{1: testCatalog("chk", "c1")})
		rid := seedFinishedRun(t, f, seededRunOpts{
			taskID:      sql.NullInt64{Int64: tid, Valid: true},
			taskVersion: sql.NullInt64{Int64: 1, Valid: true},
			status:      StatusSucceeded,
			servers:     []seededRunServer{{1, "web-1", ResultOK}},
		})
		p := filepath.Join(f.svc.ArtifactsDir(rid), EvidenceArtifactsDir, "web-1.json")
		mkfifoOrSkip(t, p)
		done(t, "ingestFindings FIFO", func() {
			if err := f.svc.ingestFindings(ctx, rid, nil, true); err != nil {
				t.Errorf("ingestFindings: %v", err)
			}
		})
		rep, ok := queryReport(t, f.db.DB(), rid, 1)
		if !ok || rep.status != ReportStatusRejected || rep.reason != ReasonNotAFile || rep.obsCount != 0 {
			t.Fatalf("unexpected report: ok=%v %+v", ok, rep)
		}
	})

	t.Run("folder in file place", func(t *testing.T) {
		f := newFixture(t)
		tid := seedEvidenceTask(t, f, "chk-dir", map[int]*tasks.Catalog{1: testCatalog("chk", "c1")})
		rid := seedFinishedRun(t, f, seededRunOpts{
			taskID:      sql.NullInt64{Int64: tid, Valid: true},
			taskVersion: sql.NullInt64{Int64: 1, Valid: true},
			status:      StatusSucceeded,
			servers:     []seededRunServer{{1, "web-1", ResultOK}},
		})
		if err := os.MkdirAll(filepath.Join(f.svc.ArtifactsDir(rid), EvidenceArtifactsDir, "web-1.json"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := f.svc.ingestFindings(ctx, rid, nil, true); err != nil {
			t.Fatalf("ingestFindings: %v", err)
		}
		rep, ok := queryReport(t, f.db.DB(), rid, 1)
		if !ok || rep.status != ReportStatusRejected || rep.reason != ReasonNotAFile || rep.obsCount != 0 {
			t.Fatalf("unexpected report: ok=%v %+v", ok, rep)
		}
	})

	t.Run("symlink in place of mangest-evidence folder", func(t *testing.T) {
		f := newFixture(t)
		tid := seedEvidenceTask(t, f, "chk-evdir-link", map[int]*tasks.Catalog{1: testCatalog("chk", "c1")})
		rid := seedFinishedRun(t, f, seededRunOpts{
			taskID:      sql.NullInt64{Int64: tid, Valid: true},
			taskVersion: sql.NullInt64{Int64: 1, Valid: true},
			status:      StatusSucceeded,
			servers:     []seededRunServer{{1, "web-1", ResultOK}},
		})
		outside := t.TempDir()
		if err := os.WriteFile(filepath.Join(outside, "web-1.json"), []byte(findingsJSON("chk", "web-1", "seen")), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(f.svc.ArtifactsDir(rid), EvidenceArtifactsDir)); err != nil {
			t.Fatal(err)
		}
		if err := f.svc.ingestFindings(ctx, rid, nil, true); err != nil {
			t.Fatalf("ingestFindings: %v", err)
		}
		rep, ok := queryReport(t, f.db.DB(), rid, 1)
		if !ok || rep.status != ReportStatusRejected || rep.reason != ReasonNotAFile || rep.obsCount != 0 {
			t.Fatalf("unexpected report: ok=%v %+v", ok, rep)
		}
	})
}

func TestIngestFindingsSizeLimitsAndSecrets(t *testing.T) {
	ctx := context.Background()

	for _, limit := range []int64{DefaultEvidenceMaxBytes, MinEvidenceMaxBytes} {
		t.Run(fmt.Sprintf("limit_%d_exact_and_plus_one", limit), func(t *testing.T) {
			f := newFixture(t)
			svc, err := New(f.db.DB(), Config{
				DataDir:          f.data,
				KnownHostsFile:   filepath.Join(f.data, "known_hosts"),
				Source:           f.repos,
				EvidenceMaxBytes: limit,
			})
			if err != nil {
				t.Fatal(err)
			}
			tid := seedEvidenceTask(t, f, "chk-size", map[int]*tasks.Catalog{1: testCatalog("chk", "c1")})
			rid := seedFinishedRun(t, f, seededRunOpts{
				taskID:      sql.NullInt64{Int64: tid, Valid: true},
				taskVersion: sql.NullInt64{Int64: 1, Valid: true},
				status:      StatusSucceeded,
				servers:     []seededRunServer{{1, "web-1", ResultOK}, {2, "web-2", ResultOK}},
			})
			base := findingsJSON("chk", "web-1", "ok")
			exact := base + strings.Repeat(" ", int(limit)-len(base))
			writeFindingsFile(t, svc, rid, "web-1", exact)

			base2 := findingsJSON("chk", "web-2", "ok")
			over := base2 + strings.Repeat(" ", int(limit)+1-len(base2))
			writeFindingsFile(t, svc, rid, "web-2", over)

			if err := svc.ingestFindings(ctx, rid, nil, true); err != nil {
				t.Fatalf("ingestFindings: %v", err)
			}
			r1, ok1 := queryReport(t, f.db.DB(), rid, 1)
			if !ok1 || r1.status != ReportStatusAccepted || r1.obsCount != 1 {
				t.Errorf("exact limit: ok=%v %+v", ok1, r1)
			}
			r2, ok2 := queryReport(t, f.db.DB(), rid, 2)
			if !ok2 || r2.status != ReportStatusRejected || r2.reason != ReasonTooLarge || r2.obsCount != 0 {
				t.Errorf("limit+1: ok=%v %+v", ok2, r2)
			}
		})
	}

	t.Run("hidden value in observed", func(t *testing.T) {
		f := newFixture(t)
		tid := seedEvidenceTask(t, f, "chk-secret", map[int]*tasks.Catalog{1: testCatalog("chk", "c1")})
		rid := seedFinishedRun(t, f, seededRunOpts{
			taskID:      sql.NullInt64{Int64: tid, Valid: true},
			taskVersion: sql.NullInt64{Int64: 1, Valid: true},
			status:      StatusSucceeded,
			servers:     []seededRunServer{{1, "web-1", ResultOK}},
		})
		const secret = "super-secret-value-8842"
		writeFindingsFile(t, f.svc, rid, "web-1", findingsJSON("chk", "web-1", "token="+secret))
		hider := newValueHider([]string{secret})
		if err := f.svc.ingestFindings(ctx, rid, hider, true); err != nil {
			t.Fatalf("ingestFindings: %v", err)
		}
		rep, ok := queryReport(t, f.db.DB(), rid, 1)
		if !ok || rep.status != ReportStatusRejected || rep.reason != ReasonContainsSecret || rep.obsCount != 0 {
			t.Fatalf("unexpected report: ok=%v %+v", ok, rep)
		}
		if evidenceContainsMarker(t, f.db.DB(), secret) {
			t.Fatal("secret leaked into evidence tables")
		}
	})

	t.Run("private key block in observed", func(t *testing.T) {
		f := newFixture(t)
		tid := seedEvidenceTask(t, f, "chk-key", map[int]*tasks.Catalog{1: testCatalog("chk", "c1")})
		rid := seedFinishedRun(t, f, seededRunOpts{
			taskID:      sql.NullInt64{Int64: tid, Valid: true},
			taskVersion: sql.NullInt64{Int64: 1, Valid: true},
			status:      StatusSucceeded,
			servers:     []seededRunServer{{1, "web-1", ResultOK}},
		})
		keyText := "-----BEGIN PRIVATE KEY-----abc-----END PRIVATE KEY-----"
		writeFindingsFile(t, f.svc, rid, "web-1", findingsJSON("chk", "web-1", keyText))
		if err := f.svc.ingestFindings(ctx, rid, nil, true); err != nil {
			t.Fatalf("ingestFindings: %v", err)
		}
		rep, ok := queryReport(t, f.db.DB(), rid, 1)
		if !ok || rep.status != ReportStatusRejected || rep.reason != ReasonContainsSecret || rep.obsCount != 0 {
			t.Fatalf("unexpected report: ok=%v %+v", ok, rep)
		}
		if evidenceContainsMarker(t, f.db.DB(), "BEGIN PRIVATE KEY") {
			t.Fatal("private key block leaked into evidence tables")
		}
	})
}

func TestIngestFindingsRunAndServerEligibility(t *testing.T) {
	ctx := context.Background()

	for _, tc := range []struct {
		name         string
		status       string
		reason       sql.NullString
		secretsKnown bool
	}{
		{"cancelled", StatusCancelled, sql.NullString{String: ReasonCancelled, Valid: true}, true},
		{"timed_out", StatusTimedOut, sql.NullString{String: ReasonTimedOut, Valid: true}, true},
		{"ansible_error", StatusFailed, sql.NullString{String: ReasonAnsibleError, Valid: true}, true},
		{"cancelled secretsKnown false", StatusCancelled, sql.NullString{String: ReasonCancelled, Valid: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			tid := seedEvidenceTask(t, f, "chk-inc", map[int]*tasks.Catalog{1: testCatalog("chk", "c1")})
			rid := seedFinishedRun(t, f, seededRunOpts{
				taskID:      sql.NullInt64{Int64: tid, Valid: true},
				taskVersion: sql.NullInt64{Int64: 1, Valid: true},
				status:      tc.status,
				reason:      tc.reason,
				servers:     []seededRunServer{{1, "web-1", ResultStopped}},
			})
			mkfifoOrSkip(t, filepath.Join(f.svc.ArtifactsDir(rid), EvidenceArtifactsDir, "web-1.json"))
			done(t, tc.name, func() {
				if err := f.svc.ingestFindings(ctx, rid, nil, tc.secretsKnown); err != nil {
					t.Errorf("ingestFindings: %v", err)
				}
			})
			rep, ok := queryReport(t, f.db.DB(), rid, 1)
			if !ok || rep.status != ReportStatusRejected || rep.reason != ReasonRunIncomplete || rep.obsCount != 0 {
				t.Fatalf("unexpected report: ok=%v %+v", ok, rep)
			}
		})
	}

	t.Run("secretsKnown false on completed run reads nothing and stores no row", func(t *testing.T) {
		f := newFixture(t)
		tid := seedEvidenceTask(t, f, "chk-nosec", map[int]*tasks.Catalog{1: testCatalog("chk", "c1")})
		rid := seedFinishedRun(t, f, seededRunOpts{
			taskID:      sql.NullInt64{Int64: tid, Valid: true},
			taskVersion: sql.NullInt64{Int64: 1, Valid: true},
			status:      StatusSucceeded,
			servers:     []seededRunServer{{1, "web-1", ResultOK}},
		})
		mkfifoOrSkip(t, filepath.Join(f.svc.ArtifactsDir(rid), EvidenceArtifactsDir, "web-1.json"))
		done(t, "secretsKnown false completed", func() {
			if err := f.svc.ingestFindings(ctx, rid, nil, false); err != nil {
				t.Errorf("ingestFindings: %v", err)
			}
		})
		if n := countReports(t, f.db.DB(), rid); n != 0 {
			t.Fatalf("got %d reports, want 0", n)
		}
	})

	t.Run("not_targeted and unreachable ignored", func(t *testing.T) {
		f := newFixture(t)
		tid := seedEvidenceTask(t, f, "chk-skip", map[int]*tasks.Catalog{1: testCatalog("chk", "c1")})
		rid := seedFinishedRun(t, f, seededRunOpts{
			taskID:      sql.NullInt64{Int64: tid, Valid: true},
			taskVersion: sql.NullInt64{Int64: 1, Valid: true},
			status:      StatusFailed,
			servers: []seededRunServer{
				{1, "web-1", ResultNotTargeted},
				{2, "web-2", ResultUnreachable},
			},
		})
		writeFindingsFile(t, f.svc, rid, "web-1", findingsJSON("chk", "web-1", "seen"))
		writeFindingsFile(t, f.svc, rid, "web-2", findingsJSON("chk", "web-2", "seen"))
		if err := f.svc.ingestFindings(ctx, rid, nil, true); err != nil {
			t.Fatalf("ingestFindings: %v", err)
		}
		if n := countReports(t, f.db.DB(), rid); n != 0 {
			t.Fatalf("got %d reports, want 0", n)
		}
	})

	t.Run("custom run and task without catalog produce no rows", func(t *testing.T) {
		f := newFixture(t)
		customRun := seedFinishedRun(t, f, seededRunOpts{
			status:  StatusSucceeded,
			servers: []seededRunServer{{1, "web-1", ResultOK}},
		})
		writeFindingsFile(t, f.svc, customRun, "web-1", findingsJSON("chk", "web-1", "seen"))
		if err := f.svc.ingestFindings(ctx, customRun, nil, true); err != nil {
			t.Fatalf("custom run: %v", err)
		}
		if n := countReports(t, f.db.DB(), customRun); n != 0 {
			t.Fatalf("custom run got %d reports, want 0", n)
		}

		noCatTask := seedEvidenceTask(t, f, "chk-nocat", map[int]*tasks.Catalog{1: nil})
		noCatRun := seedFinishedRun(t, f, seededRunOpts{
			taskID:      sql.NullInt64{Int64: noCatTask, Valid: true},
			taskVersion: sql.NullInt64{Int64: 1, Valid: true},
			status:      StatusSucceeded,
			servers:     []seededRunServer{{1, "web-1", ResultOK}},
		})
		writeFindingsFile(t, f.svc, noCatRun, "web-1", findingsJSON("chk", "web-1", "seen"))
		if err := f.svc.ingestFindings(ctx, noCatRun, nil, true); err != nil {
			t.Fatalf("no-catalog run: %v", err)
		}
		if n := countReports(t, f.db.DB(), noCatRun); n != 0 {
			t.Fatalf("no-catalog run got %d reports, want 0", n)
		}
	})

	t.Run("uses run task_version catalog not newest", func(t *testing.T) {
		f := newFixture(t)
		tid := seedEvidenceTask(t, f, "chk-ver", map[int]*tasks.Catalog{
			1: testCatalog("check-v1", "c1"),
			2: testCatalog("check-v2", "c2"),
		})
		rid := seedFinishedRun(t, f, seededRunOpts{
			taskID:      sql.NullInt64{Int64: tid, Valid: true},
			taskVersion: sql.NullInt64{Int64: 1, Valid: true},
			status:      StatusSucceeded,
			servers:     []seededRunServer{{1, "web-1", ResultOK}},
		})
		writeFindingsFile(t, f.svc, rid, "web-1", findingsJSON("check-v1", "web-1", "ok"))
		if err := f.svc.ingestFindings(ctx, rid, nil, true); err != nil {
			t.Fatalf("ingestFindings: %v", err)
		}
		rep, ok := queryReport(t, f.db.DB(), rid, 1)
		if !ok || rep.status != ReportStatusAccepted || rep.obsCount != 1 {
			t.Fatalf("unexpected report: ok=%v %+v", ok, rep)
		}
	})

	t.Run("unsafe server names rejected without opening", func(t *testing.T) {
		f := newFixture(t)
		tid := seedEvidenceTask(t, f, "chk-names", map[int]*tasks.Catalog{1: testCatalog("chk", "c1")})
		rid := seedFinishedRun(t, f, seededRunOpts{
			taskID:      sql.NullInt64{Int64: tid, Valid: true},
			taskVersion: sql.NullInt64{Int64: 1, Valid: true},
			status:      StatusSucceeded,
			servers: []seededRunServer{
				{1, "../x", ResultOK},
				{2, "a/b", ResultOK},
				{3, ".", ResultOK},
				{4, "", ResultOK},
			},
		})
		if err := f.svc.ingestFindings(ctx, rid, nil, true); err != nil {
			t.Fatalf("ingestFindings: %v", err)
		}
		for _, sid := range []int64{1, 2, 3, 4} {
			rep, ok := queryReport(t, f.db.DB(), rid, sid)
			if !ok || rep.status != ReportStatusRejected || rep.reason != ReasonNotAFile {
				t.Errorf("server %d: ok=%v %+v", sid, ok, rep)
			}
		}
	})

	t.Run("idempotent second call and independent servers", func(t *testing.T) {
		f := newFixture(t)
		tid := seedEvidenceTask(t, f, "chk-two", map[int]*tasks.Catalog{1: testCatalog("chk", "c1")})
		rid := seedFinishedRun(t, f, seededRunOpts{
			taskID:      sql.NullInt64{Int64: tid, Valid: true},
			taskVersion: sql.NullInt64{Int64: 1, Valid: true},
			status:      StatusFailed,
			servers: []seededRunServer{
				{1, "web-1", ResultFailed},
				{2, "web-2", ResultOK},
			},
		})
		writeFindingsFile(t, f.svc, rid, "web-1", findingsJSON("chk", "web-1", "ok"))
		writeFindingsFile(t, f.svc, rid, "web-2", "{not json")
		if err := f.svc.ingestFindings(ctx, rid, nil, true); err != nil {
			t.Fatalf("first ingestFindings: %v", err)
		}
		if err := f.svc.ingestFindings(ctx, rid, nil, true); err != nil {
			t.Fatalf("second ingestFindings: %v", err)
		}
		r1, ok1 := queryReport(t, f.db.DB(), rid, 1)
		r2, ok2 := queryReport(t, f.db.DB(), rid, 2)
		if !ok1 || r1.status != ReportStatusAccepted || r1.obsCount != 1 {
			t.Errorf("server 1: ok=%v %+v", ok1, r1)
		}
		if !ok2 || r2.status != ReportStatusRejected || r2.reason != ReasonNotValidJSON || r2.obsCount != 0 {
			t.Errorf("server 2: ok=%v %+v", ok2, r2)
		}
	})
}

func TestIngestFindingsNeverChangesRunOrRunServers(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	tid := seedEvidenceTask(t, f, "chk-snap", map[int]*tasks.Catalog{1: testCatalog("chk", "c1")})
	rid := seedFinishedRun(t, f, seededRunOpts{
		taskID:      sql.NullInt64{Int64: tid, Valid: true},
		taskVersion: sql.NullInt64{Int64: 1, Valid: true},
		status:      StatusFailed,
		reason:      sql.NullString{String: ReasonServerFailed, Valid: true},
		servers: []seededRunServer{
			{1, "web-1", ResultOK},
			{2, "web-2", ResultFailed},
			{3, "web-3", ResultChanged},
		},
	})
	writeFindingsFile(t, f.svc, rid, "web-1", findingsJSON("chk", "web-1", "ok"))
	writeFindingsFile(t, f.svc, rid, "web-2", "{bad json")
	// web-3 is missing.

	beforeRun, err := f.svc.Get(ctx, rid)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.svc.ingestFindings(ctx, rid, nil, true); err != nil {
		t.Fatalf("ingestFindings: %v", err)
	}
	afterRun, err := f.svc.Get(ctx, rid)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(beforeRun, afterRun) {
		t.Fatalf("run changed after ingestFindings:\nbefore: %+v\nafter:  %+v", beforeRun, afterRun)
	}
}
