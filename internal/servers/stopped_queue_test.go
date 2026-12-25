package servers

import (
	"context"
	"testing"
	"time"

	"mangest/internal/ansible/ansibletest"
)

func TestStoppedQueuedTest(t *testing.T) {
	fake := ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), ansibletest.Reply{Exit: 99})
	svc, _, _ := newService(t)
	id, err := createTested(t, svc, 1, input(ansibletest.RecordedHost, ConnectionSSH))
	if err != nil {
		t.Fatal(err)
	}
	before := len(fake.Calls(t))
	if _, err := svc.db.Exec(`UPDATE projects SET emergency_stop_at = ? WHERE id = 1`, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	svc.TestLater(1, id.ID)
	time.Sleep(50 * time.Millisecond)
	if got := len(fake.Calls(t)); got != before {
		t.Fatalf("stopped queued test connected: calls = %d, want %d", got, before)
	}
	if _, err := svc.db.Exec(`UPDATE projects SET emergency_stop_at = NULL WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Retest(context.Background(), 1, id.ID); err != nil {
		t.Fatalf("release retest: %v", err)
	}
	if got := len(fake.Calls(t)); got <= before {
		t.Fatalf("release did not restore retest: calls = %d, want > %d", got, before)
	}
	if err := svc.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}
