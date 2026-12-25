package servers

import (
	"context"
	"errors"
	"os"
	"testing"

	"mangest/internal/ansible"
	"mangest/internal/sandbox"
)

// isolatedSSHFiles is a Files that counts its calls and fails with a
// sentinel. Reaching it shows withFile got past its upfront refusal.
type isolatedSSHFiles struct{ calls int }

var errIsolatedSSHExport = errors.New("sentinel export failure")

func (f *isolatedSSHFiles) Export(context.Context, int64, string, string) error {
	f.calls++
	return errIsolatedSSHExport
}

// A followed SSH server with a stored SSH credential, a trusted host key, no
// key path and no privilege escalation, under a required read manager, is
// eligible for the isolated preflight: withFile must not refuse it upfront
// with ErrReadCredentials.
func TestIsolatedSSHEligibleWithMatchingStoredCredential(t *testing.T) {
	id := int64(7)
	files := &isolatedSSHFiles{}
	s := Service{
		isolation: sandbox.ModeRequired,
		reads: &sandbox.Reads{DataDir: t.TempDir(), Manager: &sandbox.Systemd{GroupID: os.Getgid(), Control: func(context.Context, ...string) (string, error) {
			t.Fatal("unexpected unit")
			return "", nil
		}}},
		files: files,
	}
	srv := Server{
		Connection:      ConnectionSSH,
		HostKeyTrusted:  true,
		HostKeyState:    HostKeyConfirmed,
		SSHCredentialID: &id,
	}
	f := fileInputs{repo: 1, path: "inventory/hosts.ini", commit: "0123456789abcdef", sshCred: &id}

	_, _, err := s.withFile(t.Context(), srv, f, func(Server, *ansible.FileInventory) error {
		t.Fatal("unexpected module")
		return nil
	})
	if errors.Is(err, sandbox.ErrReadCredentials) {
		t.Fatalf("withFile refused upfront with %v; want it to reach the repository export", err)
	}
	if files.calls != 1 {
		t.Fatalf("Export calls = %d, want 1", files.calls)
	}
}
