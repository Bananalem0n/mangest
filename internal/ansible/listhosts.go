package ansible

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// PlayHosts is one play of `ansible-playbook --list-hosts`: its pattern
// and the hosts Ansible matched to it.
type PlayHosts struct {
	Pattern string
	Hosts   []string
}

var (
	listPlayLine  = regexp.MustCompile(`^  play #\d+ \((.*)\): .*\tTAGS: `)
	listHostsLine = regexp.MustCompile(`^    hosts \((\d+)\):$`)
	listHostLine  = regexp.MustCompile(`^      (\S+)$`)
)

// ParseListHosts reads the output of --list-hosts: a play line, a pattern line, a count line, then one
// host a line. Warning lines and blank lines are passed over. A count that
// does not match the hosts listed is an error.
func ParseListHosts(out string) ([]PlayHosts, error) {
	var (
		plays []PlayHosts
		want  = -1
	)
	finish := func() error {
		if want >= 0 && len(plays) > 0 && len(plays[len(plays)-1].Hosts) != want {
			p := plays[len(plays)-1]
			return fmt.Errorf("ansible: --list-hosts named %d hosts for %q, then listed %d", want, p.Pattern, len(p.Hosts))
		}
		want = -1
		return nil
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if m := listPlayLine.FindStringSubmatch(line); m != nil {
			if err := finish(); err != nil {
				return nil, err
			}
			plays = append(plays, PlayHosts{Pattern: m[1], Hosts: []string{}})
			continue
		}
		if len(plays) == 0 {
			continue
		}
		if m := listHostsLine.FindStringSubmatch(line); m != nil {
			n, err := strconv.Atoi(m[1])
			if err != nil {
				return nil, fmt.Errorf("ansible: --list-hosts count %q", m[1])
			}
			want = n
			continue
		}
		if m := listHostLine.FindStringSubmatch(line); m != nil && want >= 0 {
			plays[len(plays)-1].Hosts = append(plays[len(plays)-1].Hosts, m[1])
		}
	}
	if err := finish(); err != nil {
		return nil, err
	}
	return plays, nil
}

// ListHostsCall is one `ansible-playbook --list-hosts`.
type ListHostsCall struct {
	// Dir is the working folder, a copy of the playbook's repository, and
	// Playbook the playbook's path in it.
	Dir      string
	Playbook string
	// Inventory is the absolute path of the inventory. FromFile is true for
	// a repository's own file, read with the ini and yaml plugins; false
	// for the JSON inventory mangest writes.
	Inventory string
	FromFile  bool
	// Config is the repository's ansible.cfg, or "".
	Config string
	// Timeout is how long Ansible may take; 0 means 30 seconds.
	Timeout time.Duration
}

// ListHostsError means Ansible could not list the hosts. Output holds its
// text.
type ListHostsError struct {
	Output string
}

func (e *ListHostsError) Error() string { return "ansible-playbook --list-hosts failed: " + e.Output }

// ListHosts asks Ansible which hosts each play of the playbook targets.
// Nothing runs on a host. No extra vars are given, no variables plugin is
// enabled, and only the inventory plugins a run uses are.
func ListHosts(ctx context.Context, c ListHostsCall) ([]PlayHosts, error) {
	path, err := exec.LookPath("ansible-playbook")
	if err != nil {
		return nil, ErrPlaybookNotInstalled
	}
	timeout := c.Timeout
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	plugins := "yaml"
	if c.FromFile {
		plugins = "ansible.builtin.ini,ansible.builtin.yaml"
	}
	cmd := exec.CommandContext(ctx, path, "--inventory", c.Inventory, "--list-hosts", "--", c.Playbook)
	cmd.Dir = c.Dir
	cmd.Env = childEnv(
		"ANSIBLE_NOCOLOR=1",
		"ANSIBLE_FORCE_COLOR=0",
		"ANSIBLE_INVENTORY_ENABLED="+plugins,
		"ANSIBLE_INVENTORY_UNPARSED_FAILED=True",
		"ANSIBLE_VARS_ENABLED=",
		"ANSIBLE_HOST_PATTERN_MISMATCH=warning",
		"ANSIBLE_RETRY_FILES_ENABLED=False",
		"ANSIBLE_LOG_PATH="+os.DevNull,
		"ANSIBLE_ASK_PASS=False",
		"ANSIBLE_BECOME_ASK_PASS=False",
		"ANSIBLE_ASK_VAULT_PASS=False",
		"ANSIBLE_NOCOWS=True",
	)
	if c.Config != "" {
		cmd.Env = append(cmd.Env, "ANSIBLE_CONFIG="+c.Config)
	}
	cmd.Stdin = nil
	var out boundedBuffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	startAlone(cmd)
	cmd.WaitDelay = waitDelay
	runErr := cmd.Run()
	if ctx.Err() != nil {
		return nil, &ListHostsError{Output: fmt.Sprintf("Ansible did not finish within %s.", timeout)}
	}
	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) {
		return nil, &ListHostsError{Output: out.String()}
	}
	if runErr != nil {
		return nil, fmt.Errorf("run ansible-playbook --list-hosts: %w", runErr)
	}
	return ParseListHosts(out.String())
}
