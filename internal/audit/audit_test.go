package audit_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"mangest/internal/audit"
	"mangest/internal/store"
)

func open(t *testing.T) *sql.DB {
	t.Helper()
	st, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st.DB()
}

func record(t *testing.T, db *sql.DB, ctx context.Context, e audit.Event, commit bool) {
	t.Helper()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := audit.Record(ctx, tx, e); err != nil {
		t.Fatal(err)
	}
	if commit {
		err = tx.Commit()
	} else {
		err = tx.Rollback()
	}
	if err != nil {
		t.Fatal(err)
	}
}

// An event is kept or lost with the transaction of its change.
func TestRecordInTheChangesTransaction(t *testing.T) {
	db := open(t)
	svc := audit.New(db)
	ctx := audit.WithActor(context.Background(), audit.Actor{UserID: 1, Name: "admin"})
	at := time.Date(2026, 12, 6, 2, 16, 0, 0, time.UTC)

	record(t, db, ctx, audit.Event{ProjectID: 1, Action: "server.added", SubjectType: "server", SubjectID: 1, SubjectName: "lost", At: at}, false)
	if got, err := svc.List(ctx, 1, 0); err != nil || len(got) != 0 {
		t.Fatalf("after a rollback: %+v %v", got, err)
	}

	changes := audit.Changes{}
	changes.Note("name", "Field sites", "Shops")
	changes.Note("description", "", "")
	record(t, db, ctx, audit.Event{ProjectID: 1, Action: "project.updated", SubjectType: "project", SubjectID: 1,
		SubjectName: "Shops", Changes: changes, At: at}, true)
	// mangest acting by itself has no user.
	record(t, db, audit.WithActor(ctx, audit.Mangest), audit.Event{ProjectID: 1, Action: "server.updated", SubjectType: "server",
		SubjectID: 2, SubjectName: "web-1", At: at}, true)
	// An event of no project is in no project's list.
	record(t, db, ctx, audit.Event{Action: "user.created", SubjectType: "user", SubjectID: 2, SubjectName: "pat", At: at}, true)

	got, err := svc.List(ctx, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("events %+v", got)
	}
	if e := got[0]; e.Action != "server.updated" || e.Actor != "mangest" || e.ActorUserID != nil || string(e.Changes) != "{}" {
		t.Errorf("newest %+v", e)
	}
	if e := got[1]; e.Action != "project.updated" || e.Actor != "admin" || e.ActorUserID == nil || *e.ActorUserID != 1 ||
		string(e.Changes) != `{"name":["Field sites","Shops"]}` || !e.At.Equal(at) {
		t.Errorf("oldest %+v changes %s", e, e.Changes)
	}
	if one, err := svc.List(ctx, 1, 1); err != nil || len(one) != 1 || one[0].ID != got[0].ID {
		t.Errorf("limit 1: %+v %v", one, err)
	}
	for _, limit := range []int{-1, audit.MaxLimit + 1} {
		if _, err := svc.List(ctx, 1, limit); err == nil {
			t.Errorf("limit %d accepted", limit)
		}
	}
}
