package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"mangest/internal/ansible"
)

func TestIsolatedSSHSpecNeedsFixedConfigSSHNullAndPrivateKnownHosts(t *testing.T) {
	for _, op := range []string{"ssh_ping", "ssh_setup", "ssh_sudo"} {
		t.Run(op, func(t *testing.T) {
			b, err := json.Marshal(Spec{Read: &readSpec{Op: op, Instance: "00123"}})
			if err != nil {
				t.Fatal(err)
			}
			_, env, err := decodeSpec(b)
			if err != nil {
				t.Fatalf("decodeSpec: %v", err)
			}
			vals := map[string]string{}
			for _, kv := range env {
				k, v, _ := strings.Cut(kv, "=")
				if _, dup := vals[k]; dup {
					t.Errorf("%s: duplicate env key %s", op, k)
				}
				vals[k] = v
			}
			cfg, ok := vals["ANSIBLE_CONFIG"]
			if !ok || !filepath.IsAbs(cfg) || strings.HasPrefix(cfg, "/work/src") {
				t.Errorf("%s: ANSIBLE_CONFIG = %q (present=%v), want fixed non-repo absolute path", op, cfg, ok)
			}
			sshArgs, ok := vals["ANSIBLE_SSH_ARGS"]
			if !ok {
				t.Fatalf("%s: missing ANSIBLE_SSH_ARGS", op)
			}
			for _, want := range []string{
				"-F /dev/null",
				"GlobalKnownHostsFile=/dev/null",
				"KnownHostsCommand=none",
				"UpdateHostKeys=no",
				"StrictHostKeyChecking=yes",
				`UserKnownHostsFile="/work/ro/known_hosts"`,
				"BatchMode=yes",
				"IdentitiesOnly=yes",
			} {
				if !strings.Contains(sshArgs, want) {
					t.Errorf("%s: ANSIBLE_SSH_ARGS = %q, want %q", op, sshArgs, want)
				}
			}
			if !slices.Contains(env, "ANSIBLE_HOST_KEY_CHECKING=True") {
				t.Errorf("%s: missing ANSIBLE_HOST_KEY_CHECKING=True", op)
			}
			// Repository ansible.cfg must still be rejected for isolated SSH checks.
			bad, err := json.Marshal(Spec{Read: &readSpec{Op: op, Instance: "00123"}, Config: true})
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := decodeSpec(bad); err == nil {
				t.Errorf("%s: accepted Config=true", op)
			}
		})
	}
}

func TestIsolatedSSHModuleRequiresPrivateKnownHosts(t *testing.T) {
	data := t.TempDir()
	reads := &Reads{DataDir: data, Manager: &Systemd{GroupID: os.Getgid(), Control: func(context.Context, ...string) (string, error) {
		t.Fatal("unexpected unit")
		return "", nil
	}}}
	host := ansible.Host{Name: "web-1", Connection: ansible.ConnectionSSH, Address: "192.0.2.10", User: "deploy", Port: 22}
	call := ansible.ModuleCall{Host: host, Module: "ansible.builtin.ping"}
	valid := []byte("192.0.2.10 ssh-ed25519 " + readSSHHostKey + "\n")
	for _, tc := range []struct {
		name  string
		known []byte
	}{
		{"empty", nil},
		{"two keys", append(append([]byte{}, valid...), valid...)},
		{"wildcard", []byte("* ssh-ed25519 " + readSSHHostKey + "\n")},
		{"cert authority", []byte("@cert-authority 192.0.2.10 ssh-ed25519 " + readSSHHostKey + "\n")},
		{"other host", []byte("192.0.2.11 ssh-ed25519 " + readSSHHostKey + "\n")},
		{"other port", []byte("[192.0.2.10]:2222 ssh-ed25519 " + readSSHHostKey + "\n")},
		{"host list", []byte("192.0.2.10,192.0.2.11 ssh-ed25519 " + readSSHHostKey + "\n")},
		{"comment", []byte("192.0.2.10 ssh-ed25519 " + readSSHHostKey + " user@host\n")},
	} {
		_, err := reads.SSHModule(t.Context(), call, "synthetic-key", tc.known)
		if !errors.Is(err, ErrReadCredentials) || !errors.Is(err, ErrReadIsolation) {
			t.Errorf("%s: got %v, want ErrReadCredentials", tc.name, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(data, "runs")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused check created runs dir: %v", err)
	}
}
