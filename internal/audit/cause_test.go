package audit_test

import (
	"context"
	"testing"

	"mangest/internal/audit"
)

// docs/api-execution.md, 23: who caused a change mangest writes. The trail
// keeps mangest as the actor; target_changes names the person whose call
// it was, and only for changes that retarget a schedule.
func TestCauseOfMangestsWrites(t *testing.T) {
	ana := audit.Actor{UserID: 7, Name: "Ana"}
	bo := audit.Actor{UserID: 8, Name: "Bo"}
	bg := context.Background()
	for _, c := range []struct {
		name string
		ctx  context.Context
		want audit.Actor
	}{
		{"nobody", bg, audit.Mangest},
		{"mangest on its own", audit.WithActor(bg, audit.Mangest), audit.Mangest},
		{"a person", audit.WithActor(bg, ana), ana},
		{"mangest for a person", audit.WithActor(audit.WithActor(bg, ana), audit.Mangest), ana},
		{"mangest twice for a person", audit.WithActor(audit.WithActor(audit.WithActor(bg, ana), audit.Mangest), audit.Mangest), ana},
		{"another person after", audit.WithActor(audit.WithActor(audit.WithActor(bg, ana), audit.Mangest), bo), bo},
		{"mangest for the other person", audit.WithActor(audit.WithActor(audit.WithActor(audit.WithActor(bg, ana), audit.Mangest), bo), audit.Mangest), bo},
	} {
		if got := audit.CauseOf(c.ctx); got != c.want {
			t.Errorf("%s: cause %v, want %v", c.name, got, c.want)
		}
	}
	if got := audit.ActorOf(audit.WithActor(audit.WithActor(bg, ana), audit.Mangest)); got != audit.Mangest {
		t.Errorf("the actor of mangest's write for a person = %v, want mangest", got)
	}
}

func TestTargetChangeRecordsOnlyRetargeting(t *testing.T) {
	db := open(t)
	ana := audit.WithActor(context.Background(), audit.Actor{UserID: 1, Name: "admin"})
	forAna := audit.WithActor(ana, audit.Mangest)
	events := []struct {
		ctx context.Context
		e   audit.Event
	}{
		{ana, audit.Event{ProjectID: 1, Action: "server.updated", SubjectType: "server", SubjectID: 3}},
		{forAna, audit.Event{ProjectID: 1, Action: "server.updated", SubjectType: "server", SubjectID: 3}},
		{ana, audit.Event{ProjectID: 1, Action: "credential.updated", SubjectType: "credential", SubjectID: 4, Changes: audit.Changes{"rotated": {false, true}}}},
		{ana, audit.Event{ProjectID: 1, Action: "credential.updated", SubjectType: "credential", SubjectID: 4, Changes: audit.Changes{"name": {"a", "b"}}}},
		{ana, audit.Event{ProjectID: 1, Action: "server.host_key_changed", SubjectType: "server", SubjectID: 3}},
		{ana, audit.Event{ProjectID: 1, Action: "server.host_key_trusted", SubjectType: "server", SubjectID: 3}},
		{ana, audit.Event{ProjectID: 1, Action: "inventory_source.updated", SubjectType: "inventory_source", SubjectID: 5}},
		{ana, audit.Event{ProjectID: 1, Action: "environment.updated", SubjectType: "environment", SubjectID: 1}},
		{context.Background(), audit.Event{ProjectID: 1, Action: "server.updated", SubjectType: "server", SubjectID: 3}},
	}
	for _, ev := range events {
		record(t, db, ev.ctx, ev.e, true)
	}
	rows, err := db.Query(`SELECT changed_by_name, via, action, subject_type FROM target_changes ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var name, via, action, subject string
		if err := rows.Scan(&name, &via, &action, &subject); err != nil {
			t.Fatal(err)
		}
		got = append(got, name+" "+via+" "+action+" "+subject)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"admin person server.updated server",
		"admin mangest server.updated server",
		"admin person credential.updated credential",
		"admin person server.host_key_trusted server",
		"admin person inventory_source.updated inventory_source",
		"mangest mangest server.updated server",
	}
	if len(got) != len(want) {
		t.Fatalf("target changes = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("target change %d = %q, want %q", i, got[i], want[i])
		}
	}
	// A change that is rolled back records nothing.
	record(t, db, ana, audit.Event{ProjectID: 1, Action: "server.updated", SubjectType: "server", SubjectID: 3}, false)
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM target_changes`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != len(want) {
		t.Errorf("%d target changes after a rolled back change, want %d", n, len(want))
	}
}
