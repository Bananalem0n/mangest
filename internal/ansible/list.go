package ansible

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ErrInventoryNotInstalled means the ansible-inventory program is not on
// PATH.
var ErrInventoryNotInstalled = errors.New("ansible-inventory is not on PATH")

// MaxListedHosts is the most hosts one inventory file may list
// (docs/api-slice-2.md, "How a file is read").
const MaxListedHosts = 2000

// maxListOutput bounds what is kept of ansible-inventory's answer. The
// answer carries every variable of every host, so a file whose variables
// make it larger than this cannot be read.
const maxListOutput = 64 << 20

// The connection variables: the only ones read from an inventory file.
const (
	VarHost       = "ansible_host"
	VarPort       = "ansible_port"
	VarUser       = "ansible_user"
	VarConnection = "ansible_connection"
)

// ConnectionVars lists the four variables ListInventory keeps.
var ConnectionVars = []string{VarHost, VarPort, VarUser, VarConnection}

// ListCall reads one inventory file with "ansible-inventory --list", the
// way docs/api-slice-2.md, "How a file is read", says.
type ListCall struct {
	// Dir is the working folder: mangest's own copy of the repository's
	// files, which nothing else uses while the call runs.
	Dir string
	// File is the inventory's path relative to Dir, with forward
	// slashes. The caller has checked that it is a file inside Dir.
	File string
	// Config is the absolute path of the repository's ansible.cfg, or ""
	// when it has none, as for a run.
	Config string
	// VaultFile, when non-empty, is the absolute path of the vault
	// password file to decrypt ansible-vault files during InventorySecrets.
	VaultFile string
	// Timeout bounds the whole call.
	Timeout time.Duration
}

// ListedHost is one host of an inventory file.
type ListedHost struct {
	Name string
	// Groups are the host's groups, parents included, sorted, without
	// all and ungrouped.
	Groups []string
	// Vars holds those of the four ConnectionVars that the file sets for
	// the host, and no other variable.
	Vars map[string]Value
}

// Value is a connection variable as the file sets it.
type Value struct {
	// Text is the value, a number as Ansible printed it.
	Text string
	// Plain is false for a value that is neither text nor a number: a
	// list, a mapping, true, false or null. Text is then "".
	Plain bool
}

// ListErrorKind says why a file could not be read.
type ListErrorKind int

const (
	// ListFailed means Ansible did not read the file as an inventory.
	ListFailed ListErrorKind = iota + 1
	// ListTimedOut means Ansible took longer than the call's Timeout and
	// was stopped.
	ListTimedOut
	// ListTooLarge means Ansible's answer was over maxListOutput.
	ListTooLarge
	// ListTooManyHosts means the file lists more than MaxListedHosts
	// hosts.
	ListTooManyHosts
	// ListScript means the file is a program: executable, or its first
	// line starts with "#!". Ansible is not asked to read it.
	ListScript
)

// ListError means the file could not be read as an inventory.
type ListError struct {
	Kind ListErrorKind
	// Hosts is how many hosts the file lists, for ListTooManyHosts.
	Hosts int
	// Output is what mangest shows of Ansible's standard error: only
	// Ansible's own messages, written out again with "…" where they
	// quoted the file, and the file's path relative to the call's Dir
	// (see listOutput). Nothing of the file is in it. Never Ansible's
	// answer either: that holds every variable.
	Output string
	// ended is true when ansible-inventory ended by itself, with an
	// error, rather than being stopped.
	ended bool
}

func (e *ListError) Error() string {
	switch e.Kind {
	case ListTimedOut:
		return "ansible-inventory took too long and was stopped"
	case ListTooLarge:
		return "ansible-inventory's answer is too large"
	case ListTooManyHosts:
		return fmt.Sprintf("the inventory lists %d hosts, more than %d", e.Hosts, MaxListedHosts)
	case ListScript:
		return "the inventory is a script, which mangest does not read"
	}
	return "ansible-inventory could not read the inventory"
}

var errListTimedOut = errors.New("ansible-inventory timed out")

// pluginPathSettings are Ansible's settings that name folders of Python
// code to load. Each is pointed at an empty folder, so a repository's
// ansible.cfg cannot make reading a file load code from the repository.
// Not one may be left empty: Ansible reads an empty path as its working
// folder, and then loads every Python file there (measured on 2.21.4).
var pluginPathSettings = []string{
	"ANSIBLE_ACTION_PLUGINS", "ANSIBLE_BECOME_PLUGINS", "ANSIBLE_CACHE_PLUGINS",
	"ANSIBLE_CALLBACK_PLUGINS", "ANSIBLE_CLICONF_PLUGINS", "ANSIBLE_CONNECTION_PLUGINS",
	"ANSIBLE_DOC_FRAGMENT_PLUGINS", "ANSIBLE_FILTER_PLUGINS", "ANSIBLE_HTTPAPI_PLUGINS",
	"ANSIBLE_INVENTORY_PLUGINS", "ANSIBLE_LIBRARY", "ANSIBLE_LOOKUP_PLUGINS",
	"ANSIBLE_MODULE_UTILS", "ANSIBLE_NETCONF_PLUGINS", "ANSIBLE_STRATEGY_PLUGINS",
	"ANSIBLE_TERMINAL_PLUGINS", "ANSIBLE_TEST_PLUGINS", "ANSIBLE_VARS_PLUGINS",
	"ANSIBLE_COLLECTIONS_PATH",
}

// listEnv is added to mangest's own environment. Ansible reads its
// environment before ansible.cfg, so these values win over the
// repository's file, which otherwise applies as it does to a run.
func listEnv(config, empty, vaultFile, tmp string) []string {
	env := []string{
		// Nothing in the file is run: the script plugin and every
		// plugin a file can name stay off. Full names, so a plugin of the
		// same short name elsewhere cannot stand in for these.
		"ANSIBLE_INVENTORY_ENABLED=ansible.builtin.ini,ansible.builtin.yaml",
		"ANSIBLE_INVENTORY_UNPARSED_FAILED=True",
		"ANSIBLE_INVENTORY_ANY_UNPARSED_IS_FAILED=True",
		// No variables plugin: group_vars and host_vars are not read, so
		// an encrypted one does not fail the read.
		"ANSIBLE_VARS_ENABLED=",
		"ANSIBLE_INVENTORY_CACHE=False",
		"ANSIBLE_CACHE_PLUGIN=ansible.builtin.memory",
		"ANSIBLE_INVENTORY_CACHE_PLUGIN=ansible.builtin.memory",
		"ANSIBLE_LOAD_CALLBACK_PLUGINS=False",
		"ANSIBLE_CALLBACKS_ENABLED=",
		// Ansible imports these by name when it starts. An empty value
		// is a name it cannot import, so one harmless extension of
		// Jinja's own takes the repository's place.
		"ANSIBLE_JINJA2_EXTENSIONS=jinja2.ext.do",
		"ANSIBLE_COLLECTIONS_SCAN_SYS_PATH=False",
		// Ansible loads vault passwords when it starts, and runs a
		// password file that is a program. Both settings must be
		// replaced: either one left to the repository runs its program
		// (measured on 2.21.4). The file mangest gives holds no secret.
		"ANSIBLE_VAULT_PASSWORD_FILE=" + vaultFile,
		"ANSIBLE_VAULT_IDENTITY_LIST=mangest@" + vaultFile,
		"ANSIBLE_ASK_VAULT_PASS=False",
		// Ansible's log would hold its whole answer, every variable
		// included.
		"ANSIBLE_LOG_PATH=" + os.DevNull,
		"ANSIBLE_LOCAL_TEMP=" + tmp,
		"ANSIBLE_NOCOLOR=1",
		"ANSIBLE_FORCE_COLOR=0",
		"ANSIBLE_DEPRECATION_WARNINGS=False",
	}
	for _, s := range pluginPathSettings {
		env = append(env, s+"="+empty)
	}
	if config != "" {
		// Named outright, as for a run.
		env = append(env, "ANSIBLE_CONFIG="+config)
	}
	return env
}

// ListInventory reads call.File with ansible-inventory and returns its
// hosts, sorted by name, with only their connection variables. Every
// other variable is dropped here. Ansible runs in call.Dir with no
// terminal, empty standard input and its own process group, which is
// killed when ctx ends or call.Timeout passes. A file that cannot be read
// is a *ListError; ctx ending is the context's cause.
func ListInventory(ctx context.Context, call ListCall) ([]ListedHost, error) {
	out, err := runList(ctx, call, false, fileSource(call))
	if err != nil {
		return nil, err
	}
	return parseList(out)
}

// fileSource gives ansible-inventory call.File to read.
func fileSource(call ListCall) func(scratch string) ([]string, error) {
	return func(string) ([]string, error) {
		// With the script plugin off a script does not run, but Ansible's
		// INI reader takes it for a list of hosts: "#!/bin/sh" is an INI
		// comment, and a line such as "true" is a host. So a script is
		// refused here.
		script, err := isScript(call.Dir, call.File)
		if err != nil {
			return nil, err
		}
		if script {
			return nil, &ListError{Kind: ListScript}
		}
		// An absolute path, so a file whose name starts with "-" is not
		// read as an option.
		return []string{"--inventory", filepath.Join(call.Dir, filepath.FromSlash(call.File))}, nil
	}
}

// runList runs ansible-inventory --list in call.Dir and returns its answer.
// sources gives the arguments that name what it reads, given a scratch
// folder of the call's own to write in. vars turns on the group_vars and
// host_vars files beside each inventory, which the answer then holds too.
func runList(ctx context.Context, call ListCall, vars bool, sources func(scratch string) ([]string, error)) ([]byte, error) {
	prog, err := exec.LookPath("ansible-inventory")
	if err != nil {
		return nil, ErrInventoryNotInstalled
	}
	if !filepath.IsAbs(call.Dir) {
		return nil, fmt.Errorf("ansible: list inventory: %q is not an absolute path", call.Dir)
	}
	scratch, err := os.MkdirTemp("", "mangest-inventory-*")
	if err != nil {
		return nil, fmt.Errorf("ansible: list inventory: %w", err)
	}
	defer os.RemoveAll(scratch)
	// Ansible splits path lists on ":" and the identity list on ",".
	if strings.ContainsAny(scratch, ":,") {
		return nil, fmt.Errorf("ansible: list inventory: the temporary folder %q has a \":\" or \",\" in its path", scratch)
	}
	empty := filepath.Join(scratch, "none")
	tmp := filepath.Join(scratch, "tmp")
	for _, d := range []string{empty, tmp} {
		if err := os.Mkdir(d, 0o700); err != nil {
			return nil, fmt.Errorf("ansible: list inventory: %w", err)
		}
	}
	vaultFile := call.VaultFile
	if vaultFile == "" {
		vaultFile = filepath.Join(scratch, "vault-password")
		if err := os.WriteFile(vaultFile, []byte("mangest-reads-no-vault\n"), 0o600); err != nil {
			return nil, fmt.Errorf("ansible: list inventory: %w", err)
		}
	}

	ctx, cancel := context.WithTimeoutCause(ctx, call.Timeout, errListTimedOut)
	defer cancel()
	src, err := sources(scratch)
	if err != nil {
		var le *ListError
		if errors.As(err, &le) {
			return nil, err
		}
		return nil, fmt.Errorf("ansible: list inventory: %w", err)
	}
	cmd := exec.CommandContext(ctx, prog, append([]string{"--list"}, src...)...)
	cmd.Dir = call.Dir
	cmd.Env = childEnv(listEnv(call.Config, empty, vaultFile, tmp)...)
	if vars {
		// Later values win: only the plugin that reads group_vars and
		// host_vars, which runs nothing.
		//
		// ansible-inventory asks the plugin for stage "all". A repository's
		// ansible.cfg may limit the plugin to stage task or inventory
		// ([vars_host_group_vars] stage), and the plugin then gives this
		// read nothing, while a run still loads the files at its stage.
		// So the plugin runs at every stage here.
		cmd.Env = append(cmd.Env, "ANSIBLE_VARS_ENABLED=ansible.builtin.host_group_vars", "ANSIBLE_VARS_PLUGIN_STAGE=all")
	}
	cmd.Stdin = nil
	stdout := &cappedBuffer{limit: maxListOutput}
	var stderr boundedBuffer
	cmd.Stdout = stdout
	cmd.Stderr = &stderr
	startAlone(cmd)
	cmd.WaitDelay = waitDelay

	runErr := cmd.Run()
	exited := cmd.ProcessState != nil && cmd.ProcessState.Exited()
	failed := func(kind ListErrorKind) error {
		return &ListError{Kind: kind, Output: listOutput(stderr.String(), call), ended: exited}
	}
	var exitErr *exec.ExitError
	switch {
	case exited && cmd.ProcessState.ExitCode() == 0:
		// Ansible ended on its own and read the file, even if ctx ended
		// while its answer was being collected.
	case exited:
		return nil, failed(ListFailed)
	case errors.Is(context.Cause(ctx), errListTimedOut):
		return nil, failed(ListTimedOut)
	case ctx.Err() != nil:
		return nil, context.Cause(ctx)
	case runErr == nil, errors.As(runErr, &exitErr), errors.Is(runErr, exec.ErrWaitDelay):
		// Killed by something else.
		return nil, failed(ListFailed)
	default:
		return nil, fmt.Errorf("ansible: run ansible-inventory: %w", runErr)
	}
	if stdout.over {
		return nil, &ListError{Kind: ListTooLarge}
	}
	return stdout.buf.Bytes(), nil
}

// isScript reports whether file, relative to dir, is what Ansible's own
// script plugin takes for a script: a file with an execute bit, or one
// whose first two bytes are "#!". A link is followed only inside dir.
func isScript(dir, file string) (bool, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false, err
	}
	defer root.Close()
	f, err := root.Open(filepath.FromSlash(file))
	if err != nil {
		return false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return false, err
	}
	if info.Mode().Perm()&0o111 != 0 {
		return true, nil
	}
	head := make([]byte, 2)
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return false, err
	}
	return bytes.HasPrefix(head[:n], []byte("#!")), nil
}

// listGroup is a group in ansible-inventory's answer.
type listGroup struct {
	Hosts    []string `json:"hosts"`
	Children []string `json:"children"`
}

// parseList turns ansible-inventory's answer into hosts. Of each host's
// variables only the connection variables are kept.
func parseList(out []byte) ([]ListedHost, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(out, &top); err != nil {
		return nil, &ListError{Kind: ListFailed, Output: "ansible-inventory's answer is not the JSON it gives for --list."}
	}
	var meta struct {
		// Decoded by exact name below, because encoding/json matches
		// field names without regard to case and Ansible does not.
		Hostvars map[string]map[string]json.RawMessage `json:"hostvars"`
	}
	if raw, ok := top["_meta"]; ok {
		if err := json.Unmarshal(raw, &meta); err != nil {
			return nil, &ListError{Kind: ListFailed, Output: "ansible-inventory's answer has no readable _meta.hostvars."}
		}
	}
	direct := map[string][]string{}
	parents := map[string][]string{}
	for name, raw := range top {
		if name == "_meta" {
			continue
		}
		var g listGroup
		if err := json.Unmarshal(raw, &g); err != nil {
			return nil, &ListError{Kind: ListFailed, Output: "ansible-inventory's answer has a group that is not a mapping."}
		}
		for _, h := range g.Hosts {
			direct[h] = append(direct[h], name)
		}
		for _, c := range g.Children {
			parents[c] = append(parents[c], name)
		}
	}
	if len(direct) > MaxListedHosts {
		return nil, &ListError{Kind: ListTooManyHosts, Hosts: len(direct)}
	}

	hosts := make([]ListedHost, 0, len(direct))
	for name, groups := range direct {
		seen := map[string]bool{}
		var walk func(g string)
		walk = func(g string) {
			if seen[g] {
				return
			}
			seen[g] = true
			for _, p := range parents[g] {
				walk(p)
			}
		}
		for _, g := range groups {
			walk(g)
		}
		delete(seen, "all")
		delete(seen, "ungrouped")
		h := ListedHost{Name: name, Groups: make([]string, 0, len(seen)), Vars: map[string]Value{}}
		for g := range seen {
			h.Groups = append(h.Groups, g)
		}
		sort.Strings(h.Groups)
		vars := meta.Hostvars[name]
		for _, v := range ConnectionVars {
			if raw, ok := vars[v]; ok {
				h.Vars[v] = valueOf(raw)
			}
		}
		hosts = append(hosts, h)
	}
	sort.Slice(hosts, func(i, j int) bool { return hosts[i].Name < hosts[j].Name })
	return hosts, nil
}

func valueOf(raw json.RawMessage) Value {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return Value{}
	}
	switch c := raw[0]; {
	case c == '"':
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return Value{}
		}
		return Value{Text: s, Plain: true}
	case c == '-' || c >= '0' && c <= '9':
		var n json.Number
		if json.Unmarshal(raw, &n) != nil {
			return Value{}
		}
		return Value{Text: n.String(), Plain: true}
	}
	return Value{}
}

// cappedBuffer keeps what is written to it up to limit bytes, and notes
// whether more came.
type cappedBuffer struct {
	buf   bytes.Buffer
	limit int
	over  bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if room := b.limit - b.buf.Len(); room < len(p) {
		b.over = true
		if room > 0 {
			b.buf.Write(p[:room])
		}
		return len(p), nil
	}
	b.buf.Write(p)
	return len(p), nil
}
