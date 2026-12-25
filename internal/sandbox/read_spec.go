package sandbox

import (
	"io/fs"
	"mangest/internal/ansible"
	"net"
	"strconv"
	"strings"
)

type readSpec struct {
	Op      string `json:"op"`
	File    string `json:"file,omitempty"`
	Other   bool   `json:"other,omitempty"`
	Play    string `json:"play,omitempty"`
	Overlay bool   `json:"overlay,omitempty"`
	// Instance is the read's own unit instance, leading zeroes kept. Only an
	// ssh check has one: it names where systemd puts the check's key.
	Instance string `json:"instance,omitempty"`
	Host     string `json:"host,omitempty"`
	Port     int    `json:"port,omitempty"`
}

func validKeyscanHost(s string) bool {
	if s == "" || strings.HasPrefix(s, "-") || strings.ContainsAny(s, " 	\r\n\x00") {
		return false
	}
	return net.ParseIP(s) != nil || (len(s) <= 253 && readHostPattern.MatchString(s))
}

func readPath(s string) bool {
	return fs.ValidPath(s) && s != "." && !strings.ContainsAny(s, "\\\x00\r\n,")
}

func readEnv() []string {
	return []string{"HOME=/tmp/home", "PATH=/usr/bin:/bin", "LANG=C.UTF-8", "TMPDIR=/tmp"}
}

func (s readSpec) command(config bool) ([]string, []string, error) {
	if s.Op == "ssh_keyscan" {
		if config || s.File != "" || s.Other || s.Play != "" || s.Overlay || s.Instance != "" || !validKeyscanHost(s.Host) || s.Port < 1 || s.Port > 65535 {
			return nil, nil, errSpec
		}
		return []string{"/usr/bin/ssh-keyscan", "-p", strconv.Itoa(s.Port), "-T", "10", "--", s.Host}, readEnv(), nil
	}
	if s.Host != "" || s.Port != 0 {
		return nil, nil, errSpec
	}
	if s.Instance != "" || sshOps[s.Op] {
		return s.sshCommand(config)
	}
	cfg := ""
	if config {
		cfg = "/work/src/ansible.cfg"
	}
	env := readEnv()
	if s.File != "" && !readPath(s.File) {
		return nil, nil, errSpec
	}
	inv := "/work/src/" + s.File
	if s.Op == "targets" {
		if !readPath(s.Play) || s.Overlay || (s.Other && s.File == "") {
			return nil, nil, errSpec
		}
		plugins := "ansible.builtin.ini,ansible.builtin.yaml"
		if s.Other {
			inv = "/work/ro/other/" + s.File
		}
		if s.File == "" {
			inv = "/work/ro/inventory.json"
			plugins = "yaml"
		}
		env = append(env, "ANSIBLE_NOCOLOR=1", "ANSIBLE_FORCE_COLOR=0", "ANSIBLE_INVENTORY_ENABLED="+plugins, "ANSIBLE_INVENTORY_UNPARSED_FAILED=True", "ANSIBLE_VARS_ENABLED=", "ANSIBLE_HOST_PATTERN_MISMATCH=warning", "ANSIBLE_RETRY_FILES_ENABLED=False", "ANSIBLE_LOG_PATH=/dev/null", "ANSIBLE_ASK_PASS=False", "ANSIBLE_BECOME_ASK_PASS=False", "ANSIBLE_ASK_VAULT_PASS=False", "ANSIBLE_NOCOWS=True", "ANSIBLE_LOCAL_TEMP=/tmp/ansible")
		if config {
			env = append(env, "ANSIBLE_CONFIG="+cfg)
		}
		return []string{"/usr/bin/ansible-playbook", "--inventory", inv, "--list-hosts", "--", s.Play}, env, nil
	}
	if s.Play != "" || s.Other || s.File == "" {
		return nil, nil, errSpec
	}
	if s.Op == "inventory" && !s.Overlay {
		return []string{"/usr/bin/ansible-inventory", "--list", "--inventory", inv}, append(env, ansible.UnitListEnv(cfg)...), nil
	}
	if s.Op != "ping" && s.Op != "setup" {
		return nil, nil, errSpec
	}
	args := []string{"/usr/bin/ansible", "*", "--inventory", inv}
	if s.Overlay {
		args = append(args, "--inventory", "/work/ro/overlay.yml", "--extra-vars", "@/work/ro/settings.json")
	}
	args = append(args, "--limit", "@/work/ro/limit", "--module-name", "ansible.builtin."+s.Op)
	if s.Op == "setup" {
		args = append(args, "--args", ansible.SetupArgs)
	}
	extra, err := ansible.UnitModuleEnv(cfg)
	if err != nil {
		return nil, nil, err
	}
	// syscall.Exec does not deduplicate environment entries like os/exec.
	for _, v := range extra {
		if v != "ANSIBLE_INVENTORY_ENABLED=yaml" {
			env = append(env, v)
		}
	}
	return args, append(env, "ANSIBLE_LOCAL_TEMP=/tmp/ansible", "ANSIBLE_REMOTE_TEMP=/tmp/ansible-remote"), nil
}

// sshCommand is one of the fixed ssh checks. It reads nothing of a
// repository: the checkout is empty, there is no ansible.cfg, and the only
// inventory is the one host mangest generated. The key and the host keys
// are named here, never by the inventory alone.
func (s readSpec) sshCommand(config bool) ([]string, []string, error) {
	if !sshOps[s.Op] || config || s.File != "" || s.Other || s.Play != "" || s.Overlay || !readInstance(s.Instance) {
		return nil, nil, errSpec
	}
	args := []string{"/usr/bin/ansible", "*", "--inventory", readSSHInventory, "--private-key", readKeyPath(s.Instance)}
	switch s.Op {
	case "ssh_ping":
		args = append(args, "--module-name", "ansible.builtin.ping")
	case "ssh_setup":
		args = append(args, "--module-name", "ansible.builtin.setup", "--args", ansible.SetupArgs)
	case "ssh_sudo":
		args = append(args, "--module-name", "ansible.builtin.command", "--args", ansible.SudoCheckArgs,
			"--become", "--become-method", "sudo", "--become-user", "root")
	}
	extra, err := ansible.UnitSSHEnv(readKnownHosts, s.Op == "ssh_sudo")
	if err != nil {
		return nil, nil, err
	}
	env := append(readEnv(), "ANSIBLE_CONFIG="+readSSHConfig)
	env = append(env, extra...)
	return args, append(env, "ANSIBLE_LOCAL_TEMP=/tmp/ansible"), nil
}
