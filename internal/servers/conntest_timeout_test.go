//go:build unix

package servers

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"mangest/internal/ansible"
	"mangest/internal/credentials"
	"mangest/internal/sandbox"
	"mangest/internal/secrets"
	"mangest/internal/store"
)

type slowExport struct {
	delay    time.Duration
	deadline time.Time
	hasDL    bool
}

func (e *slowExport) Export(ctx context.Context, id int64, commit, dest string) error {
	e.deadline, e.hasDL = ctx.Deadline()
	time.Sleep(e.delay)
	return (isolatedSSHExport{}).Export(ctx, id, commit, dest)
}

func TestConnectionTestSharesDefaultTestTimeout(t *testing.T) {
	// Manager.command caps each unit "start" at 2s (internal/sandbox/systemd.go),
	// so with DefaultTestTimeout (30s) each start sees min(exportDeadline, now+2s)
	// and later ops can have later 2s-capped deadlines while remaining <= exportDeadline.
	// With a budget shorter than the 2s start cap (1500ms, above the ~530ms fixture
	// runtime of 40ms export + 40ms inventory + 3x150ms monitor ticks), every start
	// inherits the enclosing export deadline unchanged.
	cases := []struct {
		name          string
		timeout       time.Duration
		exactDeadline bool
	}{
		{name: "default test timeout", timeout: DefaultTestTimeout},
		{name: "budget shorter than start cap", timeout: 1500 * time.Millisecond, exactDeadline: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			x := newIsolatedSSHFixture(t)
			x.srv.UsesSudo = true
			x.svc.tester.Timeout = tc.timeout

			exp := &slowExport{delay: 40 * time.Millisecond}
			x.svc.files = exp

			deadlines := map[string]time.Time{}
			hasDL := map[string]bool{}
			origControl := x.units.control
			x.svc.reads.Manager.Control = func(ctx context.Context, args ...string) (string, error) {
				if len(args) > 0 && args[0] == "start" {
					n := len(x.units.ops)
					out, err := origControl(ctx, args...)
					if len(x.units.ops) > n {
						op := x.units.ops[len(x.units.ops)-1]
						deadlines[op], hasDL[op] = ctx.Deadline()
						if op == "inventory" {
							time.Sleep(40 * time.Millisecond)
						}
					}
					return out, err
				}
				return origControl(ctx, args...)
			}

			start := time.Now()
			test, err := x.svc.test(t.Context(), testInputs{srv: x.srv, file: &x.file})
			if err != nil {
				t.Fatal(err)
			}
			if test.Status != StatusPassed {
				t.Fatalf("test status = %q, want %q: %+v", test.Status, StatusPassed, test)
			}
			if !exp.hasDL {
				t.Fatalf("Export had no deadline; expected shared %v", tc.timeout)
			}
			if exp.deadline.Sub(start) > tc.timeout+500*time.Millisecond {
				t.Fatalf("Export deadline %v too far from start %v for timeout %v", exp.deadline, start, tc.timeout)
			}
			for _, op := range []string{"inventory", "ssh_ping", "ssh_sudo"} {
				if !hasDL[op] {
					t.Fatalf("%s had no deadline", op)
				}
				if tc.exactDeadline {
					if !deadlines[op].Equal(exp.deadline) {
						t.Errorf("%s deadline %v != Export deadline %v; timeout was not shared", op, deadlines[op], exp.deadline)
					}
				} else if deadlines[op].After(exp.deadline) {
					t.Errorf("%s deadline %v is after Export deadline %v", op, deadlines[op], exp.deadline)
				}
			}
			x.noLeft(t)
		})
	}
}

func TestIsolatedRetestHostKeyRefusedRescansViaSystemdNoDirectFallback(t *testing.T) {
	k := fakeKeyscan(t, "x ssh-ed25519 "+keyED2)
	dir := t.TempDir()
	st, err := store.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	master, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	creds, err := credentials.New(st.DB(), master)
	if err != nil {
		t.Fatal(err)
	}
	cred, err := creds.Create(t.Context(), 1, "deploy-key", credentials.KindSSHKey, isolatedSSHPEM(t))
	if err != nil {
		t.Fatal(err)
	}
	_, stored, err := creds.Resolve(t.Context(), 1, cred.ID, credentials.KindSSHKey)
	if err != nil {
		t.Fatal(err)
	}

	var envID int64
	if err := st.DB().QueryRow(`SELECT id FROM environments WHERE project_id = 1 LIMIT 1`).Scan(&envID); err != nil {
		t.Fatal(err)
	}
	var userID int64
	if err := st.DB().QueryRow(`SELECT id FROM users ORDER BY id LIMIT 1`).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	const nowTS = "2026-12-06T00:00:00Z"
	var repoID int64
	if res, err := st.DB().Exec(`INSERT INTO repositories(project_id, name, url, branch, commit_hash, synced_at, created_by, created_at)
		VALUES (1, 'infra', 'https://example.invalid/infra.git', 'main', '0123456789abcdef', ?, ?, ?)`, nowTS, userID, nowTS); err != nil {
		t.Fatal(err)
	} else if repoID, err = res.LastInsertId(); err != nil {
		t.Fatal(err)
	}
	var srcID int64
	if res, err := st.DB().Exec(`INSERT INTO inventory_sources(project_id, repository_id, path, environment_id, read_commit, ssh_credential_id, created_by, created_at)
		VALUES (1, ?, 'inventory/hosts.ini', ?, '0123456789abcdef', ?, ?, ?)`, repoID, envID, cred.ID, userID, nowTS); err != nil {
		t.Fatal(err)
	} else if srcID, err = res.LastInsertId(); err != nil {
		t.Fatal(err)
	}
	known := "[192.0.2.10]:2222 ssh-ed25519 " + keyED + "\n"
	res, err := st.DB().Exec(`INSERT INTO servers(project_id, environment_id, name, origin, inventory_source_id, in_inventory,
		connection, address, ssh_user, ssh_port, ssh_credential_id, test_json, created_at,
		host_key_trusted, host_key_fingerprint, host_key_type, host_key_address, host_key_port)
		VALUES (1, ?, 'web-1', 'inventory', ?, 1, 'ssh', '192.0.2.10', 'deploy', 2222, ?, '{}', ?, 1, ?, 'ssh-ed25519', '192.0.2.10', 2222)`,
		envID, srcID, cred.ID, nowTS, fingerprint(keyED))
	if err != nil {
		t.Fatal(err)
	}
	srvID, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}

	data := t.TempDir()
	units := &isolatedSSHUnits{
		t:       t,
		data:    data,
		key:     stored,
		known:   known,
		started: map[string]bool{},
		stopped: map[string]bool{},
		ssh:     map[string]bool{},
		replies: map[string]string{
			"inventory": isolatedSSHListed,
			"ssh_ping":  `{"plays": [{"tasks": [{"hosts": {"web-1": {"unreachable": true, "msg": "Host key verification failed."}}}]}]}`,
		},
	}
	var postPingControlCalls int
	pingDone := false
	reads := &sandbox.Reads{
		DataDir: data,
		Manager: &sandbox.Systemd{
			GroupID: os.Getgid(),
			Control: func(ctx context.Context, args ...string) (string, error) {
				if pingDone {
					postPingControlCalls++
					return "", errors.New("synthetic systemd scan failure")
				}
				if len(args) > 0 && args[0] == "show" && len(units.ops) >= 2 && units.ops[len(units.ops)-1] == "ssh_ping" {
					inst := strings.TrimSuffix(strings.TrimPrefix(args[len(args)-1], "mangest-run@"), ".service")
					if !units.started[inst] {
						pingDone = true
						postPingControlCalls++
						return "", errors.New("synthetic systemd scan failure")
					}
				}
				return units.control(ctx, args...)
			},
		},
	}
	svc, err := New(st.DB(), Config{
		RunnerIsolation: sandbox.ModeRequired,
		Reads:           reads,
		KnownHostsFile:  filepath.Join(dir, "known_hosts"),
		DataDir:         dir,
		Files:           isolatedSSHExport{},
		Credentials:     creds,
		Logger:          slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writeKeyFile(svc.keyFile(1, srvID), known); err != nil {
		t.Fatal(err)
	}

	got, err := svc.Retest(t.Context(), 1, srvID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.Test.Checks[0].Message, "SSH key changed") {
		t.Fatalf("unexpected login check: %+v", got.Test)
	}
	if postPingControlCalls == 0 {
		t.Error("Retest host-key rescan did not invoke systemd")
	}
	if calls := k.calls(t); len(calls) != 0 {
		t.Fatalf("Retest fell back to direct ssh-keyscan: %q", calls)
	}
}

func TestConnectionTestShortTimeoutStopsAtExport(t *testing.T) {
	x := newIsolatedSSHFixture(t)
	x.svc.tester.Timeout = 80 * time.Millisecond
	x.svc.files = &slowExport{delay: 150 * time.Millisecond}

	test, err := x.svc.test(t.Context(), testInputs{srv: x.srv, file: &x.file})
	if err != nil {
		t.Fatal(err)
	}
	if test.Status != StatusFailed || len(test.Checks) == 0 || test.Checks[0].Name != CheckLogin ||
		test.Checks[0].Status != StatusFailed || !strings.Contains(test.Checks[0].Message, "took longer than") {
		t.Fatalf("unexpected short-timeout test: %+v", test)
	}
	if len(x.units.ops) != 0 {
		t.Fatalf("units ran after export timed out: %v", x.units.ops)
	}
}

func TestIsolatedHostKeyFakeSuccessScanViaSystemd(t *testing.T) {
	k := fakeKeyscan(t, "x ssh-ed25519 "+keyED)
	dir := t.TempDir()
	st, err := store.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	master, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	creds, err := credentials.New(st.DB(), master)
	if err != nil {
		t.Fatal(err)
	}
	cred, err := creds.Create(t.Context(), 1, "deploy-key", credentials.KindSSHKey, isolatedSSHPEM(t))
	if err != nil {
		t.Fatal(err)
	}
	_, stored, err := creds.Resolve(t.Context(), 1, cred.ID, credentials.KindSSHKey)
	if err != nil {
		t.Fatal(err)
	}

	var envID, userID int64
	if err := st.DB().QueryRow(`SELECT id FROM environments WHERE project_id = 1 LIMIT 1`).Scan(&envID); err != nil {
		t.Fatal(err)
	}
	if err := st.DB().QueryRow(`SELECT id FROM users ORDER BY id LIMIT 1`).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	const nowTS = "2026-12-06T00:00:00Z"
	res, err := st.DB().Exec(`INSERT INTO repositories(project_id, name, url, branch, commit_hash, synced_at, created_by, created_at)
		VALUES (1, 'infra', 'https://example.invalid/infra.git', 'main', '0123456789abcdef', ?, ?, ?)`, nowTS, userID, nowTS)
	if err != nil {
		t.Fatal(err)
	}
	repoID, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	res, err = st.DB().Exec(`INSERT INTO inventory_sources(project_id, repository_id, path, environment_id, read_commit, ssh_credential_id, created_by, created_at)
		VALUES (1, ?, 'inventory/hosts.ini', ?, '0123456789abcdef', ?, ?, ?)`, repoID, envID, cred.ID, userID, nowTS)
	if err != nil {
		t.Fatal(err)
	}
	srcID, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	known := "[192.0.2.10]:2222 ssh-ed25519 " + keyED + "\n"
	res, err = st.DB().Exec(`INSERT INTO servers(project_id, environment_id, name, origin, inventory_source_id, in_inventory,
		connection, address, ssh_user, ssh_port, ssh_credential_id, test_json, created_at)
		VALUES (1, ?, 'web-1', 'inventory', ?, 1, 'ssh', '192.0.2.10', 'deploy', 2222, ?, '{}', ?)`,
		envID, srcID, cred.ID, nowTS)
	if err != nil {
		t.Fatal(err)
	}
	srvID, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}

	data := t.TempDir()
	units := &isolatedSSHUnits{
		t:       t,
		data:    data,
		key:     stored,
		known:   known,
		started: map[string]bool{},
		stopped: map[string]bool{},
		ssh:     map[string]bool{},
		replies: map[string]string{
			"inventory": isolatedSSHListed,
			"ssh_ping":  `{"plays": [{"tasks": [{"hosts": {"web-1": {"unreachable": true, "msg": "Host key verification failed."}}}]}]}`,
		},
	}
	scanKey := keyED
	var scanDeadlines []time.Time
	keyscanStarted := map[string]bool{}
	keyscanStopped := map[string]bool{}
	reads := &sandbox.Reads{
		DataDir: data,
		Manager: &sandbox.Systemd{
			GroupID: os.Getgid(),
			Control: func(ctx context.Context, args ...string) (string, error) {
				inst := strings.TrimSuffix(strings.TrimPrefix(args[len(args)-1], "mangest-run@"), ".service")
				runDir := filepath.Join(data, "runs", inst)
				if keyscanStarted[inst] {
					switch args[0] {
					case "show":
						if !keyscanStopped[inst] {
							return isolatedSSHExited, nil
						}
						return isolatedSSHIdle, nil
					case "stop":
						keyscanStopped[inst] = true
						return "", nil
					}
				}
				if len(args) > 0 && args[0] == "start" {
					raw, rerr := os.ReadFile(filepath.Join(runDir, "spec.json"))
					if rerr == nil {
						var spec struct {
							Read struct {
								Op string `json:"op"`
							} `json:"read"`
						}
						if json.Unmarshal(raw, &spec) == nil && spec.Read.Op == "ssh_keyscan" {
							if dl, ok := ctx.Deadline(); ok {
								scanDeadlines = append(scanDeadlines, dl)
							}
							if entries, derr := os.ReadDir(filepath.Join(runDir, ".secrets")); derr != nil || len(entries) != 0 {
								t.Fatalf("ssh_keyscan got credentials %v: %v", entries, derr)
							}
							if src, derr := os.ReadDir(filepath.Join(runDir, "src")); derr != nil || len(src) != 0 {
								t.Fatalf("ssh_keyscan got checkout %v: %v", src, derr)
							}
							keyscanStarted[inst] = true
							f, ferr := os.OpenFile(filepath.Join(runDir, "out.fifo"), os.O_WRONLY|syscall.O_NONBLOCK, 0)
							if ferr != nil {
								return "", ferr
							}
							_, werr := f.WriteString("[192.0.2.10]:2222 ssh-ed25519 " + scanKey + "\n")
							return "", errors.Join(werr, f.Close())
						}
					}
				}
				return units.control(ctx, args...)
			},
		},
	}

	exp := &slowExport{delay: 40 * time.Millisecond}
	svc, err := New(st.DB(), Config{
		RunnerIsolation: sandbox.ModeRequired,
		Reads:           reads,
		KnownHostsFile:  filepath.Join(dir, "known_hosts"),
		DataDir:         dir,
		Files:           exp,
		Credentials:     creds,
		TestTimeout:     DefaultTestTimeout,
		Logger:          slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}

	probe, err := svc.ProbeHostKey(asAdmin, 1, srvID)
	if err != nil || len(probe.Keys) != 1 || probe.Keys[0].Fingerprint != fingerprint(keyED) {
		t.Fatalf("ProbeHostKey: %+v, %v", probe, err)
	}
	trusted, err := svc.TrustHostKey(asAdmin, 1, srvID, fingerprint(keyED))
	if err != nil || !trusted.HostKeyTrusted || trusted.HostKeyState != HostKeyConfirmed {
		t.Fatalf("TrustHostKey: %+v, %v", trusted, err)
	}

	// Simulate key rotation on the server before Retest; Retest's rescan
	// must run via systemd and share the same deadline as Export.
	scanKey = keyED2
	scanDeadlines = nil
	got, err := svc.Retest(t.Context(), 1, srvID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.Test.Checks[0].Message, "SSH key changed") {
		t.Fatalf("unexpected login check: %+v", got.Test)
	}
	if got.HostKeyState != HostKeyChanged || got.HostKeyChangedFingerprint != fingerprint(keyED2) {
		t.Fatalf("HostKeyState = %q (%q), want %q (%q)", got.HostKeyState, got.HostKeyChangedFingerprint, HostKeyChanged, fingerprint(keyED2))
	}
	if len(scanDeadlines) == 0 {
		t.Fatal("Retest rescan had no deadline")
	}
	if !exp.hasDL || scanDeadlines[0].After(exp.deadline) {
		t.Fatalf("Retest rescan deadline %v after Export deadline %v", scanDeadlines[0], exp.deadline)
	}
	if calls := k.calls(t); len(calls) != 0 {
		t.Fatalf("direct ssh-keyscan ran: %q", calls)
	}
}

func TestSlowInventoryPlusSlowCheckHitsOneTimeout(t *testing.T) {
	x := newIsolatedSSHFixture(t)
	x.srv.UsesSudo = true
	x.svc.tester.Timeout = 100 * time.Millisecond

	origControl := x.units.control
	x.svc.reads.Manager.Control = func(ctx context.Context, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "start" {
			n := len(x.units.ops)
			out, err := origControl(ctx, args...)
			if len(x.units.ops) > n {
				switch x.units.ops[len(x.units.ops)-1] {
				case "inventory":
					time.Sleep(60 * time.Millisecond)
				case "ssh_ping":
					select {
					case <-ctx.Done():
						return "", ctx.Err()
					case <-time.After(80 * time.Millisecond):
					}
				}
			}
			return out, err
		}
		return origControl(ctx, args...)
	}

	test, err := x.svc.test(t.Context(), testInputs{srv: x.srv, file: &x.file})
	if err != nil {
		t.Fatal(err)
	}
	if test.Status != StatusFailed || len(test.Checks) == 0 || test.Checks[0].Name != CheckLogin ||
		test.Checks[0].Status != StatusFailed || !strings.Contains(test.Checks[0].Message, "took longer than") {
		t.Fatalf("unexpected timeout test: %+v", test)
	}
	for _, op := range x.units.ops {
		if op == "ssh_sudo" {
			t.Fatalf("ssh_sudo ran after shared timeout: %v", x.units.ops)
		}
	}
	x.noLeft(t)
}

func TestTimeoutCauseWithUnderlyingCtxErr(t *testing.T) {
	t.Run("module returns ctx.Err", func(t *testing.T) {
		ctx, cancel := context.WithTimeoutCause(t.Context(), 30*time.Millisecond, errTestTimedOut)
		defer cancel()
		tester := Tester{
			Timeout: time.Second,
			Now:     time.Now,
			module: func(ctx context.Context, _ ansible.ModuleCall) (ansible.ModuleResult, error) {
				<-ctx.Done()
				return ansible.ModuleResult{ExitCode: -1}, ctx.Err()
			},
		}
		test, err := tester.RunWith(ctx, Server{Name: "web-1", Connection: ConnectionSSH, Address: "192.0.2.10", SSHPort: 22, SSHUser: "deploy"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if test.Status != StatusFailed || len(test.Checks) == 0 || test.Checks[0].Status != StatusFailed ||
			!strings.Contains(test.Checks[0].Message, "took longer than") {
			t.Fatalf("unexpected timeout test: %+v", test)
		}
	})

	t.Run("inventory read returns ctx.Err", func(t *testing.T) {
		x := newIsolatedSSHFixture(t)
		x.svc.tester.Timeout = 40 * time.Millisecond
		origControl := x.units.control
		x.svc.reads.Manager.Control = func(ctx context.Context, args ...string) (string, error) {
			if len(args) > 0 && args[0] == "start" {
				<-ctx.Done()
				return "", ctx.Err()
			}
			return origControl(ctx, args...)
		}
		test, err := x.svc.test(t.Context(), testInputs{srv: x.srv, file: &x.file})
		if err != nil {
			t.Fatal(err)
		}
		if test.Status != StatusFailed || len(test.Checks) == 0 || test.Checks[0].Name != CheckLogin ||
			test.Checks[0].Status != StatusFailed || !strings.Contains(test.Checks[0].Message, "took longer than") {
			t.Fatalf("unexpected timeout test: %+v", test)
		}
		if len(x.units.ops) != 0 {
			t.Fatalf("units ran after inventory timed out: %v", x.units.ops)
		}
	})
}
