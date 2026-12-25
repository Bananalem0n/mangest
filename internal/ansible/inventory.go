// Package ansible builds what mangest hands to Ansible and starts it.
// Ansible runs as a separate program found on PATH.
package ansible

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// Connection types a host can have. They match Ansible's connection plugin
// names.
const (
	ConnectionSSH   = "ssh"
	ConnectionLocal = "local"
)

// Host is one server as Ansible sees it.
type Host struct {
	// Name is the inventory host name: the server's name in mangest.
	Name string
	// Connection is ConnectionSSH or ConnectionLocal.
	Connection string
	// Address, User, Port and KeyFile are used for ConnectionSSH only.
	Address string
	User    string
	Port    int
	// KeyFile is the absolute path of the private key, as stored. Ansible
	// hands the path to ssh; mangest never opens the file.
	KeyFile string
	// Groups are inventory groups the host is placed in.
	Groups []string
}

// vars returns the host's inventory variables.
func (h Host) vars() (map[string]any, error) {
	// auto_silent picks the server's Python without a warning per run.
	v := map[string]any{"ansible_python_interpreter": "auto_silent"}
	switch h.Connection {
	case ConnectionLocal:
		v["ansible_connection"] = "local"
	case ConnectionSSH:
		if err := CheckSSHPath(h.KeyFile); err != nil {
			return nil, fmt.Errorf("host %s: key file %q %w", h.Name, h.KeyFile, err)
		}
		v["ansible_connection"] = "ssh"
		v["ansible_host"] = h.Address
		v["ansible_port"] = h.Port
		v["ansible_user"] = h.User
		// Ansible hands this to ssh as IdentityFile="...", so it is written
		// the way ssh reads it, not the way mangest stores it.
		v["ansible_ssh_private_key_file"] = sshPath(h.KeyFile)
	default:
		return nil, fmt.Errorf("host %s: unknown connection %q", h.Name, h.Connection)
	}
	return v, nil
}

// Inventory returns a JSON inventory holding hosts under "all", each placed
// in its groups. Ansible's yaml inventory plugin reads it.
func Inventory(hosts []Host) ([]byte, error) {
	return inventory(hosts, false)
}

// UnitInventory stages local modules in the unit's private /tmp because
// ProtectHome hides the runner account's home directory.
func UnitInventory(hosts []Host) ([]byte, error) {
	return inventory(hosts, true)
}

func inventory(hosts []Host, unit bool) ([]byte, error) {
	all := map[string]any{}
	children := map[string]map[string]any{}
	for _, h := range hosts {
		if h.Name == "" {
			return nil, fmt.Errorf("a host has no name")
		}
		if _, dup := all[h.Name]; dup {
			return nil, fmt.Errorf("host %s is listed twice", h.Name)
		}
		v, err := h.vars()
		if err != nil {
			return nil, err
		}
		if unit && h.Connection == ConnectionLocal {
			v["ansible_remote_tmp"] = "/tmp/ansible-remote"
		}
		all[h.Name] = v
		for _, g := range h.Groups {
			if children[g] == nil {
				children[g] = map[string]any{}
			}
			children[g][h.Name] = map[string]any{}
		}
	}
	root := map[string]any{"hosts": all}
	if len(children) > 0 {
		groups := map[string]any{}
		for g, members := range children {
			groups[g] = map[string]any{"hosts": members}
		}
		root["children"] = groups
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(map[string]any{"all": root}); err != nil {
		return nil, fmt.Errorf("encode inventory: %w", err)
	}
	return buf.Bytes(), nil
}
