package runs

import (
	"os"
	"regexp"
	"strings"

	"mangest/internal/sandbox"
	"mangest/internal/servers"
)

// IsolationUnavailableMessage is the message of a run refused because
// --runner-isolation is required and no backend works.
const IsolationUnavailableMessage = "mangest could not start this run in its sandbox, so nothing ran. Ask an admin to check the runner, then start the run again."

// isolationError is a refused run. Its text carries the capability's
// reason, the raw detail Start returns and the API logs; the run itself
// says IsolationUnavailableMessage.
type isolationError struct{ reason string }

func (e *isolationError) Error() string {
	return "runs: no runner sandbox: " + e.reason
}

var unitVariable = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

func (s *Service) checkIsolation(c *checked) error {
	cap := s.probe()
	d := sandbox.Decide(s.isolation, cap)
	if d.Refuse || (s.isolation == sandbox.ModeAuto && s.systemd != nil && !d.Use) {
		return &isolationError{reason: d.Reason}
	}
	if !d.Use {
		return nil
	}
	if cap.Backend != "systemd" || s.systemd == nil || s.systemd.Control == nil {
		return &isolationError{reason: "runner backend not configured"}
	}
	if c.File != nil {
		if err := s.checkUnitFile(c); err != nil {
			return err
		}
	}
	for name, id := range c.SecretFields {
		_, duplicate := c.arguments[name]
		if s.creds == nil || id <= 0 || duplicate || !unitVariable.MatchString(name) || strings.HasPrefix(name, "ansible_") || strings.HasPrefix(name, "mangest_") {
			return &prepareError{"Nothing ran. Check the stored credentials and their variable names."}
		}
	}
	local, remote := false, false
	for _, srv := range c.Servers {
		if srv.SSHKeyPath != "" {
			return &prepareError{"Nothing ran. Store the SSH key as a credential instead of using a key path."}
		}
		switch srv.Connection {
		case servers.ConnectionLocal:
			local = true
			if srv.UsesSudo || srv.SSHCredentialID != nil || srv.BecomeCredentialID != nil {
				return &prepareError{"Nothing ran. Local tasks cannot request SSH keys or elevated privileges in the runner."}
			}
		case servers.ConnectionSSH:
			remote = true
			if s.creds == nil || srv.SSHCredentialID == nil || *srv.SSHCredentialID <= 0 || (srv.BecomeCredentialID != nil && (!srv.UsesSudo || *srv.BecomeCredentialID <= 0)) {
				return &prepareError{"Nothing ran. Check the server's stored SSH key and privilege settings."}
			}
		default:
			return &prepareError{"Nothing ran. Choose a local or SSH connection."}
		}
	}
	if local && remote {
		return &prepareError{"Nothing ran. Run local and SSH targets separately."}
	}
	if info, err := os.Lstat(s.runsDir); err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return &isolationError{reason: "unsafe runner directory"}
	}
	c.unit = true
	return nil
}
