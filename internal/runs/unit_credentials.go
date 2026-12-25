package runs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"

	"mangest/internal/credentials"
	"mangest/internal/sandbox"
)

func unitKeyPath(instance string, credential int64) string {
	return fmt.Sprintf("/run/credentials/mangest-run@%s.service/run_ssh_%d", instance, credential)
}

func (s *Service) prepareUnit(ctx context.Context, id int64, c checked, spec *sandbox.Spec, out *output) (*sandbox.Unit, error) {
	dir := s.Dir(id)
	if len(c.SecretFields) == 0 && !spec.SSH {
		return s.systemd.Prepare(id, dir, *spec, out)
	}
	// Vault redaction requires a repository read outside the unit. Never invoke
	// that reader or let a task variable supply a global become password.
	for _, cid := range c.SecretFields {
		if _, err := s.creds.ValidateRef(ctx, c.ProjectID, cid, credentials.KindSecret); err != nil {
			return nil, &prepareError{"Nothing ran. Choose a stored secret from this project for each task variable."}
		}
	}

	spec.SecretVars = len(c.SecretFields) > 0
	for _, srv := range c.Servers {
		if srv.BecomeCredentialID != nil {
			spec.BecomeOverlay = true
		}
	}
	if spec.SecretVars || spec.BecomeOverlay {
		spec.CredentialRun = id
	}
	path := filepath.Join(dir, ".secrets")
	// Type=exec start waits for PID 1 to copy the credentials. Scope cleanup
	// to this unit, including a failed or ambiguous start, before polling it.
	manager := *s.systemd
	control := manager.Control
	manager.Control = func(ctx context.Context, args ...string) (string, error) {
		result, err := control(ctx, args...)
		if args[0] == "start" {
			err = errors.Join(err, removeTree(path))
		}
		return result, err
	}
	unit, err := manager.Prepare(id, dir, *spec, out)
	if err != nil {
		return nil, err
	}
	// Prepare creates a fresh private directory after validating the checkout.
	// prepareCredentials sets a followed file's KeyFile to the service-side
	// key; the unit uses its own credential path, and the request's File
	// must stay as given.
	if c.File != nil {
		f := *c.File
		c.File = &f
	}
	values, pass, overlay, vault, extra, _, err := s.prepareCredentials(ctx, path, c, nil)
	if err != nil || pass != "" || (overlay != "") != spec.BecomeOverlay || vault != "" || (extra != "") != spec.SecretVars {
		return nil, errors.Join(&prepareError{"Nothing ran. Check the stored credentials for this run."}, unit.Close())
	}
	if !validUnitSources(path, c, *spec) || !s.matchUnitCredentials(ctx, id, c) {
		return nil, errors.Join(&prepareError{"Nothing ran. Check the size and current versions of the stored credentials."}, unit.Close())
	}
	out.values = newValueHider(values)
	return unit, nil
}

// PID 1 copies the entire directory, with a 1 MiB aggregate limit.
func validUnitSources(path string, c checked, spec sandbox.Spec) bool {
	expected := map[string]bool{}
	if spec.SecretVars {
		expected["secret_args.json"] = true
	}
	if spec.BecomeOverlay {
		expected["become_hosts.yml"] = true
	}
	for _, srv := range c.Servers {
		if srv.SSHCredentialID != nil {
			expected[fmt.Sprintf("ssh_%d", *srv.SSHCredentialID)] = true
		}
	}
	entries, err := os.ReadDir(path)
	if err != nil || len(entries) != len(expected) {
		return false
	}
	var size int64
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil || !expected[entry.Name()] || info.Mode() != 0600 || info.Size() == 0 {
			return false
		}
		size += info.Size() + int64(len("run_")+len(entry.Name()))
	}
	return size <= 1<<20
}

// A credential can rotate while the checkout is being exported. Only hand
// off the values named by the recorded manifest, never their replacements.
func (s *Service) matchUnitCredentials(ctx context.Context, id int64, c checked) bool {
	ev, err := s.Evidence(ctx, id)
	var manifest Manifest
	if err != nil || json.Unmarshal(ev.Manifest, &manifest) != nil {
		return false
	}
	recorded := credentialSet{}
	add := func(ref *CredentialRecord) {
		if ref != nil {
			recorded[ref.ID] = *ref
		}
	}
	for _, v := range manifest.Inputs.Values {
		add(v.Credential)
	}
	for _, srv := range manifest.Servers {
		add(srv.SSHCredential)
		add(srv.BecomeCredential)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false
	}
	current, err := credentialsOf(ctx, tx, c)
	return tx.Rollback() == nil && err == nil && maps.Equal(current, recorded)
}
