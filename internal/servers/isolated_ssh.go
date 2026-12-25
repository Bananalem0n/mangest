package servers

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"mangest/internal/ansible"
	"mangest/internal/credentials"
	"mangest/internal/sandbox"
)

// A server from a followed file is reached over ssh in the read unit only
// as mangest saved it: its stored ssh credential, named alike by the server
// and its file, its confirmed host key, and no key path, sudo password or
// anything else of the repository. The file is read first, without any
// credential, only to see that it still gives the server as saved. The
// login then uses one host mangest generates from the saved fields.

// isolatedSSHEligible reports whether srv of the followed file f may be
// tested in the read unit over ssh. It reads nothing, so a refusal comes
// before the repository is exported.
func isolatedSSHEligible(srv Server, f fileInputs) bool {
	return isolatedSSHServer(srv) && f.key == "" && f.becomeCred == nil &&
		f.sshCred != nil && *f.sshCred == *srv.SSHCredentialID
}

// isolatedSSHServer is the part of isolatedSSHEligible srv decides alone.
func isolatedSSHServer(srv Server) bool {
	return srv.Connection == ConnectionSSH && srv.HostKeyTrusted && srv.HostKeyState == HostKeyConfirmed &&
		srv.SSHKeyPath == "" && srv.BecomeCredentialID == nil &&
		srv.SSHCredentialID != nil && *srv.SSHCredentialID > 0
}

// fileHostPattern is the contract's rule for the name of a host from a file.
var fileHostPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,252}$`)

// isolatedSSHFields reports whether srv's saved fields make a host mangest
// can generate and hand to ssh: a name, an address, a user and a port.
func isolatedSSHFields(srv Server) bool {
	port := sshPort(srv.SSHPort)
	return fileHostPattern.MatchString(srv.Name) && validAddress(srv.Address) &&
		userPattern.MatchString(srv.SSHUser) && port >= 1 && port <= 65535
}

// fileSSHConnections are the values of ansible_connection a file may give
// a server mangest reaches over ssh (the inventory package's rule).
var fileSSHConnections = map[string]bool{
	"ssh": true, "ansible.builtin.ssh": true, "paramiko": true, "paramiko_ssh": true,
	"ansible.builtin.paramiko_ssh": true, "smart": true,
}

// fileGivesSaved reports whether the file's host l, read with the file's
// ssh_user setting user, has the address, port, user and connection srv was
// saved with, by the rule a read applies.
func fileGivesSaved(l ansible.ListedHost, user string, srv Server) bool {
	for _, v := range ansible.ConnectionVars {
		if val, ok := l.Vars[v]; ok && (!val.Plain || strings.Contains(val.Text, "{{")) {
			return false
		}
	}
	if val, ok := l.Vars[ansible.VarConnection]; ok && !fileSSHConnections[val.Text] {
		return false
	}
	address, port, login := l.Name, DefaultSSHPort, ""
	if val, ok := l.Vars[ansible.VarHost]; ok && val.Text != "" {
		address = val.Text
	}
	if val, ok := l.Vars[ansible.VarPort]; ok {
		p, err := strconv.Atoi(val.Text)
		if err != nil || p < 1 || p > 65535 {
			return false
		}
		port = p
	}
	if val, ok := l.Vars[ansible.VarUser]; ok {
		login = val.Text
	}
	if user != "" {
		login = user
	}
	return l.Name == srv.Name && address == srv.Address && port == sshPort(srv.SSHPort) && login == srv.SSHUser
}

// checkIsolatedSSHHost reads the followed file of srv in the read unit,
// with no credential, and returns a problem unless it still gives srv as
// saved and the saved fields make a host mangest can generate.
func (s *Service) checkIsolatedSSHHost(ctx context.Context, reads *sandbox.Reads, srv Server, f fileInputs, file *ansible.FileInventory) (problem string, err error) {
	if !isolatedSSHFields(srv) {
		return fmt.Sprintf("mangest cannot test %s in its sandbox: its saved SSH user, address or port is missing or not one mangest can use. Set the SSH user on the inventory file, then test the server again.", srv.Name), nil
	}
	hosts, err := reads.Inventory(ctx, ansible.ListCall{Dir: file.Dir, File: file.Path, Config: file.Config, Timeout: s.tester.Timeout})
	var listErr *ansible.ListError
	switch {
	case errors.As(err, &listErr):
		return fmt.Sprintf("mangest could not read the inventory file at commit %.12s in its sandbox, so it did not log in to %s. Fix the file, sync the repository, then test the server again.", f.commit, srv.Name), nil
	case err != nil:
		if isTestTimedOut(ctx, err) {
			return "", errTestTimedOut
		}
		return "", err
	}
	for _, h := range hosts {
		if h.Name == srv.Name {
			if fileGivesSaved(h, f.user, srv) {
				return "", nil
			}
			break
		}
	}
	return fmt.Sprintf("The inventory file at commit %.12s no longer gives %s the address, port, user and connection mangest saved, so mangest did not log in. Sync the repository, then test the server again.", f.commit, srv.Name), nil
}

// connectIsolatedSSH calls fn with a tester whose every module call goes to
// the read unit as one fixed ssh check of srv, generated from its saved
// fields, with its stored key and its confirmed host key. There is no
// other way: a check the unit does not allow fails, and nothing runs
// directly.
func (s *Service) connectIsolatedSSH(ctx context.Context, reads *sandbox.Reads, t Tester, srv Server, file *ansible.FileInventory,
	fn func(t Tester, srv Server, file *ansible.FileInventory) error) error {
	if !isolatedSSHServer(srv) || !isolatedSSHFields(srv) {
		return sandbox.ErrReadCredentials
	}
	if s.creds == nil {
		return errors.New("servers: credentials service is not configured")
	}
	knownHosts, err := s.isolatedKnownHosts(srv)
	if err != nil {
		return err
	}
	// Scoped to the server's project and to ssh keys.
	_, key, err := s.creds.Resolve(ctx, srv.ProjectID, *srv.SSHCredentialID, credentials.KindSSHKey)
	if err != nil {
		return err
	}
	host := ansible.Host{Name: srv.Name, Connection: ConnectionSSH, Address: srv.Address, User: srv.SSHUser, Port: sshPort(srv.SSHPort)}
	sudo := srv.UsesSudo
	t.KnownHostsFile, t.BecomePasswordFile = "", ""
	t.module = func(ctx context.Context, c ansible.ModuleCall) (ansible.ModuleResult, error) {
		if c.Become && !sudo {
			return ansible.ModuleResult{ExitCode: -1}, sandbox.ErrReadCredentials
		}
		c.Host, c.File, c.KnownHostsFile = host, nil, ""
		return reads.SSHModule(ctx, c, key, knownHosts)
	}
	return fn(t, srv, file)
}

// isolatedKnownHosts is srv's confirmed host key, from its own file, as the
// one line ssh may accept: for its present address and port, with the
// confirmed fingerprint and type. Anything else is an *UntrustedError.
func (s *Service) isolatedKnownHosts(srv Server) ([]byte, error) {
	untrusted := &UntrustedError{Servers: []NamedServer{{ID: srv.ID, Name: srv.Name}}, Changed: srv.HostKeyState == HostKeyChanged}
	if srv.HostKeyState != HostKeyConfirmed || srv.HostKeyFingerprint == "" {
		return nil, untrusted
	}
	unlock := s.lockKey(srv.ID)
	b, err := os.ReadFile(s.keyFile(srv.ProjectID, srv.ID))
	unlock()
	if err != nil {
		return nil, untrusted
	}
	var found []keyLine
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		k, ok := parseKeyLine(line)
		if !ok {
			return nil, untrusted
		}
		found = append(found, k)
	}
	if sc.Err() != nil || len(found) != 1 {
		return nil, untrusted
	}
	k := found[0]
	if k.hosts != knownHostsName(srv.Address, sshPort(srv.SSHPort)) || k.fp != srv.HostKeyFingerprint ||
		(srv.HostKeyType != "" && k.typ != srv.HostKeyType) {
		return nil, untrusted
	}
	return []byte(k.hosts + " " + k.typ + " " + k.blob + "\n"), nil
}
