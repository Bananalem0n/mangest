//go:build unix

package runs

import (
	"context"
	"os"
	"testing"

	"mangest/internal/credentials"
	"mangest/internal/sandbox"
	"mangest/internal/secrets"
	"mangest/internal/servers"
)

// A followed file of this repository, with one SSH server that has a stored
// key and a confirmed host key, is a run the unit path may take. Nothing
// else is asked for: no vault, no become password, no local target, no key
// path.
func TestIsolatedFileSSH(t *testing.T) {
	s, r := credentialFixture(t, credentials.KindSecret)
	r.SecretFields = nil
	r.ProjectID = 1
	// Seal an inert string as the SSH key's body. credentials.Create parses
	// keys, so the row is written directly, as TestUnitCredentialSSH does.
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	s.creds, err = credentials.New(s.db, key)
	if err != nil {
		t.Fatal(err)
	}
	ct, n, err := key.Seal([]byte("dummy-key-body-only"), secrets.AAD(1, 2, credentials.KindSSHKey))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO credentials(id,project_id,name,kind,ciphertext,nonce,created_at,updated_at) VALUES(2,1,'key fixture','ssh_key',?,?, '2026-12-06T00:00:00Z','2026-12-06T00:00:00Z')`, ct, n); err != nil {
		t.Fatal(err)
	}
	kid := int64(2)
	r.Servers[0] = servers.Server{ID: 1, ProjectID: 1, Name: "web-1", Connection: servers.ConnectionSSH, SSHPort: 22, SSHUser: "fixture", Address: "fixture.invalid", HostKeyState: servers.HostKeyConfirmed, SSHCredentialID: &kid}
	r.File = &File{Path: "inventory/hosts.yml", SSHCredentialID: &kid, User: "fixture"}
	s.systemd = &sandbox.Systemd{GroupID: os.Getgid(), Control: func(context.Context, ...string) (string, error) {
		t.Fatal("preflight must not dispatch")
		return "", nil
	}}
	c := &checked{Request: r}
	if err := s.checkIsolation(c); err != nil {
		t.Fatalf("checkIsolation refused a followed same-repo file with one trusted SSH server: %v", err)
	}
	if !c.unit {
		t.Fatal("checkIsolation accepted the run but did not choose the unit path")
	}
}
