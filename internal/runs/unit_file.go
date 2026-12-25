package runs

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"mangest/internal/ansible"
	"mangest/internal/sandbox"
	"mangest/internal/servers"
)

// The first release of followed files in the runner takes only what can be
// checked without mangest running Ansible itself: a YAML file of the run's
// own repository, servers reached over ssh with the file's stored key and a
// confirmed host key, and no key path, become password or vault.
const unitFileUnsupported = "Nothing ran. In the sandbox, a followed file must be a .yml or .yaml file of the run's own repository, and every chosen server must use its stored SSH key and a confirmed host key, without a key path or a become password."

func (s *Service) checkUnitFile(c *checked) error {
	f := c.File
	if s.creds == nil || f.Copy != "" || f.RepositoryID != 0 || f.Commit != "" || f.KeyFile != "" || f.BecomeCredentialID != nil ||
		f.SSHCredentialID == nil || *f.SSHCredentialID <= 0 {
		return &prepareError{unitFileUnsupported}
	}
	if path.Clean(f.Path) != f.Path || strings.ContainsAny(f.Path, ",\r\n") || !(strings.HasSuffix(f.Path, ".yml") || strings.HasSuffix(f.Path, ".yaml")) {
		return &prepareError{unitFileUnsupported}
	}
	for _, srv := range c.Servers {
		if srv.ProjectID != c.ProjectID || (f.User != "" && f.User != srv.SSHUser) {
			return &prepareError{unitFileUnsupported}
		}
		if srv.Connection != servers.ConnectionSSH || srv.SSHKeyPath != "" || srv.BecomeCredentialID != nil || srv.HostKeyState != servers.HostKeyConfirmed ||
			srv.SSHCredentialID == nil || *srv.SSHCredentialID != *f.SSHCredentialID {
			return &prepareError{unitFileUnsupported}
		}
	}
	return nil
}

// unitFile checks the run's copy of the followed file and writes, in the
// unit's read-only inputs, what a direct run from the file is given: the
// limit, the overlay and settings with the unit's key path, and a vault
// password that opens nothing. Nothing here runs Ansible on mangest's side:
// the file is checked statically, and its hosts are read in the runner.
func (s *Service) unitFile(ctx context.Context, id int64, inputs, src string, c checked, config string) error {
	if !fileInside(src, c.filePath) {
		return &prepareError{fmt.Sprintf("Nothing ran: the inventory %s is not a file inside the repository at commit %.12s. Make it a plain file in the repository, then start the run again.",
			c.File.Path, c.Commit)}
	}
	refused := func(reason string) error {
		return &prepareError{fmt.Sprintf("Nothing ran: the inventory %s at commit %.12s cannot run in the sandbox. %s", c.File.Path, c.Commit, reason)}
	}
	file := filepath.ToSlash(c.filePath)
	names, err := ansible.CheckUnitFile(src, file)
	if err != nil {
		var ue *ansible.UnitFileError
		if errors.As(err, &ue) {
			return refused(ue.Reason)
		}
		return fmt.Errorf("check the inventory for the runner: %w", err)
	}
	found, err := ansible.VarsFolders(src)
	if err != nil {
		var ol *ansible.OutsideLinkError
		if errors.As(err, &ol) {
			return &prepareError{fmt.Sprintf("Nothing ran: at commit %.12s the repository has a link, %q, to a folder outside it, where Ansible could read inventory variables that mangest cannot hide. Remove the link, then start the run again.",
				c.Commit, ol.Path)}
		}
		return fmt.Errorf("look for the repository's variable files: %w", err)
	}
	if found {
		return refused("The repository has group_vars or host_vars files, which this runner cannot check for secrets yet. Move those variables into the file or into stored credentials.")
	}
	reads, err := (&sandbox.Reads{DataDir: s.dataDir, Manager: s.systemd}).Select(s.isolation)
	if err != nil || reads == nil {
		return &isolationError{reason: "repository reads are not available to the runner"}
	}
	// Uncredentialed: no key, vault password or overlay reaches this read.
	listed, err := reads.Inventory(ctx, ansible.ListCall{Dir: src, File: file, Config: config, Timeout: secretsTimeout})
	if err != nil {
		var le *ansible.ListError
		switch {
		case errors.As(err, &le):
			return &prepareError{fmt.Sprintf("Nothing ran: mangest could not read the inventory %s at commit %.12s in the sandbox. Check the file in the repository, then start the run again.",
				c.File.Path, c.Commit)}
		case errors.Is(err, sandbox.ErrReadIsolation):
			return &isolationError{reason: err.Error()}
		}
		return err
	}
	if err := matchUnitHosts(listed, names, c, config, refused); err != nil {
		return err
	}
	hosts := make([]string, len(c.Servers))
	for i, srv := range c.Servers {
		hosts[i] = srv.Name
	}
	key := unitKeyPath(strconv.FormatInt(id, 10), *c.File.SSHCredentialID)
	if err := ansible.WriteLimit(filepath.Join(inputs, "limit"), hosts); err != nil {
		return err
	}
	if err := ansible.WriteOverlay(filepath.Join(inputs, "overlay.yml"), hosts, c.File.User, key); err != nil {
		return err
	}
	if err := ansible.WriteSettings(filepath.Join(inputs, "settings.json"), c.File.User, key); err != nil {
		return err
	}
	return ansible.WriteVaultFile(filepath.Join(inputs, "vault-password"))
}

// matchUnitHosts holds the runner's read of the file to what mangest read
// when it followed it, and to the static check: the same hosts, each at the
// server's address and port, reached by ssh, with a known user.
func matchUnitHosts(listed []ansible.ListedHost, names []string, c checked, config string, refused func(string) error) error {
	changed := refused("Its hosts no longer match their servers in mangest. Read the file again, then start the run again.")
	if len(listed) != len(names) {
		return changed
	}
	byName := make(map[string]ansible.ListedHost, len(listed))
	for i, h := range listed {
		if h.Name != names[i] {
			return changed
		}
		byName[h.Name] = h
	}
	defaultConnection := false
	for _, srv := range c.Servers {
		h, ok := byName[srv.Name]
		if !ok {
			return changed
		}
		value := func(name string) (text string, set, ok bool) {
			v, set := h.Vars[name]
			if !set {
				return "", false, true
			}
			if !v.Plain || strings.Contains(v.Text, "{{") || strings.Contains(v.Text, "{%") {
				return "", true, false
			}
			return v.Text, true, true
		}
		connection, set, ok := value(ansible.VarConnection)
		switch {
		case !ok:
			return changed
		case !set, connection == "smart":
			defaultConnection = true
		case connection != "ssh" && connection != "ansible.builtin.ssh":
			return refused("Its hosts must be reached with the ssh connection in the sandbox, which checks their host keys.")
		}
		address, set, ok := value(ansible.VarHost)
		if !ok {
			return changed
		}
		if !set || address == "" {
			address = srv.Name
		}
		port := 22
		if text, set, ok := value(ansible.VarPort); !ok {
			return changed
		} else if set {
			if port, ok = atoiPort(text); !ok {
				return changed
			}
		}
		if address != srv.Address || port != srv.SSHPort {
			return changed
		}
		if c.File.User == "" {
			user, _, ok := value(ansible.VarUser)
			if !ok || user != srv.SSHUser {
				return changed
			}
			if user == "" {
				return refused("Set the file's SSH user in mangest, or ansible_user in the file, so the sandbox logs in as the same user.")
			}
		}
	}
	if defaultConnection && config != "" {
		set, err := ansible.ConfigSetsTransport(config)
		if err != nil {
			return fmt.Errorf("read the repository's ansible.cfg: %w", err)
		}
		if set {
			return refused("The repository's ansible.cfg chooses a default connection. Set ansible_connection: ssh in the file, or remove transport from ansible.cfg.")
		}
	}
	return nil
}

func atoiPort(s string) (int, bool) {
	n, err := strconv.Atoi(s)
	return n, err == nil && n >= 1 && n <= 65535
}
