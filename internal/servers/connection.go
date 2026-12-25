package servers

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"mangest/internal/ansible"
	"mangest/internal/credentials"
)

func (s *Service) validateCredentialRefs(ctx context.Context, project int64, sshCredID, becomeCredID *int64) error {
	if sshCredID == nil && becomeCredID == nil {
		return nil
	}
	if s.creds == nil {
		return errors.New("servers: credentials service is not configured")
	}
	if sshCredID != nil {
		if _, err := s.creds.ValidateRef(ctx, project, *sshCredID, credentials.KindSSHKey); err != nil {
			return err
		}
	}
	if becomeCredID != nil {
		if _, err := s.creds.ValidateRef(ctx, project, *becomeCredID, credentials.KindBecomePassword); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) runTester(ctx context.Context, srv Server, file *ansible.FileInventory) (Test, error) {
	var res Test
	becomeSecret, err := s.connect(ctx, srv, file, true, func(t Tester, srv Server, file *ansible.FileInventory) error {
		var err error
		res, err = t.RunWith(ctx, srv, file)
		return err
	})
	if becomeSecret != "" {
		for i := range res.Checks {
			res.Checks[i].Message = strings.ReplaceAll(res.Checks[i].Message, becomeSecret, "[secret hidden]")
			res.Checks[i].Detail = strings.ReplaceAll(res.Checks[i].Detail, becomeSecret, "[secret hidden]")
		}
	}
	return res, err
}

// connect calls fn with what a connection to srv uses: a tester that reads
// the server's own key file and nothing else, and srv and file with its
// ssh credential written to a temporary folder, removed once fn returns.
// With become, the sudo password credential is written too, and returned
// for the caller to hide from what it keeps.
func (s *Service) connect(ctx context.Context, srv Server, file *ansible.FileInventory, become bool,
	fn func(t Tester, srv Server, file *ansible.FileInventory) error) (becomeSecret string, err error) {
	t := s.tester
	if file != nil {
		reads, err := s.reads.Select(s.isolation)
		if err != nil {
			return "", err
		}
		if reads != nil {
			// withFile let an ssh server this far only after its file
			// was read to give it as saved.
			if srv.Connection == ConnectionSSH {
				return "", s.connectIsolatedSSH(ctx, reads, t, srv, file, fn)
			}
			t.module = reads.Module
			return "", fn(t, srv, file)
		}
	}
	t.KnownHostsFile = s.keyFile(srv.ProjectID, srv.ID)
	becomeCred := srv.BecomeCredentialID
	if !become {
		becomeCred = nil
	}
	if (srv.SSHCredentialID == nil && becomeCred == nil) || s.creds == nil {
		return "", fn(t, srv, file)
	}
	tmp, err := os.MkdirTemp("", "mangest-testcreds-*")
	if err != nil {
		return "", fmt.Errorf("create temp credential dir: %w", err)
	}
	defer os.RemoveAll(tmp)
	_ = os.Chmod(tmp, 0o700)

	if srv.SSHCredentialID != nil {
		_, keyVal, err := s.creds.Resolve(ctx, srv.ProjectID, *srv.SSHCredentialID, credentials.KindSSHKey)
		if err != nil {
			return "", err
		}
		keyPath := filepath.Join(tmp, "id_key")
		if err := os.WriteFile(keyPath, []byte(keyVal), 0o600); err != nil {
			return "", fmt.Errorf("write temp ssh key: %w", err)
		}
		srv.SSHKeyPath = keyPath
		if file != nil {
			fc := *file
			fc.KeyFile = keyPath
			file = &fc
		}
	}
	if becomeCred != nil {
		_, passVal, err := s.creds.Resolve(ctx, srv.ProjectID, *becomeCred, credentials.KindBecomePassword)
		if err != nil {
			return "", err
		}
		passPath := filepath.Join(tmp, "become_pass")
		if err := os.WriteFile(passPath, []byte(passVal), 0o600); err != nil {
			return "", fmt.Errorf("write temp become password: %w", err)
		}
		t.BecomePasswordFile = passPath
		becomeSecret = passVal
	}
	return becomeSecret, fn(t, srv, file)
}
