package inventory

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mangest/internal/ansible"
	"mangest/internal/ansible/ansibletest"
	"mangest/internal/repos"
	"mangest/internal/sandbox"
	"mangest/internal/servers"
	"mangest/internal/store"
	"mangest/internal/targets"
)

// The same source serves ordinary reads and reads under a sync pin.
type readProbe struct{ exports atomic.Int32 }

func (*readProbe) Scan(context.Context, int64) (repos.Scan, error) {
	return repos.Scan{Commit: "next", Inventories: []string{"hosts.ini", "other.ini"}}, nil
}

func (p *readProbe) Export(_ context.Context, _ int64, _, dir string) error {
	p.exports.Add(1)
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	for name, body := range map[string]string{"hosts.ini": "localbox ansible_connection=local", "other.ini": "", "play.yml": "- hosts: all\n", "ansible.cfg": "[defaults]\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			return err
		}
	}
	return nil
}

// A refusal logged by the worker proves it consumed the job before shutdown.
type readLog chan string

func (l readLog) Write(p []byte) (int, error) {
	select {
	case l <- string(p):
	default:
	}
	return len(p), nil
}

func TestRepositoryReadIsolation(t *testing.T) {
	for _, mode := range []sandbox.Mode{sandbox.ModeRequired, sandbox.ModeAuto, sandbox.ModeOff} {
		t.Run(string(mode), func(t *testing.T) {
			checkReadPaths(t, mode)
		})
	}
}

func checkReadPaths(t *testing.T, mode sandbox.Mode) {
	readFixture(t, mode, nil)
}

func readFixture(t *testing.T, mode sandbox.Mode, backend *readBackend) {
	ctx := t.Context()
	data := t.TempDir()
	st, err := store.Open(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	_, err = st.DB().ExecContext(ctx, `
 INSERT INTO repositories (id,project_id,name,url,branch,commit_hash,synced_at,created_by,created_at)
 VALUES (1,1,'ops','local','main','next','2026-01-01T00:00:00Z',1,'2026-01-01T00:00:00Z');
 INSERT INTO inventory_sources (id,project_id,repository_id,path,environment_id,status,read_commit,created_by,created_at)
 VALUES (1,1,1,'hosts.ini',1,'read','old',1,'2026-01-01T00:00:00Z');
 INSERT INTO servers (id,project_id,environment_id,name,origin,inventory_source_id,connection,test_json,created_at)
 VALUES (1,1,1,'localbox','inventory',1,'local','{}','2026-01-01T00:00:00Z');
 INSERT INTO servers (id,project_id,environment_id,name,connection,test_json,created_at)
 VALUES (2,1,1,'manualbox','local','{}','2026-01-01T00:00:00Z');`)
	if err != nil {
		t.Fatal(err)
	}
	var reads *sandbox.Reads
	if backend != nil {
		reads = backend.runner(data)
	}
	src := new(readProbe)
	log := make(readLog, 1)
	srvs, err := servers.New(st.DB(), servers.Config{KnownHostsFile: filepath.Join(data, "known_hosts"), Files: src, Reads: reads, FactsAfterTest: backend != nil, RunnerIsolation: mode, Logger: slog.New(slog.NewTextHandler(log, nil))})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := srvs.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	inv, err := New(st.DB(), Config{Servers: srvs, Source: src, Reads: reads, Timeout: time.Second, RunnerIsolation: mode})
	if err != nil {
		t.Fatal(err)
	}
	if backend != nil {
		backend.check(t, src, inv, srvs, targets.NewWithReads(src, mode, reads))
		return
	}
	listing := targets.NewWithIsolation(src, mode)
	checkReadCalls(t, mode, src, inv, srvs, listing)
	if mode == sandbox.ModeRequired {
		srvs.TestLater(1, 1)
		select {
		case msg := <-log:
			if !strings.Contains(msg, sandbox.ErrReadIsolation.Error()) || src.exports.Load() != 0 {
				t.Fatalf("queued test: %s; exports=%d", msg, src.exports.Load())
			}
		case <-time.After(5 * time.Second):
			t.Fatal("queued test did not report isolation refusal")
		}
	}
}

func checkReadCalls(t *testing.T, mode sandbox.Mode, src *readProbe, inv *Service, srvs *servers.Service, listing *targets.Service) {
	ctx := t.Context()
	data := t.TempDir()
	marker := filepath.Join(data, "calls")
	for _, name := range []string{"ansible", "ansible-inventory", "ansible-playbook"} {
		ansibletest.StandIn(t, name, "#!/bin/sh\necho called >> "+ansibletest.Quote(marker)+"\nexit 1\n")
	}
	for name, read := range map[string]func() error{
		"preview": func() error { _, err := inv.Preview(ctx, 1, 1, "hosts.ini"); return err },
		"follow": func() error {
			_, err := inv.Follow(ctx, 1, FollowInput{RepositoryID: 1, EnvironmentID: 1, Path: "other.ini"})
			return err
		},
		"edit":   func() error { _, err := inv.Change(ctx, 1, 1, FileChange{}); return err },
		"reread": func() error { _, err := inv.ReadAgain(ctx, 1, 1); return err },
		"sync":   func() error { _, err := inv.AfterSync(ctx, 1); return err },
		"held sync": func() error {
			release, err := inv.HoldFiles(ctx, 1)
			if err != nil {
				return err
			}
			defer release()
			_, err = inv.AfterSyncHeld(ctx, 1, src)
			return err
		},
		"facts": func() error { _, err := srvs.CollectFacts(ctx, 1, 1); return err },
		"test":  func() error { _, err := srvs.Retest(ctx, 1, 1); return err },
		"file targets": func() error {
			_, err := listing.Targeted(ctx, 1, "next", "play.yml", targets.Inventory{RepositoryID: 1, Commit: "old", Path: "hosts.ini"})
			return err
		},
		"generated targets": func() error {
			_, err := listing.Targeted(ctx, 1, "next", "play.yml", targets.Inventory{Hosts: []ansible.Host{{Name: "localbox", Connection: "local"}}})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			before := src.exports.Load()
			err := read()
			delta := src.exports.Load() - before
			if mode == sandbox.ModeRequired {
				if !errors.Is(err, sandbox.ErrReadIsolation) || delta != 0 {
					t.Fatalf("exports=%d, error=%v; want refusal before export", delta, err)
				}
				if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("direct Ansible call: stat=%v", err)
				}
			} else if e := os.Remove(marker); e != nil {
				t.Fatalf("expected direct Ansible call: %v (read: %v)", e, err)
			}
		})
	}
	// Section 5.7 keeps built-in modules direct when no repository is involved.
	for name, call := range map[string]func(){
		"manual test":  func() { _, _ = srvs.Retest(ctx, 1, 2) },
		"manual facts": func() { _, _ = srvs.CollectFacts(ctx, 1, 2) },
	} {
		t.Run(name, func(t *testing.T) {
			call()
			if err := os.Remove(marker); err != nil {
				t.Fatalf("expected direct built-in module: %v", err)
			}
		})
	}
}
