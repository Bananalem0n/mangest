package schedules

import (
	"context"
	"errors"
	"testing"
	"time"

	"mangest/internal/audit"
	"mangest/internal/store"
)

// fixture is a project with task 1 and server 1, a schedule service on a
// clock the test moves, and a runner that counts its calls.
type fixture struct {
	svc   *Service
	db    *store.Store
	clock time.Time
	fired int
	ret   error
	owner context.Context
}

func newFixture(t *testing.T, start time.Time) *fixture {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	db := st.DB()
	const ts = "2026-12-10T01:00:00Z"
	for _, q := range []string{
		`INSERT INTO repositories (id, project_id, name, url, branch, commit_hash, synced_at, created_by, created_at) VALUES (1, 1, 'ops', '/tmp/ops', 'main', 'abc', '` + ts + `', 1, '` + ts + `')`,
		`INSERT INTO tasks (id, project_id, repository_id, playbook, slug, name, created_by, created_at, updated_by, updated_at) VALUES (1, 1, 1, 'playbooks/backup.yml', 'backup', 'Nightly Backup', 1, '` + ts + `', 1, '` + ts + `')`,
		`INSERT INTO servers (id, project_id, environment_id, name, connection, test_json, created_at) VALUES (1, 1, 1, 'local-1', 'local', 'null', '` + ts + `')`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	f := &fixture{svc: New(db), db: st, clock: start}
	f.svc.SetClock(func() time.Time { return f.clock })
	f.svc.SetRunner(func(context.Context, Schedule) (int64, error) {
		f.fired++
		return 0, f.ret
	})
	f.owner = audit.WithActor(ctx, audit.Actor{UserID: store.AdminUserID, Name: "admin"})
	return f
}

func (f *fixture) create(t *testing.T, ctx context.Context, in Input) Schedule {
	t.Helper()
	if in.Name == "" {
		in.Name = "A schedule"
	}
	in.ServerIDs = []int64{1}
	sch, err := f.svc.Create(ctx, 1, 1, in)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return sch
}

func (f *fixture) tick(t *testing.T) {
	t.Helper()
	if err := f.svc.Tick(context.Background()); err != nil {
		t.Fatalf("Tick: %v", err)
	}
}

func (f *fixture) get(t *testing.T, id int64) Schedule {
	t.Helper()
	sch, err := f.svc.Get(context.Background(), 1, id)
	if err != nil {
		t.Fatal(err)
	}
	return sch
}

// events counts the trail's events of action done by mangest itself.
func (f *fixture) events(t *testing.T, action string) int {
	t.Helper()
	var n int
	if err := f.db.DB().QueryRow(`SELECT count(*) FROM audit_events WHERE action = ? AND actor_user_id IS NULL AND actor_name = 'mangest'`, action).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func sameTime(got *time.Time, want string) bool {
	return got != nil && got.Equal(at(want))
}

// Q4: lateness is measured from the latest
// missed start. A weekly Sunday 02:00 schedule found eight days later, when
// the next Sunday's start has passed too, runs that latest start once (it
// is 34 hours late on a week); the older missed start is dropped and no
// skip is recorded.
func TestOnlyTheLatestMissedStartRuns(t *testing.T) {
	t.Parallel()
	f := newFixture(t, at("2026-12-12T10:00:00Z")) // a Saturday
	sch := f.create(t, f.owner, Input{CronExpr: "0 2 * * 0"})
	if !sameTime(sch.NextRunAt, "2026-12-13T02:00:00Z") {
		t.Fatalf("next start = %v", sch.NextRunAt)
	}

	f.clock = at("2026-12-21T12:00:00Z") // mangest was down until the Monday after next
	f.tick(t)
	f.tick(t)
	if f.fired != 1 {
		t.Fatalf("the latest missed start ran %d times, want 1", f.fired)
	}
	got := f.get(t, sch.ID)
	if got.LastSkipAt != nil || got.LastSkipReason != "" {
		t.Errorf("skip = %v %q, want none", got.LastSkipAt, got.LastSkipReason)
	}
	if !sameTime(got.LastRunAt, "2026-12-21T12:00:00Z") || !sameTime(got.NextRunAt, "2026-12-27T02:00:00Z") || !got.Enabled {
		t.Errorf("last %v, next %v (enabled %v), want run now and the next Sunday", got.LastRunAt, got.NextRunAt, got.Enabled)
	}
	if n := f.events(t, "task.schedule_skipped"); n != 0 {
		t.Errorf("task.schedule_skipped: %d events, want none", n)
	}
}

// Q4: an hourly schedule down from 09:59
// to 11:10 missed the 10:00 and 11:00 starts. The latest, 11:00, is 10
// minutes late, less than one period, so it runs once.
func TestHourlyLatestMissedStartRunsOnce(t *testing.T) {
	t.Parallel()
	f := newFixture(t, at("2026-12-12T09:30:00Z"))
	sch := f.create(t, f.owner, Input{CronExpr: "@hourly"})

	f.clock = at("2026-12-12T11:10:00Z")
	f.tick(t)
	f.tick(t)
	if f.fired != 1 {
		t.Fatalf("the 11:00 start, found at 11:10, ran %d times, want 1", f.fired)
	}
	got := f.get(t, sch.ID)
	if got.LastSkipAt != nil || got.LastSkipReason != "" || !sameTime(got.NextRunAt, "2026-12-12T12:00:00Z") {
		t.Errorf("skip %v %q, next %v; want no skip and the next hour", got.LastSkipAt, got.LastSkipReason, got.NextRunAt)
	}
}

// Q4: a daily 02:00 schedule down for 25 hours
// missed the 12th's and the 13th's starts. The 13th's is one hour late on a
// 24-hour period, so it runs once.
func TestDailyDownJustOverADayRunsOnce(t *testing.T) {
	t.Parallel()
	f := newFixture(t, at("2026-12-12T01:00:00Z"))
	sch := f.create(t, f.owner, Input{CronExpr: "0 2 * * *"})

	f.clock = at("2026-12-13T03:00:00Z")
	f.tick(t)
	f.tick(t)
	if f.fired != 1 {
		t.Fatalf("the 13th's start, an hour late, ran %d times, want 1", f.fired)
	}
	got := f.get(t, sch.ID)
	if got.LastSkipAt != nil || !sameTime(got.NextRunAt, "2026-12-14T02:00:00Z") {
		t.Errorf("skip %v, next %v; want no skip and the 14th", got.LastSkipAt, got.NextRunAt)
	}
	if n := f.events(t, "task.schedule_skipped"); n != 0 {
		t.Errorf("task.schedule_skipped: %d events, want none", n)
	}
}

// Q4: a start less than one period late runs, once. This covers an
// hourly start 10 minutes late, and a weekly start 3 days late: Q4 and
// docs/api-slice-7.md measure lateness in the schedule's period, a week.
func TestStartLessThanOnePeriodLateRunsOnce(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, cron, created, found, next string
	}{
		{"hourly, 10 minutes late", "@hourly", "2026-12-12T09:30:00Z", "2026-12-12T10:10:00Z", "2026-12-12T11:00:00Z"},
		{"weekly, 3 days late", "0 2 * * 0", "2026-12-12T10:00:00Z", "2026-12-16T12:00:00Z", "2026-12-20T02:00:00Z"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, at(c.created))
			sch := f.create(t, f.owner, Input{CronExpr: c.cron})

			f.clock = at(c.found)
			f.tick(t)
			f.tick(t)
			if f.fired != 1 {
				t.Fatalf("the late start ran %d times, want 1", f.fired)
			}
			got := f.get(t, sch.ID)
			if got.LastSkipAt != nil || !sameTime(got.LastRunAt, c.found) || !sameTime(got.NextRunAt, c.next) {
				t.Errorf("after the late start: skip %v, last %v, next %v", got.LastSkipAt, got.LastRunAt, got.NextRunAt)
			}
			if n := f.events(t, "task.schedule_skipped"); n != 0 {
				t.Errorf("%d skips recorded, want none", n)
			}
		})
	}
}

// Q3: when the person a schedule runs as may no longer start it, the
// schedule pauses with a plain reason, the pause is in the trail as done by
// mangest, and it does not try again every period.
func TestLostRightsPauseTheSchedule(t *testing.T) {
	t.Parallel()
	f := newFixture(t, at("2026-12-12T09:30:00Z"))
	sch := f.create(t, f.owner, Input{CronExpr: "@hourly"})
	const reason = "Paused because admin may no longer run this task."
	f.ret = &PauseError{Reason: reason}

	f.clock = at("2026-12-12T10:00:05Z")
	f.tick(t)
	got := f.get(t, sch.ID)
	if got.Enabled || got.PausedReason != reason || got.NextRunAt != nil || len(got.NextRuns) != 0 {
		t.Fatalf("after lost rights: enabled %v, reason %q, next %v %v; want paused with the reason", got.Enabled, got.PausedReason, got.NextRunAt, got.NextRuns)
	}
	if got.LastError != "" {
		t.Errorf("last_error = %q, want the reason in paused_reason only", got.LastError)
	}
	if n := f.events(t, "task.schedule_paused"); n != 1 {
		t.Errorf("task.schedule_paused by mangest: %d events, want 1", n)
	}

	f.clock = at("2026-12-12T13:00:05Z")
	f.tick(t)
	if f.fired != 1 {
		t.Errorf("the paused schedule was tried %d times, want 1", f.fired)
	}

	// Turned on again, the reason goes; the next start checks the rights again.
	on := true
	again, err := f.svc.Update(f.owner, 1, sch.ID, Change{Enabled: &on})
	if err != nil {
		t.Fatal(err)
	}
	if !again.Enabled || again.PausedReason != "" || !sameTime(again.NextRunAt, "2026-12-12T14:00:00Z") {
		t.Errorf("turned on again: enabled %v, reason %q, next %v", again.Enabled, again.PausedReason, again.NextRunAt)
	}
}

// Q3: a schedule with no one to run as is paused, never run.
func TestScheduleWithNoMakerIsPaused(t *testing.T) {
	t.Parallel()
	f := newFixture(t, at("2026-12-12T09:30:00Z"))
	sch := f.create(t, context.Background(), Input{CronExpr: "@hourly"}) // no person saved it
	if sch.RunAsUserID != nil || sch.RunAsName != "" {
		t.Fatalf("run as = %v %q, want nobody", sch.RunAsUserID, sch.RunAsName)
	}

	f.clock = at("2026-12-12T10:00:05Z")
	f.tick(t)
	if f.fired != 0 {
		t.Fatalf("a schedule with no maker was started")
	}
	got := f.get(t, sch.ID)
	if got.Enabled || got.PausedReason == "" || got.NextRunAt != nil {
		t.Errorf("schedule with no maker: enabled %v, reason %q, next %v; want paused with a reason", got.Enabled, got.PausedReason, got.NextRunAt)
	}
	if n := f.events(t, "task.schedule_paused"); n != 1 {
		t.Errorf("task.schedule_paused: %d events, want 1", n)
	}
}

// Q3: the schedule names the person it runs as, the one who made it.
func TestScheduleRunsAsItsMaker(t *testing.T) {
	t.Parallel()
	f := newFixture(t, at("2026-12-12T09:30:00Z"))
	sch := f.create(t, f.owner, Input{CronExpr: "@hourly"})
	if sch.RunAsUserID == nil || *sch.RunAsUserID != store.AdminUserID || sch.RunAsName != "admin" {
		t.Errorf("run as = %v %q, want user 1, admin", sch.RunAsUserID, sch.RunAsName)
	}
}

// A start the runner reports as skipped (it waits for approval) is a skip,
// not a start that was tried.
func TestRunnerSkipIsRecordedAsASkip(t *testing.T) {
	t.Parallel()
	f := newFixture(t, at("2026-12-12T09:30:00Z"))
	sch := f.create(t, f.owner, Input{CronExpr: "@hourly"})
	f.ret = &SkipError{Reason: "This start was skipped: the schedule waits for a second person to approve it."}

	f.clock = at("2026-12-12T10:00:05Z")
	f.tick(t)
	got := f.get(t, sch.ID)
	if got.LastRunAt != nil || got.LastError != "" || got.LastSkipReason != f.ret.Error() || !sameTime(got.LastSkipAt, "2026-12-12T10:00:05Z") {
		t.Errorf("after a skipped start: last %v %q, skip %v %q", got.LastRunAt, got.LastError, got.LastSkipAt, got.LastSkipReason)
	}
	if n := f.events(t, "task.schedule_skipped"); n != 1 {
		t.Errorf("task.schedule_skipped: %d events, want 1", n)
	}
}

// A schedule has a time zone; its starts are read in it, and the next
// three are given.
func TestScheduleTimeZone(t *testing.T) {
	t.Parallel()
	f := newFixture(t, at("2026-12-12T10:00:00Z"))
	sch := f.create(t, f.owner, Input{Name: "Nightly in WIB", CronExpr: "0 2 * * *", TimeZone: "Asia/Jakarta"})
	if sch.TimeZone != "Asia/Jakarta" || !sameTime(sch.NextRunAt, "2026-12-12T19:00:00Z") {
		t.Errorf("zone %q, next %v; want Asia/Jakarta, 19:00 UTC", sch.TimeZone, sch.NextRunAt)
	}
	want := []string{"2026-12-12T19:00:00Z", "2026-12-13T19:00:00Z", "2026-12-14T19:00:00Z"}
	if len(sch.NextRuns) != 3 {
		t.Fatalf("next_runs = %v, want 3", sch.NextRuns)
	}
	for i, w := range want {
		if !sch.NextRuns[i].Equal(at(w)) {
			t.Errorf("next_runs[%d] = %s, want %s", i, sch.NextRuns[i].Format(time.RFC3339), w)
		}
	}

	utc := f.create(t, f.owner, Input{CronExpr: "0 2 * * *"})
	if utc.TimeZone != "UTC" || !sameTime(utc.NextRunAt, "2026-12-13T02:00:00Z") {
		t.Errorf("no zone sent: zone %q, next %v; want UTC", utc.TimeZone, utc.NextRunAt)
	}

	for _, bad := range []string{"Mars/Olympus", "Local", "../etc/passwd"} {
		_, err := f.svc.Create(f.owner, 1, 1, Input{Name: "x", CronExpr: "@daily", TimeZone: bad, ServerIDs: []int64{1}})
		var fe *FieldError
		if !errors.As(err, &fe) || fe.Field != "time_zone" {
			t.Errorf("time zone %q: %v, want a validation error on time_zone", bad, err)
		}
	}

	berlin := "Europe/Berlin"
	moved, err := f.svc.Update(f.owner, 1, utc.ID, Change{TimeZone: &berlin})
	if err != nil {
		t.Fatal(err)
	}
	if moved.TimeZone != berlin || !sameTime(moved.NextRunAt, "2026-12-13T01:00:00Z") {
		t.Errorf("moved to Berlin: zone %q, next %v; want 01:00 UTC", moved.TimeZone, moved.NextRunAt)
	}

	off := false
	paused, err := f.svc.Update(f.owner, 1, utc.ID, Change{Enabled: &off})
	if err != nil {
		t.Fatal(err)
	}
	if paused.NextRuns == nil || len(paused.NextRuns) != 0 {
		t.Errorf("paused: next_runs = %#v, want []", paused.NextRuns)
	}
}

// A late start across a daylight-saving change. 09:00 Berlin on
// the day clocks go forward is 23 hours after the day before. Found at
// 08:30 CEST, the latest start is the day before's, 22.5 hours late on a
// 23-hour period: it runs once, and the next start is 09:00 CEST.
func TestLateStartInTimeZone(t *testing.T) {
	t.Parallel()
	f := newFixture(t, at("2027-03-27T06:00:00Z"))
	sch := f.create(t, f.owner, Input{CronExpr: "0 9 * * *", TimeZone: "Europe/Berlin"})
	if !sameTime(sch.NextRunAt, "2027-03-27T08:00:00Z") {
		t.Fatalf("next = %v", sch.NextRunAt)
	}
	f.clock = at("2027-03-28T06:30:00Z")
	f.tick(t)
	if f.fired != 1 {
		t.Errorf("a start 22.5 hours late on a 23-hour period ran %d times, want 1", f.fired)
	}
	if got := f.get(t, sch.ID); got.LastSkipAt != nil || !sameTime(got.NextRunAt, "2027-03-28T07:00:00Z") {
		t.Errorf("skip %v, next = %v, want no skip and 09:00 CEST on the 28th", got.LastSkipAt, got.NextRunAt)
	}
}
