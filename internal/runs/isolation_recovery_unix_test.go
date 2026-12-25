//go:build unix

package runs

import (
	"context"
	"crypto/rand"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mangest/internal/sandbox"
	"mangest/internal/servers"
)

// No memory pressure: exercise the manager result parser, persisted failure,
// cleanup and release of the same server for another launch.
func TestIsolationRecoveryMockOOM(t *testing.T) {
	s, _ := unitFixture(t)
	first := recoverySeed(t, s, 30)
	req := recoveryRequest(t, s)
	running := false
	starts := 0
	s.systemd = &sandbox.Systemd{GroupID: os.Getgid(), Control: func(_ context.Context, args ...string) (string, error) {
		switch args[0] {
		case "start":
			starts++
			running = true
			return "", nil
		case "stop":
			running = false
			return "", nil
		case "show":
			if !running {
				return unitOff, nil
			}
			return "ActiveState=failed\nSubState=failed\nResult=oom-kill\nExecMainCode=2\nExecMainStatus=9\nInvocationID=11111111111111111111111111111111\n", nil
		}
		return "", errors.New("unexpected manager command")
	}}
	for i := range int64(2) {
		r, err := s.Start(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		if r.ID != first+i {
			t.Fatalf("unexpected run id %d", r.ID)
		}
		s.wgWaitForUnit(t, r.ID, false)
		r, err = s.Get(t.Context(), r.ID)
		if err != nil {
			t.Fatal(err)
		}
		if r.Status != StatusFailed || r.Reason == nil || *r.Reason != ReasonAnsibleError || !strings.Contains(r.Message, "memory limit") {
			t.Fatalf("run %d: %s: %s", r.ID, r.Status, r.Message)
		}
		recoveryClean(t, s, r.ID)
	}
	if running || starts != 2 {
		t.Fatalf("running=%v starts=%d", running, starts)
	}
}

func recoveryClean(t *testing.T, s *Service, id int64) {
	t.Helper()
	for _, name := range []string{"spec.json", "out.fifo", "ro", "src", ".secrets"} {
		if _, err := os.Lstat(filepath.Join(s.Dir(id), name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("run %d: %s not removed: %v", id, name, err)
		}
	}
	if ids := s.StuckRuns(); len(ids) != 0 {
		t.Errorf("stuck runs: %v", ids)
	}
}

// Each controller has a fresh private SQLite database. Only unit directories
// live under the installed template's DATA; avoid reusing its low run IDs.
func recoverySeed(t *testing.T, s *Service, seconds int) int64 {
	t.Helper()
	n, err := rand.Int(rand.Reader, big.NewInt(1<<50))
	if err != nil {
		t.Fatal(err)
	}
	base := int64(1<<50) + n.Int64()
	if _, err := s.db.Exec(`INSERT INTO tasks(project_id,repository_id,playbook,slug,name,timeout_seconds,created_at,updated_at)
 VALUES(1,1,'ping.yml','recovery','Recovery',?,'2026-12-18T00:00:00Z','2026-12-18T00:00:00Z')`, seconds); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM sqlite_sequence WHERE name='runs'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO sqlite_sequence(name,seq) VALUES('runs',?)`, base); err != nil {
		t.Fatal(err)
	}
	return base + 1
}

func recoveryRequest(t *testing.T, s *Service) Request {
	t.Helper()
	req := Request{Servers: []servers.Server{local(1, "web-1")}, Commit: strings.Repeat("a", 40)}
	err := s.db.QueryRow(`SELECT id,name,version,repository_id,playbook,timeout_seconds FROM tasks WHERE slug='recovery'`).Scan(
		&req.TaskID, &req.TaskName, &req.TaskVersion, &req.RepositoryID, &req.Playbook, &req.TimeoutSeconds)
	if err != nil {
		t.Fatal(err)
	}
	return req
}
