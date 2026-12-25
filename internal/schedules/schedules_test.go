package schedules

import (
	"context"
	"errors"
	"testing"
	"time"

	"mangest/internal/audit"
	"mangest/internal/store"
)

func TestParseCronAndNext(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 10, 14, 30, 45, 0, time.UTC)

	cases := []struct {
		expr string
		want time.Time
	}{
		{"@hourly", time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC)},
		{"@daily", time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)},
		{"*/15 * * * *", time.Date(2026, 12, 10, 14, 45, 0, 0, time.UTC)},
		{"0 2 * * *", time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC)},
		{"0 9 * * 1-5", time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)}, // Fri Dec 11
		{"0 0 29 2 *", time.Date(2028, 2, 29, 0, 0, 0, 0, time.UTC)},   // Next leap year
	}
	for _, tc := range cases {
		c, err := ParseCron(tc.expr)
		if err != nil {
			t.Fatalf("ParseCron(%q): %v", tc.expr, err)
		}
		got, err := c.Next(base)
		if err != nil {
			t.Fatalf("Next(%q): %v", tc.expr, err)
		}
		if !got.Equal(tc.want) {
			t.Errorf("Next(%q) = %s, want %s", tc.expr, got.Format(time.RFC3339), tc.want.Format(time.RFC3339))
		}
	}

	for _, bad := range []string{"", "0 0 * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * * 13 *", "* * * * 8", "*/0 * * * *"} {
		if _, err := ParseCron(bad); err == nil {
			t.Errorf("ParseCron(%q) unexpectedly succeeded", bad)
		}
	}
}

func TestScheduleLifecycleAndTick(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	db := st.DB()

	const ts = "2026-12-10T01:00:00Z"
	if _, err := db.ExecContext(ctx, `INSERT INTO repositories (id, project_id, name, url, branch, commit_hash, synced_at, created_by, created_at)
		VALUES (1, 1, 'ops', '/tmp/ops', 'main', 'abc', ?, 1, ?)`, ts, ts); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO tasks (id, project_id, repository_id, playbook, slug, name, created_by, created_at, updated_by, updated_at)
		VALUES (1, 1, 1, 'playbooks/backup.yml', 'backup', 'Nightly Backup', 1, ?, 1, ?)`, ts, ts); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO servers (id, project_id, environment_id, name, connection, test_json, created_at)
		VALUES (1, 1, 1, 'local-1', 'local', 'null', ?)`, ts); err != nil {
		t.Fatal(err)
	}

	svc := New(db)
	clock := time.Date(2026, 12, 10, 1, 55, 0, 0, time.UTC)
	svc.now = func() time.Time { return clock }

	// Made by a person: a schedule with no one to run as never starts (Q3).
	sch, err := svc.Create(audit.WithActor(ctx, audit.Actor{UserID: store.AdminUserID, Name: "admin"}), 1, 1, Input{
		Name:      "Nightly 02:00 UTC",
		CronExpr:  "0 2 * * *",
		ServerIDs: []int64{1},
		Values:    map[string]any{"keep_days": 7},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	wantNext := time.Date(2026, 12, 10, 2, 0, 0, 0, time.UTC)
	if sch.NextRunAt == nil || !sch.NextRunAt.Equal(wantNext) {
		t.Fatalf("NextRunAt = %v, want %v", sch.NextRunAt, wantNext)
	}

	var fired int
	svc.SetRunner(func(ctx context.Context, due Schedule) (int64, error) {
		fired++
		return 0, errors.New("simulated runner note")
	})

	// Not due yet at 01:55.
	if err := svc.Tick(ctx); err != nil || fired != 0 {
		t.Fatalf("Tick before due: fired=%d err=%v", fired, err)
	}

	// Advance clock to 02:00 -> fires once and advances next_run_at to Dec 11 02:00.
	clock = time.Date(2026, 12, 10, 2, 0, 5, 0, time.UTC)
	if err := svc.Tick(ctx); err != nil || fired != 1 {
		t.Fatalf("Tick at due: fired=%d err=%v", fired, err)
	}
	// Calling Tick again at the same timestamp must not double-fire.
	if err := svc.Tick(ctx); err != nil || fired != 1 {
		t.Fatalf("second Tick double-fired: fired=%d err=%v", fired, err)
	}

	updated, err := svc.Get(ctx, 1, sch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.LastError != "simulated runner note" {
		t.Errorf("LastError = %q, want simulated runner note", updated.LastError)
	}
	wantTomorrow := time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC)
	if updated.NextRunAt == nil || !updated.NextRunAt.Equal(wantTomorrow) {
		t.Errorf("NextRunAt after firing = %v, want %v", updated.NextRunAt, wantTomorrow)
	}

	// Disable schedule -> NextRunAt becomes nil.
	off := false
	paused, err := svc.Update(ctx, 1, sch.ID, Change{Enabled: &off})
	if err != nil || paused.Enabled || paused.NextRunAt != nil {
		t.Fatalf("pause schedule: %+v, %v", paused, err)
	}
	if err := svc.Delete(ctx, 1, sch.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := svc.Get(ctx, 1, sch.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get after Delete: %v, want ErrNotFound", err)
	}
}
