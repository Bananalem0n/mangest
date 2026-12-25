//go:build unix

package runs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"mangest/internal/credentials"
	"mangest/internal/sandbox"
	"mangest/internal/secrets"
	"mangest/internal/servers"
)

const unitCanary = "synthetic-only-493721"

func credentialFixture(t *testing.T, kind string) (*Service, Request) {
	t.Helper()
	s, r := unitFixture(t)
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	s.creds, err = credentials.New(s.db, key)
	if err != nil {
		t.Fatal(err)
	}
	cred, err := s.creds.Create(t.Context(), 1, "fixture", kind, unitCanary)
	if err != nil {
		t.Fatal(err)
	}
	r.SecretFields = map[string]int64{"fixture_var": cred.ID}
	return s, r
}

func TestUnitCredentialSSH(t *testing.T) {
	s, r := credentialFixture(t, credentials.KindBecomePassword)
	pw := r.SecretFields["fixture_var"]
	r.SecretFields = nil
	// Seal an inert string, never generate or parse a private key.
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	s.creds, err = credentials.New(s.db, key)
	if err != nil {
		t.Fatal(err)
	}
	for id, kind := range map[int64]string{pw: credentials.KindBecomePassword, 2: credentials.KindSSHKey} {
		value := unitCanary
		if id == 2 {
			value = "dummy-key-body-only"
		}
		ct, n, err := key.Seal([]byte(value), secrets.AAD(1, id, kind))
		if err != nil {
			t.Fatal(err)
		}
		if id == 2 {
			_, err = s.db.Exec(`INSERT INTO credentials(id,project_id,name,kind,ciphertext,nonce,created_at,updated_at) VALUES(2,1,'key fixture','ssh_key',?,?, '2026-12-06T00:00:00Z','2026-12-06T00:00:00Z')`, ct, n)
		} else {
			_, err = s.db.Exec(`UPDATE credentials SET ciphertext=?,nonce=? WHERE id=?`, ct, n, id)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	kid := int64(2)
	r.Servers[0] = servers.Server{ID: 1, ProjectID: 1, Name: "web-1", Connection: servers.ConnectionSSH, SSHPort: 22, SSHUser: "fixture", Address: "fixture.invalid", HostKeyState: servers.HostKeyConfirmed, SSHCredentialID: &kid, UsesSudo: true, BecomeCredentialID: &pw}
	known := servers.KeyFile(s.dataDir, 1, 1)
	if err := os.MkdirAll(filepath.Dir(known), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(known, []byte("synthetic-only"), 0600); err != nil {
		t.Fatal(err)
	}
	dir := s.Dir(1)
	started := false
	s.systemd = &sandbox.Systemd{GroupID: os.Getgid(), Control: func(_ context.Context, args ...string) (string, error) {
		switch args[0] {
		case "show":
			return unitOff, nil
		case "start":
			started = true
			for name, expected := range map[string]string{".secrets/ssh_2": "dummy-key-body-only", ".secrets/become_hosts.yml": unitCanary, "ro/inventory.json": "/run/credentials/mangest-run@1.service/run_ssh_2"} {
				b, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil || !strings.Contains(string(b), expected) || strings.Contains(string(b), dir) {
					t.Error("incorrect scoped input", name)
				}
			}
			var spec sandbox.Spec
			b, err := os.ReadFile(filepath.Join(dir, "spec.json"))
			if err != nil || json.Unmarshal(b, &spec) != nil {
				t.Error("spec")
			}
			argv, env, err := spec.Call().UnitCommand()
			if err != nil || !slices.Contains(argv, "/run/credentials/mangest-run@1.service/run_become_hosts.yml") || !slices.Contains(env, "ANSIBLE_CALLBACK_RESULT_FORMAT=json") {
				t.Error("missing private overlay or output protection")
			}
			if err := os.WriteFile(filepath.Join(dir, "out.fifo"), []byte("visible "+unitCanary+" dummy-key-body-only\n"), 0600); err != nil {
				t.Error(err)
			}
			return "", errors.New("synthetic start failure")
		case "stop":
			if _, err := os.Lstat(filepath.Join(dir, ".secrets")); !errors.Is(err, os.ErrNotExist) {
				t.Error("secrets left on failed start")
			}
			return "", nil
		}
		return "", errors.New("unexpected action")
	}}
	run, err := s.Start(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = s.Wait(t.Context(), run.ID)
	run, err = s.Get(t.Context(), run.ID)
	if err != nil || !started || run.Status != StatusFailed || r.Servers[0].SSHKeyPath != "" {
		t.Fatal("unexpected run state")
	}
	ev, err := s.Evidence(t.Context(), run.ID)
	if err != nil || !strings.Contains(string(ev.Manifest), `"key_file":"not set"`) || !strings.Contains(string(ev.Manifest), `"ssh_credential":{"id":2`) || strings.Contains(string(ev.Manifest)+string(ev.Execution), unitCanary) {
		t.Fatal("unexpected run state")
	}
	b, err := os.ReadFile(s.OutputPath(run.ID))
	if err != nil || !strings.Contains(string(b), "visible") || strings.Contains(string(b), unitCanary) || strings.Contains(string(b), "dummy-key-body-only") {
		t.Fatal("unsafe output")
	}
}

func TestUnitCredentialRefusal(t *testing.T) {
	for _, name := range []string{"vault", "become", "git", "reserved", "overlap", "missing", "changed", "large", "cancel", "denied", "stale"} {
		t.Run(name, func(t *testing.T) {
			kind := credentials.KindSecret
			switch name {
			case "vault":
				kind = credentials.KindVaultPassword
			case "become":
				kind = credentials.KindBecomePassword
			case "git":
				kind = credentials.KindGitToken
			}
			s, r := credentialFixture(t, kind)
			cid := r.SecretFields["fixture_var"]
			handoff := false
			r.Handoff = func(context.Context, int64, func(*sql.Tx) error) error {
				handoff = true
				return &RefusedError{Message: "denied"}
			}
			s.systemd = &sandbox.Systemd{GroupID: os.Getgid(), Control: func(_ context.Context, args ...string) (string, error) {
				if args[0] != "show" {
					t.Error("dispatch")
				}
				if name == "stale" {
					return unitDone, nil
				}
				return unitOff, nil
			}}
			switch name {
			case "reserved":
				r.SecretFields = map[string]int64{"ansible_become": cid}
			case "overlap":
				r.Arguments = json.RawMessage(`{"fixture_var":1}`)
			case "missing":
				r.SecretFields["fixture_var"] = 100
			case "changed":
				r.Verify = func(string) error {
					v := "different-synthetic-value"
					_, err := s.creds.Update(t.Context(), 1, cid, nil, &v)
					return err
				}
			case "large":
				v := strings.Repeat("z", 64000)
				if _, err := s.creds.Update(t.Context(), 1, cid, nil, &v); err != nil {
					t.Fatal(err)
				}
				for ch := 'a'; ch <= 'z'; ch++ {
					r.SecretFields[string(ch)] = cid
				}
			case "cancel":
				r.Verify = func(string) error { _, err := s.Cancel(t.Context(), 1); return err }
			}
			run, err := s.Start(t.Context(), r)
			if handoff != (name == "denied") {
				t.Error("wrong handoff decision")
			}
			if name == "cancel" {
				if err != nil || run.Status != StatusCancelled {
					t.Fatal(run.Status, err)
				}
			} else if err == nil || run.Status != StatusFailed || strings.Contains(err.Error(), unitCanary) {
				t.Fatal("expected safe refusal")
			}
			ev, err := s.Evidence(t.Context(), run.ID)
			if err != nil || ev.Execution != nil || ev.HandedAt != nil || strings.Contains(string(ev.Manifest), unitCanary) {
				t.Fatal("unexpected evidence")
			}
			for _, p := range []string{".secrets", "spec.json", "out.fifo", "src", "ro"} {
				if _, err := os.Lstat(filepath.Join(s.Dir(run.ID), p)); !errors.Is(err, os.ErrNotExist) {
					t.Error("left behind", p)
				}
			}
		})
	}
}

func TestUnitCredentialDelivery(t *testing.T) {
	s, r := credentialFixture(t, credentials.KindSecret)
	dir := s.Dir(1)
	src := filepath.Join(dir, ".secrets")
	started, stopped := false, false
	s.systemd = &sandbox.Systemd{GroupID: os.Getgid(), Control: func(ctx context.Context, args ...string) (string, error) {
		switch args[0] {
		case "start":
			started = true
			p := filepath.Join(src, "secret_args.json")
			info, err := os.Lstat(p)
			if err != nil || info.Mode() != 0600 {
				return "", errors.New("missing private input")
			}
			b, err := os.ReadFile(p)
			if err != nil || !strings.Contains(string(b), unitCanary) {
				return "", errors.New("wrong private input")
			}
			for _, name := range []string{"ro/args.json", "ro/inventory.json", "src/ping.yml", "spec.json"} {
				b, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil || strings.Contains(string(b), unitCanary) || strings.Contains(string(b), dir) {
					return "", errors.New("unsafe public input")
				}
				if name == "ro/args.json" && !strings.Contains(string(b), `"ansible_become": false`) {
					return "", errors.New("local escalation not disabled")
				}
			}
			return "", os.WriteFile(filepath.Join(dir, "out.fifo"), []byte("visible "+unitCanary+"\nPLAY RECAP *****\nweb-1                      : ok=1    changed=0    unreachable=0    failed=0    skipped=0    rescued=0    ignored=0   \n"), 0600)
		case "show":
			if !started || stopped {
				return unitOff, nil
			}
			if _, err := os.Lstat(src); !errors.Is(err, os.ErrNotExist) {
				t.Error("source retained after start")
			}
			return unitDone, nil
		case "stop":
			stopped = true
			return "", nil
		}
		return "", errors.New("unexpected command")
	}}
	run, err := s.Start(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	run, err = s.Wait(t.Context(), run.ID)
	if err != nil || run.Status != StatusSucceeded || !started || !stopped {
		t.Fatal(run.Status, err)
	}
	ev, err := s.Evidence(t.Context(), run.ID)
	if err != nil || ev.Execution == nil || strings.Contains(string(ev.Manifest)+string(ev.Execution), unitCanary) {
		t.Fatal("unsafe evidence")
	}
	b, err := os.ReadFile(s.OutputPath(run.ID))
	if err != nil || !strings.Contains(string(b), "visible") || strings.Contains(string(b), unitCanary) {
		t.Fatal("unsafe output")
	}
}
