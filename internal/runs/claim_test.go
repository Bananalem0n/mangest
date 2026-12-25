package runs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mangest/internal/ansible/ansibletest"
)

// gate holds every run of a stand-in ansible-playbook until it opens.
type gate struct{ path string }

// holdAnsible installs a stand-in ansible-playbook that runs until the
// gate opens, then ends with the exit code the gate was opened with. The
// gate opens when the test ends, so no run outlives it.
func holdAnsible(t *testing.T) *gate {
	t.Helper()
	g := &gate{path: filepath.Join(t.TempDir(), "gate")}
	ansibletest.StandIn(t, "ansible-playbook", `#!/bin/sh
if [ "$1" = "--version" ]; then
  echo "ansible-playbook [core 2.99.1]"
  exit 0
fi
while [ ! -s `+ansibletest.Quote(g.path)+` ]; do sleep 0.05; done
echo "PLAY RECAP *****"
for host in web-1 web-2 web-3; do
  echo "$host                      : ok=1    changed=0    unreachable=0    failed=0    skipped=0    rescued=0    ignored=0   "
done
exit "$(cat `+ansibletest.Quote(g.path)+`)"
`)
	t.Cleanup(func() { g.open(t, 0) })
	return g
}

func (g *gate) open(t *testing.T, code int) {
	t.Helper()
	if err := os.WriteFile(g.path+".tmp", []byte(fmt.Sprint(code)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(g.path+".tmp", g.path); err != nil {
		t.Fatal(err)
	}
}

func (g *gate) close(t *testing.T) {
	t.Helper()
	if err := os.Remove(g.path); err != nil {
		t.Fatal(err)
	}
}

func waitEnd(t *testing.T, f fixture, id int64) Run {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	run, err := f.svc.Wait(ctx, id)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	return run
}

// Acceptance: of starts sent at the same moment for the same server,
// exactly one is accepted, and every other one is told the server is busy,
// naming the server and the accepted run.
func TestStartsAtTheSameMomentClaimTheServerOnce(t *testing.T) {
	f := newFixture(t)
	g := holdAnsible(t)
	const n = 8
	var (
		wg      sync.WaitGroup
		begin   = make(chan struct{})
		started [n]Run
		errs    [n]error
	)
	for i := range n {
		// Each start also chooses a server of its own, so the claim is
		// per server: only web-1 is shared.
		req := f.request(t, "playbooks/ping.yml", "", local(1, "web-1"), local(int64(2+i), fmt.Sprintf("own-%d", i)))
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-begin
			started[i], errs[i] = f.svc.Start(context.Background(), req)
		}()
	}
	close(begin)
	wg.Wait()

	var accepted []Run
	for i := range n {
		if errs[i] == nil {
			accepted = append(accepted, started[i])
		}
	}
	if len(accepted) != 1 {
		g.open(t, 0)
		t.Fatalf("%d starts were accepted, want 1: %v", len(accepted), errs)
	}
	winner := accepted[0]
	for i, err := range errs {
		if err == nil {
			continue
		}
		var busy *BusyError
		if !errors.As(err, &busy) {
			t.Errorf("start %d: %v, want a *BusyError", i, err)
			continue
		}
		if want := []BusyServer{{ID: 1, Name: "web-1", RunID: winner.ID}}; fmt.Sprint(busy.Servers) != fmt.Sprint(want) {
			t.Errorf("start %d: busy %+v, want %+v", i, busy.Servers, want)
		}
		if want := fmt.Sprintf("web-1 is in run %d. ", winner.ID); !strings.HasPrefix(busy.Message(), want) {
			t.Errorf("start %d: message %q, want it to start %q", i, busy.Message(), want)
		}
	}
	var count int
	if err := f.db.DB().QueryRow(`SELECT COUNT(*) FROM runs`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("%d runs recorded, want 1", count)
	}
	g.open(t, 0)
	if run := waitEnd(t, f, winner.ID); run.Status != StatusSucceeded {
		t.Fatalf("the run ended %s, want succeeded", run.Status)
	}
}

// Acceptance: after a run ends in any status, its servers can be used
// again. Succeeded and failed are real ends here. Cancelling and timing
// out are not built yet, so those two statuses are written over a real
// end, as their end will write them: the claim is only the run's status.
func TestServersAreFreeAfterARunEndsInAnyStatus(t *testing.T) {
	f := newFixture(t)
	g := holdAnsible(t)
	web := local(1, "web-1")
	ctx := context.Background()

	for _, end := range []struct {
		status string
		code   int
	}{
		{StatusSucceeded, 0},
		{StatusFailed, 2},
		{StatusCancelled, 0},
		{StatusTimedOut, 0},
	} {
		run, err := f.svc.Start(ctx, f.request(t, "playbooks/ping.yml", "", web))
		if err != nil {
			t.Fatalf("%s: Start: %v", end.status, err)
		}
		var busy *BusyError
		if _, err := f.svc.Start(ctx, f.request(t, "playbooks/ping.yml", "", web)); !errors.As(err, &busy) {
			g.open(t, 0)
			t.Fatalf("%s: a second start while the run is running: %v, want a *BusyError", end.status, err)
		}
		g.open(t, end.code)
		waitEnd(t, f, run.ID)
		g.close(t)
		if end.status == StatusCancelled || end.status == StatusTimedOut {
			if _, err := f.db.DB().ExecContext(ctx, `UPDATE runs SET status = ?, reason = ? WHERE id = ?`,
				end.status, end.status, run.ID); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := f.svc.Get(ctx, run.ID); err != nil || got.Status != end.status {
			t.Fatalf("run %d is %s (%v), want %s", run.ID, got.Status, err, end.status)
		}
		// The next round's first start is the check that web-1 is free.
	}
	run, err := f.svc.Start(ctx, f.request(t, "playbooks/ping.yml", "", web))
	if err != nil {
		t.Fatalf("Start after the last end: %v", err)
	}
	g.open(t, 0)
	waitEnd(t, f, run.ID)
}

// A server whose record goes away while a run of it starts is not
// claimed, and nothing is recorded.
func TestStartRefusesAServerDeletedBeforeTheClaim(t *testing.T) {
	f := newFixture(t)
	holdAnsible(t)
	if _, err := f.db.DB().Exec(`DELETE FROM servers WHERE id = 9`); err != nil {
		t.Fatal(err)
	}
	_, err := f.svc.Start(context.Background(), f.request(t, "playbooks/ping.yml", "", local(9, "gone")))
	if !errors.Is(err, ErrServerDeleted) {
		t.Fatalf("Start: %v, want ErrServerDeleted", err)
	}
	var count int
	if err := f.db.DB().QueryRow(`SELECT COUNT(*) FROM runs`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("%d runs recorded (%v), want 0", count, err)
	}
}
