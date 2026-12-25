package servers

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mangest/internal/ansible"
	"mangest/internal/ansible/ansibletest"
	"mangest/internal/store"
)

// factsSecret stands for a secret in the environment of the server setup
// reads.
const factsSecret = "s3cr3t-from-the-server-env-91c2"

// setupReply is the JSON callback's answer to a setup call on web-1, with
// more than mangest asks for, the secret among it.
func setupReply(extra string) ansibletest.Reply {
	return ansibletest.Reply{Stdout: fmt.Sprintf(`{"plays": [{"tasks": [{"hosts": {"web-1": {
		"action": "ansible.builtin.setup", "changed": false %s,
		"ansible_facts": {
			"ansible_distribution": "Ubuntu", "ansible_distribution_version": "22.04",
			"ansible_os_family": "Debian", "ansible_kernel": "5.15.0-91-generic",
			"ansible_architecture": "x86_64", "ansible_processor_vcpus": 4, "ansible_memtotal_mb": 7951,
			"ansible_mounts": [{"mount": "/", "device": "/dev/sda2", "options": "rw,cred=%s",
				"size_total": 52521566208, "size_available": 20483395584}],
			"ansible_uptime_seconds": 1036800, "ansible_python_version": "3.10.12",
			"ansible_pkg_mgr": "apt", "ansible_virtualization_type": "kvm",
			"ansible_date_time": {"tz": "WIB", "tz_offset": "+0700"},
			"ansible_env": {"HOME": "/root", "API_TOKEN": "%s"},
			"ansible_user_id": "facts-user-x", "ansible_default_ipv4": {"address": "10.9.8.7"}
		}}}}]}]}`, extra, factsSecret, factsSecret)}
}

// factsService is newService with facts read after a ready test, as
// mangest itself runs, and a log kept in logs.
func factsService(t *testing.T, after bool) (*Service, *clock, string, *bytes.Buffer) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	clk := &clock{t: time.Date(2026, 12, 6, 2, 15, 4, 500, time.FixedZone("WIB", 7*3600))}
	logs := &bytes.Buffer{}
	svc, err := New(st.DB(), Config{KnownHostsFile: filepath.Join(dir, "known_hosts"), Now: clk.Now,
		Logger: slog.New(slog.NewTextHandler(logs, nil)), FactsAfterTest: after})
	if err != nil {
		t.Fatal(err)
	}
	return svc, clk, dir, logs
}

// confirmedSSH adds web-1 and confirms a made-up host key for it.
func confirmedSSH(t *testing.T, svc *Service) Server {
	t.Helper()
	fakeKeyscan(t, "x ssh-ed25519 "+keyED)
	srv := addSSH(t, svc, "web-1", "192.0.2.10", 22)
	if _, err := svc.TrustHostKey(context.Background(), 1, srv.ID, fingerprint(keyED)); err != nil {
		t.Fatal(err)
	}
	return srv
}

func wantUbuntu(t *testing.T, f *Facts, at time.Time) {
	t.Helper()
	if f == nil {
		t.Fatal("no facts")
	}
	n := func(v int64) *int64 { return &v }
	up := at.Add(-12 * 24 * time.Hour)
	want := Facts{
		CollectedAt: at, System: "Ubuntu", SystemVersion: "22.04", Family: "Debian",
		Kernel: "5.15.0-91-generic", Architecture: "x86_64", CPUs: n(4), MemoryMB: n(7951),
		RootDisk: &Disk{SizeBytes: 52521566208, UsedBytes: 32038170624, UsedPercent: 62},
		UpSince:  &up, PythonVersion: "3.10.12", PackageManager: "apt", Virtualization: "kvm",
		TimeZone: "WIB", UTCOffset: "+0700",
	}
	got, _ := json.Marshal(f)
	wantJSON, _ := json.Marshal(want)
	if string(got) != string(wantJSON) {
		t.Errorf("facts:\n got %s\nwant %s", got, wantJSON)
	}
}

// noSecretUnder fails when the secret is in any file under dir: the
// database, its journal, or anything else mangest keeps there.
func noSecretUnder(t *testing.T, dir string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(b, []byte(factsSecret)) {
			t.Errorf("the secret is in %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func noSecretIn(t *testing.T, what string, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{factsSecret, "API_TOKEN", "10.9.8.7", "/dev/sda2", "facts-user-x"} {
		if bytes.Contains(b, []byte(leak)) {
			t.Errorf("%s holds %q: %s", what, leak, b)
		}
	}
}

func TestCollectFactsKeepsOnlyTheAllowList(t *testing.T) {
	fake := ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), setupReply(""))
	svc, clk, dir, logs := factsService(t, false)
	ctx := context.Background()
	srv := confirmedSSH(t, svc)
	if srv.Facts != nil {
		t.Fatalf("a new server has facts: %+v", srv.Facts)
	}

	got, err := svc.CollectFacts(ctx, 1, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	at := clk.Now().UTC().Truncate(time.Second)
	wantUbuntu(t, got.Facts, at)
	stored, err := svc.Get(ctx, 1, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	wantUbuntu(t, stored.Facts, at)
	list, err := svc.List(ctx, 1, Filter{})
	if err != nil {
		t.Fatal(err)
	}

	calls := fake.Calls(t)
	if len(calls) != 1 || !strings.Contains(calls[0], "ansible.builtin.setup") ||
		!strings.Contains(calls[0], ansible.SetupArgs) || strings.Contains(calls[0], "--become") {
		t.Errorf("ansible calls %q, want one setup with mangest's arguments and no sudo", calls)
	}
	noSecretIn(t, "the answer", got)
	noSecretIn(t, "the stored server", stored)
	noSecretIn(t, "the list", list)
	if strings.Contains(logs.String(), factsSecret) {
		t.Errorf("the log holds the secret: %s", logs.String())
	}
	noSecretUnder(t, dir)
}

// The facts are read through the server's own known-hosts file, as a test
// reads them.
func TestCollectFactsUsesTheServersOwnKnownHosts(t *testing.T) {
	seen := t.TempDir()
	reply := filepath.Join(seen, "reply")
	if err := os.WriteFile(reply, []byte(setupReply("").Stdout), 0o600); err != nil {
		t.Fatal(err)
	}
	ansibletest.StandIn(t, "ansible", "#!/bin/sh\nprintf '%s\\n' \"$ANSIBLE_SSH_ARGS\" >> "+
		ansibletest.Quote(filepath.Join(seen, "ssh-args"))+"\ncat "+ansibletest.Quote(reply)+"\n")
	svc, _, dir, _ := factsService(t, false)
	srv := confirmedSSH(t, svc)
	if _, err := svc.CollectFacts(context.Background(), 1, srv.ID); err != nil {
		t.Fatal(err)
	}
	args, err := os.ReadFile(filepath.Join(seen, "ssh-args"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(args), "StrictHostKeyChecking=yes") || !strings.Contains(string(args), keyFileOf(dir, srv)) {
		t.Errorf("ssh options %s, want strict checking against %s", args, keyFileOf(dir, srv))
	}
}

func TestCollectFactsNeedsAConfirmedKey(t *testing.T) {
	fake := ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), setupReply(""))
	fakeKeyscan(t, "x ssh-ed25519 "+keyED)
	svc, _, _, _ := factsService(t, false)
	srv := addSSH(t, svc, "web-1", "192.0.2.10", 22)
	_, err := svc.CollectFacts(context.Background(), 1, srv.ID)
	var ue *UntrustedError
	if !errors.As(err, &ue) || len(ue.Servers) != 1 || ue.Servers[0] != (NamedServer{ID: srv.ID, Name: "web-1"}) {
		t.Fatalf("facts of an unconfirmed server: %v", err)
	}
	if calls := fake.Calls(t); len(calls) != 0 {
		t.Errorf("ansible ran: %q", calls)
	}
}

// runningRun puts srv in a run that has not finished, and returns its id.
func runningRun(t *testing.T, db *sql.DB, srv Server) int64 {
	t.Helper()
	fileSource(t, db)
	res, err := db.Exec(`INSERT INTO runs (project_id, repository_id, playbook, arguments_json, dry_run,
		tags_json, skip_tags_json, timeout_seconds, status, reason, message, notes_json, commit_hash,
		used_last_commit, ansible_version, started_by, started_at, finished_at, exit_code)
		VALUES (1, 7, 'playbooks/ping.yml', '{}', 0, '[]', '[]', 1800, 'running', NULL, '', '[]', 'abc', 0, '2.21.0',
		'admin', '2026-12-06T00:00:00Z', NULL, NULL)`)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	if _, err := db.Exec(`INSERT INTO run_servers (run_id, position, server_id, server_name) VALUES (?, 0, ?, ?)`,
		id, srv.ID, srv.Name); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestCollectFactsOfABusyServerIsRefused(t *testing.T) {
	fake := ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), setupReply(""))
	svc, _, _, _ := factsService(t, false)
	srv := confirmedSSH(t, svc)
	run := runningRun(t, svc.db, srv)
	_, err := svc.CollectFacts(context.Background(), 1, srv.ID)
	var busy *BusyError
	if !errors.As(err, &busy) || *busy != (BusyError{ID: srv.ID, Name: "web-1", RunID: run}) {
		t.Fatalf("facts of a busy server: %v", err)
	}
	if calls := fake.Calls(t); len(calls) != 0 {
		t.Errorf("ansible ran: %q", calls)
	}
}

func TestCollectFactsOfAServerThatIsNotThere(t *testing.T) {
	svc, _, _, _ := factsService(t, false)
	if _, err := svc.CollectFacts(context.Background(), 1, 99); !errors.Is(err, ErrNotFound) {
		t.Fatalf("facts of no server: %v", err)
	}
}

// A read that fails says so in plain words, quotes nothing Ansible
// printed, and keeps the facts read before.
func TestCollectFactsThatFail(t *testing.T) {
	for _, c := range []struct {
		name  string
		reply ansibletest.Reply
		want  string
	}{
		{"unreachable", ansibletest.Recorded(t, "ping-refused"), "mangest could not connect to 192.0.2.10 on port 22."},
		{"login refused", ansibletest.Recorded(t, "ping-denied"), "The server refused the login as deploy."},
		{"setup failed", setupReply(`, "failed": true, "msg": "setup broke near ` + factsSecret + `"`), "mangest reached web-1 but could not read its facts."},
		{"Ansible printed nothing", ansibletest.Reply{Stderr: "ERROR! " + factsSecret, Exit: 1}, "Ansible stopped before it could read the facts of web-1."},
	} {
		t.Run(c.name, func(t *testing.T) {
			ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), setupReply(""))
			svc, clk, dir, logs := factsService(t, false)
			ctx := context.Background()
			srv := confirmedSSH(t, svc)
			if _, err := svc.CollectFacts(ctx, 1, srv.ID); err != nil {
				t.Fatal(err)
			}
			before := clk.Now().UTC().Truncate(time.Second)
			clk.Add(time.Hour)

			ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), c.reply)
			_, err := svc.CollectFacts(ctx, 1, srv.ID)
			var fe *FactsError
			if !errors.As(err, &fe) || fe.Name != "web-1" || !strings.HasPrefix(fe.Message, c.want) {
				t.Fatalf("got %v, want a FactsError starting %q", err, c.want)
			}
			if strings.Contains(fe.Message, factsSecret) {
				t.Errorf("the message quotes Ansible: %s", fe.Message)
			}
			stored, _ := svc.Get(ctx, 1, srv.ID)
			wantUbuntu(t, stored.Facts, before)
			if strings.Contains(logs.String(), factsSecret) {
				t.Errorf("the log holds the secret: %s", logs.String())
			}
			noSecretUnder(t, dir)
		})
	}
}

// After a connection test that ends ready, the facts are read in the same
// call, when mangest is set to.
func TestFactsAfterAReadyTest(t *testing.T) {
	t.Run("ready", func(t *testing.T) {
		ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), setupReply(""))
		svc, clk, _, _ := factsService(t, true)
		srv := confirmedSSH(t, svc)
		got, err := svc.Retest(context.Background(), 1, srv.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != ServerReady {
			t.Fatalf("status %s", got.Status)
		}
		wantUbuntu(t, got.Facts, clk.Now().UTC().Truncate(time.Second))
	})
	t.Run("not ready", func(t *testing.T) {
		fake := ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-refused"), setupReply(""))
		svc, _, _, _ := factsService(t, true)
		srv := confirmedSSH(t, svc)
		got, err := svc.Retest(context.Background(), 1, srv.ID)
		if err != nil || got.Status != ServerUnreachable || got.Facts != nil {
			t.Fatalf("after a failed test %+v, %v", got, err)
		}
		if calls := fake.Calls(t); len(calls) != 1 {
			t.Errorf("ansible calls %q, want the ping only", calls)
		}
	})
	t.Run("busy", func(t *testing.T) {
		fake := ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), setupReply(""))
		svc, _, _, _ := factsService(t, true)
		srv := confirmedSSH(t, svc)
		runningRun(t, svc.db, srv)
		got, err := svc.Retest(context.Background(), 1, srv.ID)
		if err != nil || got.Status != ServerReady || got.Facts != nil {
			t.Fatalf("test of a busy server %+v, %v", got, err)
		}
		if calls := fake.Calls(t); len(calls) != 1 {
			t.Errorf("ansible calls %q, want the ping only", calls)
		}
	})
	t.Run("the read fails", func(t *testing.T) {
		ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), setupReply(`, "failed": true, "msg": "broke"`))
		svc, _, _, _ := factsService(t, true)
		srv := confirmedSSH(t, svc)
		got, err := svc.Retest(context.Background(), 1, srv.ID)
		if err != nil || got.Status != ServerReady || got.Facts != nil {
			t.Fatalf("a test whose facts failed %+v, %v", got, err)
		}
	})
	t.Run("not set to", func(t *testing.T) {
		fake := ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), setupReply(""))
		svc, _, _, _ := factsService(t, false)
		srv := confirmedSSH(t, svc)
		if got, err := svc.Retest(context.Background(), 1, srv.ID); err != nil || got.Facts != nil {
			t.Fatalf("%+v, %v", got, err)
		}
		if calls := fake.Calls(t); len(calls) != 1 {
			t.Errorf("ansible calls %q, want the ping only", calls)
		}
	})
}

// A change of address, port or connection loses the facts where the host
// key is lost; other changes keep them.
func TestFactsLostWithTheAddress(t *testing.T) {
	addr, port, name := "192.0.2.77", 2200, "web-9"
	for _, c := range []struct {
		name   string
		change Change
		keep   bool
	}{
		{"address", Change{Address: &addr}, false},
		{"port", Change{SSHPort: &port}, false},
		{"name", Change{Name: &name}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), setupReply(""))
			svc, _, _, _ := factsService(t, false)
			ctx := context.Background()
			srv := confirmedSSH(t, svc)
			if _, err := svc.CollectFacts(ctx, 1, srv.ID); err != nil {
				t.Fatal(err)
			}
			got, err := svc.Update(ctx, 1, srv.ID, c.change)
			if err != nil {
				t.Fatal(err)
			}
			stored, _ := svc.Get(ctx, 1, srv.ID)
			if c.keep != (got.Facts != nil) || c.keep != (stored.Facts != nil) {
				t.Errorf("answer %+v, stored %+v; want kept: %v", got.Facts, stored.Facts, c.keep)
			}
		})
	}
	t.Run("sync", func(t *testing.T) {
		ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), setupReply(""))
		fakeKeyscan(t, "x ssh-ed25519 "+keyED)
		svc, _, _, _ := factsService(t, false)
		ctx := context.Background()
		set := fileSource(t, svc.db)
		host := FileHost{Name: "web-1", Address: "192.0.2.10", SSHPort: 22, SSHUser: "deploy", Connection: ConnectionSSH}
		id := applyFile(t, svc, set, host).Test[0]
		if _, err := svc.TrustHostKey(ctx, 1, id, fingerprint(keyED)); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.db.Exec(`UPDATE servers SET facts_json = '{"collected_at": "2026-12-06T00:00:00Z", "system": "Ubuntu"}' WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
		host.Groups = []string{"web"}
		applyFile(t, svc, set, host)
		if got, _ := svc.Get(ctx, 1, id); got.Facts == nil || got.Facts.System != "Ubuntu" {
			t.Fatalf("a groups change lost the facts: %+v", got.Facts)
		}
		host.Address = "192.0.2.99"
		applyFile(t, svc, set, host)
		if got, _ := svc.Get(ctx, 1, id); got.Facts != nil {
			t.Errorf("after an address change %+v", got.Facts)
		}
	})
}

// A local server's facts come from this machine, through real Ansible,
// when it is added and when asked.
func TestFactsOfThisMachine(t *testing.T) {
	svc, _, _, _ := factsService(t, true)
	ctx := context.Background()
	t.Setenv("MANGEST_FACTS_TEST_SECRET", factsSecret)
	srv, err := svc.Create(ctx, 1, input("this-machine", ConnectionLocal))
	if err != nil {
		t.Fatal(err)
	}
	if srv.Status != ServerReady || srv.Facts == nil || srv.Facts.System == "" || srv.Facts.Kernel == "" || srv.Facts.CPUs == nil {
		t.Fatalf("a new local server: status %s, facts %+v", srv.Status, srv.Facts)
	}
	again, err := svc.CollectFacts(ctx, 1, srv.ID)
	if err != nil || again.Facts == nil || again.Facts.System != srv.Facts.System {
		t.Fatalf("facts read again: %+v, %v", again.Facts, err)
	}
	noSecretIn(t, "the answer", again)
}
