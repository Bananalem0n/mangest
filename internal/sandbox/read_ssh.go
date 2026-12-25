package sandbox

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"mangest/internal/ansible"
)

// sshOps are the only checks an isolated read makes over ssh: a login with
// Python, the allow-listed facts, and sudo without a password.
var sshOps = map[string]bool{"ssh_ping": true, "ssh_setup": true, "ssh_sudo": true}

const (
	readSSHInventory = "/work/ro/inventory.json"
	readKnownHosts   = "/work/ro/known_hosts"
	readSSHConfig    = "/work/ro/ansible.cfg"
	// readKeyName is the key's file in the LoadCredential source. A
	// directory credential prefixes it with run_.
	readKeyName = "ssh"
	maxReadKey  = 64 << 10
	maxReadHost = 16 << 10
)

// readInstancePattern is a scratch instance: MkdirTemp's "00" prefix and
// its decimal suffix, never a task's canonical id.
var readInstancePattern = regexp.MustCompile(`^00[0-9]{1,20}$`)

func readInstance(s string) bool { return readInstancePattern.MatchString(s) }

func readKeyPath(instance string) string {
	return "/run/credentials/mangest-run@" + instance + ".service/run_" + readKeyName
}

var (
	// A host's name or address: nothing ssh or Ansible reads as an option
	// or a pattern. The servers package applies the narrower rules.
	readHostPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._:-]{0,252}$`)
	readUserPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$`)
	readKeyType     = regexp.MustCompile(`^[A-Za-z0-9@._+-]{1,64}$`)
)

// SSHModule runs one fixed check of c.Host over ssh in the read unit: the
// one host given, with key as its only identity (a LoadCredential file
// removed from disk once the unit starts) and knownHosts, that host's one
// confirmed key line, as the only host key ssh accepts. c.Host must carry
// saved, validated fields: no key file, no groups, no repository file. Only
// ping, setup with SetupArgs, and "id -u" through sudo without a password
// are run. Nothing is retried outside the unit.
func (r *Reads) SSHModule(ctx context.Context, c ansible.ModuleCall, key string, knownHosts []byte) (ansible.ModuleResult, error) {
	res := ansible.ModuleResult{ExitCode: -1}
	h := c.Host
	if c.File != nil || c.BecomePasswordFile != "" || h.Connection != ansible.ConnectionSSH || h.KeyFile != "" || len(h.Groups) != 0 ||
		!readHostPattern.MatchString(h.Name) || !readHostPattern.MatchString(h.Address) || !readUserPattern.MatchString(h.User) ||
		h.Port < 1 || h.Port > 65535 || key == "" || len(key) > maxReadKey || strings.ContainsRune(key, 0) ||
		!privateKnownHosts(knownHosts, h.Address, h.Port) {
		return res, ErrReadCredentials
	}
	var op string
	switch {
	case c.Module == "ansible.builtin.ping" && c.Args == "" && !c.Become:
		op = "ssh_ping"
	case c.Module == "ansible.builtin.setup" && c.Args == ansible.SetupArgs && !c.Become:
		op = "ssh_setup"
	case c.Module == "ansible.builtin.command" && c.Args == ansible.SudoCheckArgs && c.Become:
		op = "ssh_sudo"
	default:
		return res, ErrReadIsolation
	}
	out, code, err := r.run(ctx, 0, "", Spec{Read: &readSpec{Op: op}}, func(ro, instance string) error {
		host := h
		host.KeyFile = readKeyPath(instance)
		inv, err := ansible.UnitInventory([]ansible.Host{host})
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(ro, "inventory.json"), inv, 0600); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(ro, "ansible.cfg"), nil, 0600); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(ro, "known_hosts"), knownHosts, 0600)
	}, key)
	if err != nil {
		return res, err
	}
	res.ExitCode = code
	res.Host = ansible.ParseUnitModule(out, h.Name)
	if code != 0 && res.Host != nil {
		res.Host.Failed = true
	}
	return res, nil
}

// privateKnownHosts reports whether b is exactly one plain key line for
// address and port, as ssh looks the host up: no other host, no pattern, no
// marker and no second key.
func privateKnownHosts(b []byte, address string, port int) bool {
	line, ok := strings.CutSuffix(string(b), "\n")
	if !ok || len(b) > maxReadHost || strings.ContainsAny(line, "\r\n\x00") {
		return false
	}
	name := address
	if port != 22 {
		name = fmt.Sprintf("[%s]:%d", address, port)
	}
	f := strings.Split(line, " ")
	if len(f) != 3 || f[0] != name || !readKeyType.MatchString(f[1]) {
		return false
	}
	blob, err := base64.StdEncoding.DecodeString(f[2])
	return err == nil && len(blob) > 0
}
