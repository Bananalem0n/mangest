package projects

import (
	"context"
	"errors"
	"testing"

	"mangest/internal/audit"
	"mangest/internal/store"
)

// Engage and release are written with their events, and the stop is
// in the database, so it is there after the store is opened again.
func TestEmergencyStopSurvivesReopen(t *testing.T) {
	ctx := audit.WithActor(context.Background(), audit.Actor{UserID: store.AdminUserID, Name: "admin"})
	dir := t.TempDir()
	st, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	s := New(st.DB(), Config{})
	if _, err := s.EngageStop(ctx, 1, "disk full"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReleaseStop(ctx, 1, "fixed", 0); !errors.Is(err, ErrStopChanged) {
		t.Errorf("release of revision 0 = %v, want ErrStopChanged", err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st, err = store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s = New(st.DB(), Config{})
	p, err := s.Get(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if p.EmergencyStop == nil || p.EmergencyStop.Reason != "disk full" || p.EmergencyStop.EngagedBy == nil ||
		*p.EmergencyStop.EngagedBy != store.AdminUserID || p.EmergencyStopRevision != 1 {
		t.Fatalf("after reopen: %+v %+v, want the stop at revision 1", p, p.EmergencyStop)
	}

	// An engager whose row is gone reads as no one.
	if _, err := st.DB().Exec(`UPDATE projects SET emergency_stop_by = NULL WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if p, _ = s.Get(ctx, 1); p.EmergencyStop == nil || p.EmergencyStop.EngagedBy != nil || p.EmergencyStop.EngagedByName != "" {
		t.Errorf("unknown engager: %+v", p.EmergencyStop)
	}

	if _, err := s.ReleaseStop(ctx, 1, "fixed", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReleaseStop(ctx, 1, "again", 2); !errors.Is(err, ErrNotStopped) {
		t.Errorf("release when off = %v, want ErrNotStopped", err)
	}
	var n int
	if err := st.DB().QueryRow(`SELECT count(*) FROM audit_events WHERE project_id = 1 AND action LIKE 'project.emergency_stop_%'`).Scan(&n); err != nil || n != 2 {
		t.Errorf("%d stop events (%v), want 2", n, err)
	}
}
