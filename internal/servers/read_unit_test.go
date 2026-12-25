package servers

import (
	"context"
	"errors"
	"os"
	"testing"

	"mangest/internal/ansible"
	"mangest/internal/sandbox"
)

func TestReadCredentialsRefusedBeforeExport(t *testing.T) {
	s := Service{isolation: sandbox.ModeRequired, reads: &sandbox.Reads{DataDir: t.TempDir(), Manager: &sandbox.Systemd{GroupID: os.Getgid(), Control: func(context.Context, ...string) (string, error) { t.Fatal("unexpected unit"); return "", nil }}}}
	id := int64(1)
	local := Server{Connection: ConnectionLocal}
	for _, in := range []struct {
		srv  Server
		file fileInputs
	}{
		{local, fileInputs{key: "not-opened"}}, {local, fileInputs{sshCred: &id}}, {local, fileInputs{becomeCred: &id}},
		{Server{Connection: ConnectionSSH}, fileInputs{}},
		{Server{Connection: ConnectionLocal, UsesSudo: true}, fileInputs{}},
		{Server{Connection: ConnectionLocal, SSHCredentialID: &id}, fileInputs{}},
		{Server{Connection: ConnectionLocal, BecomeCredentialID: &id}, fileInputs{}},
	} {
		_, _, err := s.withFile(t.Context(), in.srv, in.file, func(Server, *ansible.FileInventory) error { t.Fatal("unexpected module"); return nil })
		if !errors.Is(err, sandbox.ErrReadCredentials) || !errors.Is(err, sandbox.ErrReadIsolation) {
			t.Fatal(err)
		}
	}
}
