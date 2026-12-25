package ansible

import (
	"os"
	"strings"
)

// SudoCheckArgs is the only command an isolated sudo check runs, as root
// through sudo without a password.
const SudoCheckArgs = "id -u"

// UnitSSHEnv is the environment of an isolated check of the one host
// mangest generated from a server's saved fields. It has what RunModule
// gives an ssh host, with knownHosts the only file of host keys, -F /dev/null
// so no inherited ssh config is read, and, as for a repository's file,
// Ansible's log and every callback but the JSON one off, so no result is
// written anywhere but the output pipe.
func UnitSSHEnv(knownHosts string, become bool) ([]string, error) {
	env, err := moduleEnv(ModuleCall{Host: Host{Connection: ConnectionSSH}, KnownHostsFile: knownHosts, Become: become})
	if err != nil {
		return nil, err
	}
	for i, kv := range env {
		if args, ok := strings.CutPrefix(kv, "ANSIBLE_SSH_ARGS="); ok {
			env[i] = "ANSIBLE_SSH_ARGS=-F /dev/null " + args
			break
		}
	}
	return append(env,
		"ANSIBLE_INVENTORY_UNPARSED_FAILED=True",
		"ANSIBLE_INVENTORY_ANY_UNPARSED_IS_FAILED=True",
		"ANSIBLE_LOG_PATH="+os.DevNull,
		"ANSIBLE_CALLBACKS_ENABLED="+stdoutCallback), nil
}
