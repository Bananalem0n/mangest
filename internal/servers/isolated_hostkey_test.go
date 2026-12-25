package servers

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"mangest/internal/sandbox"
	"mangest/internal/store"
)

func TestIsolatedHostKeyRescansRequireSystemdNoDirectFallback(t *testing.T) {
	k := fakeKeyscan(t, threeKeys()...)
	dir := t.TempDir()
	st, err := store.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	svc, err := New(st.DB(), Config{
		RunnerIsolation: sandbox.ModeRequired,
		Reads:           nil,
		KnownHostsFile:  filepath.Join(dir, "known_hosts"),
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := addSSH(t, svc, "web-1", "192.0.2.10", 22)

	if _, err := svc.ProbeHostKey(asAdmin, 1, srv.ID); err == nil {
		t.Error("ProbeHostKey succeeded in required mode without systemd")
	}
	if _, err := svc.TrustHostKey(asAdmin, 1, srv.ID, fingerprint(keyED)); err == nil {
		t.Error("TrustHostKey succeeded in required mode without systemd")
	}
	if _, err := svc.db.Exec(`UPDATE servers SET host_key_trusted = 1, host_key_fingerprint = ?, host_key_type = 'ssh-ed25519',
		host_key_address = '192.0.2.10', host_key_port = 22 WHERE id = ?`, fingerprint(keyED), srv.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.SeeHostKeys(asAdmin, 1, []int64{srv.ID}, "run"); err == nil {
		t.Error("SeeHostKeys succeeded in required mode without systemd")
	}
	if calls := k.calls(t); len(calls) != 0 {
		t.Fatalf("direct ssh-keyscan ran without systemd: %q", calls)
	}
}

func TestIsolatedHostKeyRescansUseSystemdAndNeverFallbackOnFailure(t *testing.T) {
	for _, mode := range []sandbox.Mode{sandbox.ModeRequired, sandbox.ModeAuto} {
		t.Run(string(mode), func(t *testing.T) {
			k := fakeKeyscan(t, threeKeys()...)
			dir := t.TempDir()
			st, err := store.Open(t.Context(), dir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { st.Close() })

			var controlCalls int
			reads := &sandbox.Reads{
				DataDir: t.TempDir(),
				Manager: &sandbox.Systemd{
					GroupID: os.Getgid(),
					Control: func(context.Context, ...string) (string, error) {
						controlCalls++
						return "", errors.New("synthetic systemd failure")
					},
				},
			}
			svc, err := New(st.DB(), Config{
				RunnerIsolation: mode,
				Reads:           reads,
				KnownHostsFile:  filepath.Join(dir, "known_hosts"),
			})
			if err != nil {
				t.Fatal(err)
			}
			srv := addSSH(t, svc, "web-1", "192.0.2.10", 22)

			before := controlCalls
			if _, err := svc.ProbeHostKey(asAdmin, 1, srv.ID); err == nil {
				t.Error("ProbeHostKey succeeded when systemd failed")
			}
			if controlCalls == before {
				t.Error("ProbeHostKey did not invoke systemd")
			}

			before = controlCalls
			if _, err := svc.TrustHostKey(asAdmin, 1, srv.ID, fingerprint(keyED)); err == nil {
				t.Error("TrustHostKey succeeded when systemd failed")
			}
			if controlCalls == before {
				t.Error("TrustHostKey did not invoke systemd")
			}

			if _, err := svc.db.Exec(`UPDATE servers SET host_key_trusted = 1, host_key_fingerprint = ?, host_key_type = 'ssh-ed25519',
				host_key_address = '192.0.2.10', host_key_port = 22 WHERE id = ?`, fingerprint(keyED), srv.ID); err != nil {
				t.Fatal(err)
			}
			before = controlCalls
			if err := svc.SeeHostKeys(asAdmin, 1, []int64{srv.ID}, "run"); err == nil {
				t.Error("SeeHostKeys succeeded when systemd failed")
			}
			if controlCalls == before {
				t.Error("SeeHostKeys did not invoke systemd")
			}

			if calls := k.calls(t); len(calls) != 0 {
				t.Fatalf("direct ssh-keyscan fallback ran: %q", calls)
			}
		})
	}
}
