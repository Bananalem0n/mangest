package schedules

import (
	"testing"
	"time"
)

func mustZone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// The cron_expr is read in the schedule's time zone.
func TestNextInTimeZone(t *testing.T) {
	t.Parallel()
	c, err := ParseCron("0 2 * * *")
	if err != nil {
		t.Fatal(err)
	}
	// 02:00 in Jakarta (UTC+7, no daylight saving) is 19:00 UTC the day before.
	got, err := c.NextIn(time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC), mustZone(t, "Asia/Jakarta"))
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 12, 12, 19, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("NextIn = %s, want %s", got.UTC().Format(time.RFC3339), want.Format(time.RFC3339))
	}
}

// A daily start keeps its local time across a daylight-saving change.
func TestNextInAcrossDaylightSaving(t *testing.T) {
	t.Parallel()
	berlin := mustZone(t, "Europe/Berlin")
	c, err := ParseCron("0 9 * * *")
	if err != nil {
		t.Fatal(err)
	}
	// Clocks in Berlin go from 02:00 CET to 03:00 CEST on 2027-03-28.
	at := time.Date(2027, 3, 26, 12, 0, 0, 0, time.UTC)
	want := []time.Time{
		time.Date(2027, 3, 27, 8, 0, 0, 0, time.UTC), // 09:00 CET
		time.Date(2027, 3, 28, 7, 0, 0, 0, time.UTC), // 09:00 CEST
		time.Date(2027, 3, 29, 7, 0, 0, 0, time.UTC),
	}
	for i, w := range want {
		got, err := c.NextIn(at, berlin)
		if err != nil {
			t.Fatal(err)
		}
		if !got.Equal(w) {
			t.Errorf("start %d = %s, want %s", i, got.UTC().Format(time.RFC3339), w.Format(time.RFC3339))
		}
		at = got
	}

	// Back from CEST to CET on 2027-10-31: 09:00 is 07:00 UTC, then 08:00.
	got, err := c.NextIn(time.Date(2027, 10, 30, 12, 0, 0, 0, time.UTC), berlin)
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2027, 10, 31, 8, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("after the change back: %s, want %s", got.UTC().Format(time.RFC3339), want.Format(time.RFC3339))
	}
}

// ASSUMPTION (not ruled): a local time the clocks skip does not exist that
// day, so the start is skipped that day; an hour the clocks repeat starts
// once.
func TestNextInSkippedAndRepeatedHours(t *testing.T) {
	t.Parallel()
	berlin := mustZone(t, "Europe/Berlin")
	c, err := ParseCron("30 2 * * *")
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.NextIn(time.Date(2027, 3, 27, 12, 0, 0, 0, time.UTC), berlin)
	if err != nil {
		t.Fatal(err)
	}
	// 02:30 does not exist on 2027-03-28; the next is 02:30 CEST on the 29th.
	if want := time.Date(2027, 3, 29, 0, 30, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("over the skipped hour: %s, want %s", got.UTC().Format(time.RFC3339), want.Format(time.RFC3339))
	}

	// 02:30 happens twice on 2027-10-31; it starts once that day.
	first, err := c.NextIn(time.Date(2027, 10, 30, 12, 0, 0, 0, time.UTC), berlin)
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.NextIn(first, berlin)
	if err != nil {
		t.Fatal(err)
	}
	if first.In(berlin).Day() != 31 || second.In(berlin).Day() != 1 {
		t.Errorf("over the repeated hour: %s then %s, want one start on the 31st", first.In(berlin), second.In(berlin))
	}
}
