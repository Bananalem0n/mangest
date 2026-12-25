package servers

import (
	"context"
	"errors"
	"os"
	"testing"

	"mangest/internal/ansible"
	"mangest/internal/sandbox"
)

// Under a required read manager, only an ssh server whose followed file and
// record name the same positive stored key, with its host key confirmed,
// no key path and no sudo password, gets past withFile's upfront check.
// Every other one is refused before the repository is exported.
func TestIsolatedSSHRefusedBeforeExport(t *testing.T) {
	files := &isolatedSSHFiles{}
	s := Service{
		isolation: sandbox.ModeRequired,
		reads: &sandbox.Reads{DataDir: t.TempDir(), Manager: &sandbox.Systemd{GroupID: os.Getgid(), Control: func(context.Context, ...string) (string, error) {
			t.Fatal("unexpected unit")
			return "", nil
		}}},
		files: files,
	}
	id, other, zero, minus := int64(7), int64(8), int64(0), int64(-7)
	for _, c := range []struct {
		name   string
		change func(*Server, *fileInputs)
	}{
		{"file names another key", func(_ *Server, f *fileInputs) { f.sshCred = &other }},
		{"server names another key", func(s *Server, _ *fileInputs) { s.SSHCredentialID = &other }},
		{"file names no key", func(_ *Server, f *fileInputs) { f.sshCred = nil }},
		{"server names no key", func(s *Server, _ *fileInputs) { s.SSHCredentialID = nil }},
		{"zero key", func(s *Server, f *fileInputs) { s.SSHCredentialID, f.sshCred = &zero, &zero }},
		{"negative key", func(s *Server, f *fileInputs) { s.SSHCredentialID, f.sshCred = &minus, &minus }},
		{"server key path", func(s *Server, _ *fileInputs) { s.SSHKeyPath = "/home/me/.ssh/id_ed25519" }},
		{"file key path", func(_ *Server, f *fileInputs) { f.key = "/home/me/.ssh/id_ed25519" }},
		{"server sudo password", func(s *Server, _ *fileInputs) { s.BecomeCredentialID = &other }},
		{"file sudo password", func(_ *Server, f *fileInputs) { f.becomeCred = &other }},
		{"host key changed", func(s *Server, _ *fileInputs) { s.HostKeyState = HostKeyChanged }},
		{"host key changed and kept", func(s *Server, _ *fileInputs) { s.HostKeyState, s.keyKept = HostKeyChanged, true }},
		{"host key only seen", func(s *Server, _ *fileInputs) { s.HostKeyState, s.HostKeyTrusted = HostKeySeen, false }},
		{"no host key", func(s *Server, _ *fileInputs) { s.HostKeyState, s.HostKeyTrusted = HostKeyNone, false }},
		{"confirmed state not trusted", func(s *Server, _ *fileInputs) { s.HostKeyTrusted = false }},
		{"local with the key", func(s *Server, _ *fileInputs) { s.Connection = ConnectionLocal }},
	} {
		srv := Server{Connection: ConnectionSSH, HostKeyTrusted: true, HostKeyState: HostKeyConfirmed, SSHCredentialID: &id}
		f := fileInputs{repo: 1, path: "inventory/hosts.ini", commit: "0123456789abcdef", sshCred: &id}
		c.change(&srv, &f)
		_, _, err := s.withFile(t.Context(), srv, f, func(Server, *ansible.FileInventory) error {
			t.Fatal("unexpected module")
			return nil
		})
		if !errors.Is(err, sandbox.ErrReadCredentials) || !errors.Is(err, sandbox.ErrReadIsolation) {
			t.Errorf("%s: %v, want a refusal", c.name, err)
		}
	}
	if files.calls != 0 {
		t.Fatalf("Export calls = %d, want 0", files.calls)
	}
}

// connectIsolatedSSH refuses a server it was not meant for, whatever the
// caller: nothing is resolved and no unit runs.
func TestIsolatedSSHConnectRefusesIneligible(t *testing.T) {
	reads := &sandbox.Reads{DataDir: t.TempDir(), Manager: &sandbox.Systemd{GroupID: os.Getgid(), Control: func(context.Context, ...string) (string, error) {
		t.Fatal("unexpected unit")
		return "", nil
	}}}
	s := &Service{}
	id := int64(7)
	for _, c := range []struct {
		name   string
		change func(*Server)
	}{
		{"key path", func(s *Server) { s.SSHKeyPath = "/home/me/.ssh/id_ed25519" }},
		{"sudo password", func(s *Server) { s.BecomeCredentialID = &id }},
		{"no key", func(s *Server) { s.SSHCredentialID = nil }},
		{"changed", func(s *Server) { s.HostKeyState = HostKeyChanged }},
		{"local", func(s *Server) { s.Connection = ConnectionLocal }},
		{"no user", func(s *Server) { s.SSHUser = "" }},
		{"option user", func(s *Server) { s.SSHUser = "-oProxyCommand=x" }},
		{"bad address", func(s *Server) { s.Address = "-oProxyCommand=x" }},
		{"bad name", func(s *Server) { s.Name = "-x" }},
	} {
		srv := Server{ID: 3, ProjectID: 1, Name: "web-1", Connection: ConnectionSSH, Address: "192.0.2.10", SSHUser: "deploy", SSHPort: 22,
			HostKeyTrusted: true, HostKeyState: HostKeyConfirmed, SSHCredentialID: &id}
		c.change(&srv)
		err := s.connectIsolatedSSH(t.Context(), reads, Tester{}, srv, &ansible.FileInventory{}, func(Tester, Server, *ansible.FileInventory) error {
			t.Fatal("unexpected test")
			return nil
		})
		if !errors.Is(err, sandbox.ErrReadCredentials) {
			t.Errorf("%s: %v, want a refusal", c.name, err)
		}
	}
}
