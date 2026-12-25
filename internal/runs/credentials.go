package runs

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"mangest/internal/ansible"
	"mangest/internal/credentials"
)

func (s *Service) prepareCredentials(ctx context.Context, secretsDir string, c checked, inventory []byte) (secrets []string, becomePassFile, becomeOverlayFile, vaultPassFile, secretExtraVars string, updatedInv []byte, err error) {
	updatedInv = inventory
	needed := len(c.SecretFields) > 0 || (c.File != nil && (c.File.SSHCredentialID != nil || c.File.BecomeCredentialID != nil))
	if !needed {
		for _, srv := range c.Servers {
			if srv.SSHCredentialID != nil || srv.BecomeCredentialID != nil {
				needed = true
				break
			}
		}
	}
	if !needed {
		return nil, "", "", "", "", updatedInv, nil
	}
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		return nil, "", "", "", "", nil, fmt.Errorf("create run secrets dir: %w", err)
	}

	sshKeyPaths := map[int64]string{}
	writeSSHKey := func(credID int64) (string, error) {
		if p, ok := sshKeyPaths[credID]; ok {
			return p, nil
		}
		_, val, err := s.creds.Resolve(ctx, c.ProjectID, credID, credentials.KindSSHKey)
		if err != nil {
			return "", err
		}
		p := filepath.Join(secretsDir, fmt.Sprintf("ssh_%d", credID))
		if err := os.WriteFile(p, []byte(val), 0o600); err != nil {
			return "", fmt.Errorf("write run ssh key: %w", err)
		}
		for _, line := range strings.Split(val, "\n") {
			trimmed := strings.TrimSpace(line)
			if len(trimmed) >= ansible.MinSecretLength && !strings.HasPrefix(trimmed, "-----") {
				secrets = append(secrets, trimmed)
			}
		}
		sshKeyPaths[credID] = p
		return p, nil
	}

	if c.File != nil {
		if c.File.SSHCredentialID != nil {
			p, err := writeSSHKey(*c.File.SSHCredentialID)
			if err != nil {
				return nil, "", "", "", "", nil, err
			}
			c.File.KeyFile = p
		}
		if c.File.BecomeCredentialID != nil {
			_, val, err := s.creds.Resolve(ctx, c.ProjectID, *c.File.BecomeCredentialID, credentials.KindBecomePassword)
			if err != nil {
				return nil, "", "", "", "", nil, err
			}
			p := filepath.Join(secretsDir, "become_pass")
			if err := os.WriteFile(p, []byte(val), 0o600); err != nil {
				return nil, "", "", "", "", nil, fmt.Errorf("write run become password: %w", err)
			}
			becomePassFile = p
			secrets = append(secrets, val)
		}
	} else {
		hasSSH := false
		hasBecome := false
		for _, srv := range c.Servers {
			if srv.SSHCredentialID != nil {
				hasSSH = true
			}
			if srv.BecomeCredentialID != nil {
				hasBecome = true
			}
		}
		if hasSSH {
			hosts := make([]ansible.Host, len(c.Servers))
			for i, srv := range c.Servers {
				h := srv.AnsibleHost()
				if srv.SSHCredentialID != nil {
					p, err := writeSSHKey(*srv.SSHCredentialID)
					if err != nil {
						return nil, "", "", "", "", nil, err
					}
					h.KeyFile = p
				}
				hosts[i] = h
			}
			updatedInv, err = ansible.Inventory(hosts)
			if err != nil {
				return nil, "", "", "", "", nil, fmt.Errorf("runs: build credential inventory: %w", err)
			}
		}
		if hasBecome {
			resolvedBecome := map[int64]string{}
			hostPasswords := map[string]string{}
			for _, srv := range c.Servers {
				if srv.BecomeCredentialID == nil {
					continue
				}
				cid := *srv.BecomeCredentialID
				val, ok := resolvedBecome[cid]
				if !ok {
					_, val, err = s.creds.Resolve(ctx, c.ProjectID, cid, credentials.KindBecomePassword)
					if err != nil {
						return nil, "", "", "", "", nil, err
					}
					resolvedBecome[cid] = val
					secrets = append(secrets, val)
				}
				hostPasswords[srv.Name] = val
			}
			p := filepath.Join(secretsDir, "become_hosts.yml")
			if err := ansible.WriteBecomeOverlay(p, hostPasswords); err != nil {
				return nil, "", "", "", "", nil, fmt.Errorf("write run become overlay: %w", err)
			}
			becomeOverlayFile = p
		}
	}

	if len(c.SecretFields) > 0 {
		varNames := make([]string, 0, len(c.SecretFields))
		for k := range c.SecretFields {
			varNames = append(varNames, k)
		}
		sort.Strings(varNames)
		secretVars := map[string]any{}
		for _, varName := range varNames {
			credID := c.SecretFields[varName]
			kind, val, err := s.creds.Resolve(ctx, c.ProjectID, credID)
			if err != nil {
				return nil, "", "", "", "", nil, err
			}
			secrets = append(secrets, val)
			secretVars[varName] = val
			if kind == credentials.KindVaultPassword && vaultPassFile == "" {
				vp := filepath.Join(secretsDir, "vault_pass")
				if err := os.WriteFile(vp, []byte(val), 0o600); err != nil {
					return nil, "", "", "", "", nil, fmt.Errorf("write vault password: %w", err)
				}
				vaultPassFile = vp
			}
			if kind == credentials.KindBecomePassword && becomePassFile == "" {
				bp := filepath.Join(secretsDir, "become_pass")
				if err := os.WriteFile(bp, []byte(val), 0o600); err != nil {
					return nil, "", "", "", "", nil, fmt.Errorf("write become password: %w", err)
				}
				becomePassFile = bp
			}
		}
		b, err := ansible.ExtraVars(secretVars)
		if err != nil {
			return nil, "", "", "", "", nil, fmt.Errorf("encode secret extra vars: %w", err)
		}
		sp := filepath.Join(secretsDir, "secret_args.json")
		if err := os.WriteFile(sp, b, 0o600); err != nil {
			return nil, "", "", "", "", nil, fmt.Errorf("write secret extra vars: %w", err)
		}
		secretExtraVars = sp
	}
	return secrets, becomePassFile, becomeOverlayFile, vaultPassFile, secretExtraVars, updatedInv, nil
}
