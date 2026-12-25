package inventory

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"mangest/internal/ansible"
	"mangest/internal/servers"
)

// Host is a host of the file that mangest takes as a server.
type Host struct {
	Name       string   `json:"name"`
	Address    string   `json:"address"`
	SSHPort    int      `json:"ssh_port"`
	SSHUser    string   `json:"ssh_user"`
	Connection string   `json:"connection"`
	Groups     []string `json:"groups"`
}

// Skipped is a host of the file that mangest does not take, and why.
type Skipped struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// The connections a server can have.
const (
	ConnectionSSH   = ansible.ConnectionSSH
	ConnectionLocal = ansible.ConnectionLocal
)

// defaultSSHPort is the port when the file gives none.
const defaultSSHPort = 22

// namePattern is the contract's rule for a host's name.
var namePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,252}$`)

// connections maps the values of ansible_connection mangest takes to the
// server's connection. The contract names ssh, paramiko, smart and local;
// the full names Ansible also accepts for the same plugins are taken too.
var connections = map[string]string{
	"ssh": ConnectionSSH, "ansible.builtin.ssh": ConnectionSSH,
	"paramiko": ConnectionSSH, "paramiko_ssh": ConnectionSSH, "ansible.builtin.paramiko_ssh": ConnectionSSH,
	"smart": ConnectionSSH,
	"local": ConnectionLocal, "ansible.builtin.local": ConnectionLocal,
}

// What each connection variable is called in a reason.
var varWords = map[string]string{
	ansible.VarHost: "address", ansible.VarPort: "port", ansible.VarUser: "user", ansible.VarConnection: "connection",
}

// maxShownName bounds a skipped host's name, which the name rule does not.
const maxShownName = 253

// Plan applies the contract's rules ("How a file is read") to the hosts
// of a file. taken reports whether the project already has a server of
// that name from somewhere else. Both lists are sorted by name and never
// nil.
func Plan(listed []ansible.ListedHost, taken func(name string) bool) ([]Host, []Skipped) {
	hosts, skipped := []Host{}, []Skipped{}
	for _, l := range listed {
		h, reason := plan(l, taken)
		if reason != "" {
			skipped = append(skipped, Skipped{Name: shown(l.Name), Reason: reason})
			continue
		}
		hosts = append(hosts, h)
	}
	sort.Slice(hosts, func(i, j int) bool { return hosts[i].Name < hosts[j].Name })
	sort.Slice(skipped, func(i, j int) bool { return skipped[i].Name < skipped[j].Name })
	return hosts, skipped
}

// plan turns one host into a Host, or gives the reason it is skipped.
func plan(l ansible.ListedHost, taken func(string) bool) (Host, string) {
	for _, v := range ansible.ConnectionVars {
		if val, ok := l.Vars[v]; ok && strings.Contains(val.Text, "{{") {
			return Host{}, fmt.Sprintf("Its %s is worked out when a playbook runs, so mangest cannot know it.", varWords[v])
		}
	}
	// A list, a mapping, true, false or null is no address, port, user
	// or connection mangest can show or log in with.
	for _, v := range ansible.ConnectionVars {
		if val, ok := l.Vars[v]; ok && !val.Plain {
			return Host{}, fmt.Sprintf("Its %s in the file is not a single value, so mangest cannot use it.", varWords[v])
		}
	}
	connection := ConnectionSSH
	if val, ok := l.Vars[ansible.VarConnection]; ok {
		c, known := connections[val.Text]
		if !known {
			return Host{}, fmt.Sprintf("It is reached with the %q connection, and mangest only reaches servers over ssh, or this machine itself.", shown(val.Text))
		}
		connection = c
	}
	if !namePattern.MatchString(l.Name) {
		return Host{}, "Its name is not one mangest can use: letters, digits, dots, hyphens and underscores, starting with a letter or digit, at most 253 characters."
	}
	if taken(l.Name) {
		return Host{}, "The project already has a server with this name, added by hand or from another file, so this host is left out."
	}

	h := Host{Name: l.Name, Connection: connection, Groups: l.Groups}
	if h.Groups == nil {
		h.Groups = []string{}
	}
	// The contract's rule for a server from a file holds for every
	// connection, local included: what the file says, or the name, 22 and
	// no user. A local server added by hand keeps its own rule.
	h.Address, h.SSHPort, h.SSHUser = l.Name, defaultSSHPort, ""
	if val, ok := l.Vars[ansible.VarHost]; ok && val.Text != "" {
		h.Address = val.Text
	}
	// ssh-keyscan would read a leading hyphen as an option, and a
	// known-hosts file a comma or wildcard as a pattern.
	if connection == ConnectionSSH && !servers.ValidHost(h.Address) {
		return Host{}, "Its address in the file is not a host name or an IP address, so mangest cannot use it."
	}
	if val, ok := l.Vars[ansible.VarPort]; ok {
		port, err := strconv.Atoi(val.Text)
		if err != nil || port < 1 || port > 65535 {
			return Host{}, "Its port in the file is not a number from 1 to 65535."
		}
		h.SSHPort = port
	}
	if val, ok := l.Vars[ansible.VarUser]; ok {
		h.SSHUser = val.Text
	}
	return h, ""
}

// shown cuts text of the file that is shown in a reason or a name to a
// bounded length.
func shown(s string) string {
	if len(s) <= maxShownName {
		return s
	}
	cut := maxShownName
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}
