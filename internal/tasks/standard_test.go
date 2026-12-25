package tasks

import (
	"errors"
	"slices"
	"testing"
)

// docs/api-slice-8.md, "Mark": only a task with pins; beside the task, not
// in its version; one event per change, none for a retry.
func TestSetStandard(t *testing.T) {
	f := newFixture(t)
	task := f.create(t, "Security updates")
	if task.Standard {
		t.Fatal("a new task is a standard")
	}

	if _, err := f.svc.SetStandard(f.ctx, 1, task.ID, true); !errors.Is(err, ErrStandardNeedsPins) {
		t.Fatalf("marking a task with no pins: %v, want ErrStandardNeedsPins", err)
	}
	if _, err := f.svc.SetPins(f.ctx, 1, task.ID, []PinInput{{EnvironmentID: 1, GroupName: "web"}}); err != nil {
		t.Fatal(err)
	}
	before := len(f.actions(t))

	got, err := f.svc.SetStandard(f.ctx, 1, task.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Standard || got.Version != task.Version {
		t.Errorf("after marking: standard %v, version %d (was %d)", got.Standard, got.Version, task.Version)
	}
	if again, err := f.svc.Get(f.ctx, 1, task.ID); err != nil || !again.Standard {
		t.Errorf("read back: standard %v, err %v", again.Standard, err)
	}
	if list, err := f.svc.List(f.ctx, 1, Filter{}); err != nil || len(list) != 1 || !list[0].Standard {
		t.Errorf("listed: %+v, err %v", list, err)
	}
	if n := versionCount(t, f, task.ID); n != 1 {
		t.Errorf("%d versions after marking, want 1", n)
	}

	// A retry with the same value changes nothing and records nothing.
	if _, err := f.svc.SetStandard(f.ctx, 1, task.ID, true); err != nil {
		t.Fatal(err)
	}
	acts := f.actions(t)[before:]
	if !slices.Equal(acts, []string{"task.standard_updated"}) {
		t.Errorf("events after marking twice: %v", acts)
	}
	var changes string
	if err := f.db.QueryRow(`SELECT changes_json FROM audit_events WHERE action = 'task.standard_updated'`).Scan(&changes); err != nil {
		t.Fatal(err)
	}
	if changes != `{"standard":[false,true]}` {
		t.Errorf("changes %s", changes)
	}

	// Unmarking needs no pins.
	if _, err := f.svc.SetPins(f.ctx, 1, task.ID, []PinInput{}); err != nil {
		t.Fatal(err)
	}
	if got, err := f.svc.SetStandard(f.ctx, 1, task.ID, false); err != nil || got.Standard {
		t.Errorf("unmarking: standard %v, err %v", got.Standard, err)
	}

	if _, err := f.svc.SetStandard(f.ctx, 1, 999, true); !errors.Is(err, ErrNotFound) {
		t.Errorf("another project's or no task: %v", err)
	}
}

func TestSetStandardArchived(t *testing.T) {
	f := newFixture(t)
	task := f.create(t, "Old check")
	if _, err := f.svc.SetPins(f.ctx, 1, task.ID, []PinInput{{EnvironmentID: 1, GroupName: "web"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SetArchived(f.ctx, 1, task.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SetStandard(f.ctx, 1, task.ID, true); !errors.Is(err, ErrArchived) {
		t.Errorf("marking an archived task: %v, want ErrArchived", err)
	}
	// A standard archived afterwards can still be unmarked.
	if _, err := f.svc.SetArchived(f.ctx, 1, task.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SetStandard(f.ctx, 1, task.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SetArchived(f.ctx, 1, task.ID, true); err != nil {
		t.Fatal(err)
	}
	if got, err := f.svc.SetStandard(f.ctx, 1, task.ID, false); err != nil || got.Standard {
		t.Errorf("unmarking an archived task: standard %v, err %v", got.Standard, err)
	}
}

// A copy is not a standard.
func TestCopyIsNotAStandard(t *testing.T) {
	f := newFixture(t)
	task := f.create(t, "Clock in sync")
	if _, err := f.svc.SetPins(f.ctx, 1, task.ID, []PinInput{{EnvironmentID: 1, GroupName: "web"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SetStandard(f.ctx, 1, task.ID, true); err != nil {
		t.Fatal(err)
	}
	cp, err := f.svc.Copy(f.ctx, 1, task.ID, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if cp.Standard {
		t.Error("the copy is a standard")
	}
}

func versionCount(t *testing.T, f fixture, task int64) int {
	t.Helper()
	var n int
	if err := f.db.QueryRow(`SELECT count(*) FROM task_versions WHERE task_id = ?`, task).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
