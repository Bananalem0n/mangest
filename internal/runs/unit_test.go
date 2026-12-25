//go:build unix

package runs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mangest/internal/sandbox"
	"mangest/internal/servers"
	"mangest/internal/store"
)

type unitSource string

func (src unitSource) Export(_ context.Context, _ int64, _ string, dest string) error {
	if err := os.Mkdir(dest, 0700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dest, "ping.yml"), []byte(src), 0600)
}

func unitFixture(t *testing.T) (*Service, Request) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	for _, q := range []string{`INSERT INTO repositories (id,project_id,name,url,branch,commit_hash,synced_at,created_by,created_at) VALUES(1,1,'ops','fixture','main','abc','2026-12-06T00:00:00Z',1,'2026-12-06T00:00:00Z')`, `INSERT INTO servers(id,project_id,environment_id,name,connection,created_at,test_json) VALUES(1,1,1,'web-1','local','2026-12-06T00:00:00Z','null')`} {
		if _, err := st.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	s, err := New(st.DB(), Config{DataDir: dir, KnownHostsFile: filepath.Join(dir, "known_hosts"), Source: unitSource("- hosts: all\n"), RunnerIsolation: sandbox.ModeRequired, Probe: func() sandbox.Capability { return sandbox.Capability{Available: true, Backend: "systemd"} }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := s.Shutdown(ctx); err != nil {
			t.Error(err)
		}
		s.wg.Wait()
	})
	return s, Request{RepositoryID: 1, Playbook: "ping.yml", Servers: []servers.Server{local(1, "web-1")}, Commit: strings.Repeat("a", 40), TimeoutSeconds: 5}
}

const unitDone = "ActiveState=active\nSubState=exited\nResult=success\nExecMainCode=1\nExecMainStatus=0\nInvocationID=11111111111111111111111111111111\n"
const unitOff = "ActiveState=inactive\nSubState=dead\nResult=success\nExecMainCode=0\nExecMainStatus=0\nInvocationID=\n"

func TestUnitLaunch(t *testing.T) {
	s, r := unitFixture(t)
	log := recordingAnsible(t)
	dir := s.Dir(1)
	started, stopped := false, false
	s.systemd = &sandbox.Systemd{GroupID: os.Getgid(), Control: func(ctx context.Context, args ...string) (string, error) {
		if args[len(args)-1] != "mangest-run@1.service" {
			return "", errors.New("unexpected unit")
		}
		switch args[0] {
		case "start":
			ev, err := s.Evidence(ctx, 1)
			if err != nil || ev.Execution == nil || !strings.Contains(string(ev.Execution), `"sandbox":"none"`) {
				return "", errors.New("missing conservative evidence")
			}
			for path, mode := range map[string]os.FileMode{".": 0700, "src": 0750, "src/ping.yml": 0640, "ro": 0750, "ro/args.json": 0640, "ro/inventory.json": 0640, "ro/known_hosts": 0640, ".secrets": 0700, "spec.json": 0640, "out.fifo": os.ModeNamedPipe | 0620, "artifacts": os.ModeDir | os.ModeSetgid | 0770} {
				info, err := os.Lstat(filepath.Join(dir, path))
				if err != nil {
					return "", err
				}
				if info.Mode()&^os.ModeDir != mode&^os.ModeDir {
					return "", fmt.Errorf("%s mode %v", path, info.Mode())
				}
			}
			data, err := os.ReadFile(filepath.Join(dir, "ro/inventory.json"))
			if err != nil {
				return "", err
			}
			var inv struct {
				All struct{ Hosts map[string]map[string]any }
			}
			if err := json.Unmarshal(data, &inv); err != nil {
				return "", err
			}
			if got := inv.All.Hosts["web-1"]["ansible_remote_tmp"]; got != "/tmp/ansible-remote" {
				t.Errorf("local unit ansible_remote_tmp = %v, want /tmp/ansible-remote", got)
			}
			for _, name := range []string{"spec.json", "ro/args.json"} {
				b, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil || strings.Contains(string(b), dir) || name == "ro/args.json" && !strings.Contains(string(b), "/work/artifacts") {
					return "", errors.New("host path leaked")
				}
			}
			started = true
			return "", os.WriteFile(filepath.Join(dir, "out.fifo"), []byte("PLAY RECAP *****\nweb-1                      : ok=1    changed=0    unreachable=0    failed=0    skipped=0    rescued=0    ignored=0   \n"), 0600)
		case "show":
			if !started || stopped {
				return unitOff, nil
			}
			return unitDone, nil
		case "stop":
			stopped = true
			return "", nil
		}
		return "", errors.New("unexpected action")
	}}
	run, err := s.Start(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	run, err = s.Wait(t.Context(), run.ID)
	if err != nil || run.Status != StatusSucceeded || !started || !stopped {
		t.Fatal(run.Status, run.Message, err, started, stopped)
	}
	if got := calls(t, log); len(got) != 0 {
		t.Fatal(got)
	}
	for _, p := range []string{"src", "ro", "spec.json", "out.fifo", ".secrets"} {
		if _, e := os.Lstat(filepath.Join(dir, p)); !errors.Is(e, os.ErrNotExist) {
			t.Error(p, e)
		}
	}
}

func TestUnitRefusesUnsupported(t *testing.T) {
	for _, name := range []string{"keypath", "sshCredential", "becomeCredential", "secret", "local", "file", "play", "linked", "directory", "refused"} {
		t.Run(name, func(t *testing.T) {
			s, r := unitFixture(t)
			log := recordingAnsible(t)
			id := int64(1)
			called := make(chan struct{}, 4)
			s.systemd = &sandbox.Systemd{GroupID: os.Getgid(), Control: func(_ context.Context, args ...string) (string, error) {
				if args[0] == "show" {
					return unitOff, nil
				}
				called <- struct{}{}
				return "", errors.New("unexpected launch")
			}}
			outside := filepath.Join(s.dataDir, "outside")
			if err := os.Mkdir(outside, 0700); err != nil {
				t.Fatal(err)
			}
			switch name {
			case "keypath":
				r.Servers[0].SSHKeyPath = "/synthetic/key"
			case "sshCredential":
				r.Servers[0].SSHCredentialID = &id
			case "becomeCredential":
				r.Servers[0].BecomeCredentialID = &id
			case "secret":
				r.SecretFields = map[string]int64{"synthetic": 1}
			case "local":
				r.Servers[0].UsesSudo = true
			case "file":
				r.File = &File{Path: "file.yml"}
			case "play":
				r.Source = unitSource("- hosts: all\n  become: true\n")
			case "linked":
				r.Verify = func(src string) error { return os.Symlink(outside, filepath.Join(src, "linked")) }
			case "directory":
				if err := os.Mkdir(filepath.Join(outside, "src"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, s.Dir(1)); err != nil {
					t.Fatal(err)
				}
			case "refused":
				r.Handoff = func(context.Context, int64, func(*sql.Tx) error) error { return &RefusedError{Message: "no"} }
			}
			run, err := s.Start(t.Context(), r)
			if err == nil || run.Status != StatusFailed {
				t.Fatalf("%s %v", run.Status, err)
			}
			if len(called) != 0 || len(calls(t, log)) != 0 {
				t.Fatal("dispatched")
			}
			if name == "directory" {
				if _, err := os.Stat(filepath.Join(outside, "src")); err != nil {
					t.Fatal("cleanup followed an existing symlink")
				}
			}
			ev, err := s.Evidence(t.Context(), run.ID)
			if err != nil || ev.Execution != nil {
				t.Fatal("execution recorded")
			}
		})
	}
}

func TestUnitTermination(t *testing.T) {
	for _, name := range []string{"cancel", "timeout", "memory", "runtime", "lost", "start", "stop"} {
		t.Run(name, func(t *testing.T) {
			s, r := unitFixture(t)
			log := recordingAnsible(t)
			ready := make(chan struct{})
			stopped := false
			started := false
			if name == "timeout" {
				r.TimeoutSeconds = 1
			}
			s.systemd = &sandbox.Systemd{GroupID: os.Getgid(), Control: func(ctx context.Context, args ...string) (string, error) {
				switch args[0] {
				case "start":
					started = true
					close(ready)
					if name == "start" {
						return "", errors.New("start failed")
					}
					return "", nil
				case "stop":
					if name == "stop" {
						return "", errors.New("no confirmation")
					}
					stopped = true
					return "", nil
				case "show":
					if stopped || !started {
						return unitOff, nil
					}
					switch name {
					case "cancel", "timeout":
						<-ctx.Done()
						return "", ctx.Err()
					case "memory", "runtime":
						result := "oom-kill"
						if name == "runtime" {
							result = "timeout"
						}
						return strings.NewReplacer("=active", "=failed", "=success", "="+result).Replace(unitDone), nil
					case "lost":
						return unitOff, nil
					}
					return unitDone, nil
				}
				return "", errors.New("unexpected action")
			}}
			run, err := s.Start(t.Context(), r)
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-ready:
			case <-time.After(2 * time.Second):
				t.Fatal("not started")
			}
			if name == "cancel" {
				if _, err := s.Cancel(t.Context(), run.ID); err != nil {
					t.Fatal(err)
				}
			}
			s.wgWaitForUnit(t, run.ID, name == "stop")
			run, err = s.Get(t.Context(), run.ID)
			if err != nil {
				t.Fatal(err)
			}
			want := StatusFailed
			switch name {
			case "cancel":
				want = StatusCancelled
			case "timeout", "runtime":
				want = StatusTimedOut
			case "stop":
				want = StatusRunning
				if len(s.StuckRuns()) != 1 {
					t.Fatal("not stuck")
				}
			case "memory":
				if !strings.Contains(run.Message, "memory") {
					t.Error(run.Message)
				}
			}
			if run.Status != want || (name != "stop" && !stopped) || len(calls(t, log)) > 0 {
				t.Fatal(run.Status, want, stopped)
			}
		})
	}
}

func (s *Service) wgWaitForUnit(t *testing.T, id int64, stuck bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	_, err := s.Wait(ctx, id)
	if ctx.Err() != nil {
		t.Fatal(err)
	}
	if stuck && len(s.StuckRuns()) != 1 {
		t.Fatal("run lost")
	}
}

func TestUnitRestart(t *testing.T) {
	s, r := unitFixture(t)
	c, err := r.check()
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.record(t.Context(), c, "", []string{}, newActive())
	if err != nil {
		t.Fatal(err)
	}
	delete(s.active, id)
	dir := s.Dir(id)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "spec.json")
	if err := os.WriteFile(marker, []byte("{}"), 0640); err != nil {
		t.Fatal(err)
	}
	stopped := false
	s.systemd = &sandbox.Systemd{Control: func(_ context.Context, args ...string) (string, error) {
		if args[0] == "stop" {
			stopped = true
			return "", nil
		}
		return unitOff, nil
	}}
	ids, err := s.Recover(t.Context())
	if err != nil || len(ids) != 1 || !stopped {
		t.Fatal(ids, err, stopped)
	}
	if _, err := os.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("spec remains")
	}
}

func TestUnitNoDirectDowngrade(t *testing.T) {
	for _, scenario := range []string{"probe lost", "unknown backend", "manager unavailable", "stale unit", "linked artifacts", "config become", "linked runs"} {
		t.Run(scenario, func(t *testing.T) {
			s, r := unitFixture(t)
			s.isolation = sandbox.ModeAuto
			log := recordingAnsible(t)
			s.systemd = &sandbox.Systemd{GroupID: os.Getgid(), Control: func(_ context.Context, args ...string) (string, error) {
				if args[0] == "show" {
					if scenario != "stale unit" {
						t.Error("preflight reached with unsupported inputs")
						return unitOff, nil
					}
					return unitDone, nil
				}
				return "", errors.New("unexpected dispatch")
			}}
			switch scenario {
			case "probe lost":
				s.probe = func() sandbox.Capability { return sandbox.Capability{Backend: "systemd"} }
			case "unknown backend":
				s.probe = func() sandbox.Capability { return sandbox.Capability{Available: true, Backend: "other"} }
			case "manager unavailable":
				s.systemd = nil
			case "linked artifacts":
				r.Verify = func(src string) error {
					d := filepath.Join(filepath.Dir(src), "artifacts")
					if err := os.Remove(d); err != nil {
						return err
					}
					return os.Symlink(t.TempDir(), d)
				}
			case "config become":
				r.Verify = func(src string) error {
					return os.WriteFile(filepath.Join(src, "ansible.cfg"), []byte("[privilege_escalation]\nbecome = True\n"), 0600)
				}
			case "linked runs":
				if err := os.Remove(s.runsDir); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(t.TempDir(), s.runsDir); err != nil {
					t.Fatal(err)
				}
			}
			run, err := s.Start(t.Context(), r)
			if err == nil || run.Status != StatusFailed {
				t.Fatalf("%s %v", run.Status, err)
			}
			if len(calls(t, log)) != 0 {
				t.Fatal("unexpected direct call")
			}
			ev, err := s.Evidence(t.Context(), run.ID)
			if err != nil || ev.Execution != nil {
				t.Fatal("unexpected handoff")
			}
		})
	}
}

func TestUnitCancelBeforeHandoff(t *testing.T) {
	s, r := unitFixture(t)
	log := recordingAnsible(t)
	s.systemd = &sandbox.Systemd{GroupID: os.Getgid(), Control: func(_ context.Context, args ...string) (string, error) {
		if args[0] != "show" {
			t.Error("unit was dispatched")
		}
		return unitOff, nil
	}}
	r.Verify = func(string) error { _, err := s.Cancel(t.Context(), 1); return err }
	run, err := s.Start(t.Context(), r)
	if err != nil || run.Status != StatusCancelled {
		t.Fatal(run.Status, err)
	}
	ev, err := s.Evidence(t.Context(), run.ID)
	if err != nil || ev.Execution != nil || ev.HandedAt != nil || len(calls(t, log)) != 0 {
		t.Fatal("handoff after cancellation")
	}
}

func TestUnitModeContract(t *testing.T) {
	for _, mode := range []sandbox.Mode{sandbox.ModeOff, sandbox.ModeAuto, sandbox.ModeRequired} {
		t.Run(string(mode), func(t *testing.T) {
			s, r := unitFixture(t)
			s.isolation = mode
			s.probe = func() sandbox.Capability { return sandbox.Capability{Backend: "systemd", Reason: "not verified"} }
			log := recordingAnsible(t)
			run, err := s.Start(t.Context(), r)
			if mode == sandbox.ModeRequired {
				if err == nil || run.Message != IsolationUnavailableMessage || run.Status != StatusFailed || len(calls(t, log)) != 0 {
					t.Fatal(run.Status, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			run, err = s.Wait(t.Context(), run.ID)
			if err != nil || run.Status != StatusSucceeded || len(calls(t, log)) < 2 {
				t.Fatal(run.Status, err)
			}
			ev, err := s.Evidence(t.Context(), run.ID)
			if err != nil || !strings.Contains(string(ev.Execution), `"sandbox":"none"`) {
				t.Fatal("false isolation claim")
			}
		})
	}
}
