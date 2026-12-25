package ansible

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// ErrNotInstalled means the ansible program is not on PATH.
var ErrNotInstalled = errors.New("ansible is not on PATH")

// ModuleCall is one Ansible module run against one host, the way
// "ansible <host> -m <module>" runs it.
type ModuleCall struct {
	Host Host
	// Module is the module's full name, for example "ansible.builtin.ping".
	Module string
	// Args is the module's argument text (-a). It is fixed text written in
	// mangest, never taken from a request.
	Args string
	// Become runs the module with sudo as root.
	Become bool
	// BecomePasswordFile, when non-empty, passes --become-password-file.
	BecomePasswordFile string
	// KnownHostsFile is the absolute path of the known-hosts file ssh
	// checks and records host keys in. Only an ssh host uses it.
	KnownHostsFile string
	// File, when set, gives Ansible a repository's own inventory file
	// instead of the inventory mangest writes for Host, limited to
	// Host.Name (docs/api-slice-2.md, "Inventory files"). Host then only
	// names the host and says whether it is reached over ssh.
	File *FileInventory
}

// FileInventory is a repository's inventory file, the way a run gives it
// to Ansible.
type FileInventory struct {
	// Dir is a copy of the repository's files that nothing else uses
	// while the call runs. Ansible runs in it.
	Dir string
	// Path is the inventory's path relative to Dir, with forward slashes.
	// The caller has checked that it is a file inside Dir.
	Path string
	// Config is the absolute path of the repository's ansible.cfg, or ""
	// when it has none.
	Config string
	// User and KeyFile, when set, replace what the repository says for
	// the host, in its inventory or in its variable files.
	User    string
	KeyFile string
}

// ModuleResult is what Ansible reported.
type ModuleResult struct {
	// Host is the host's result, or nil when Ansible printed none, for
	// example because it stopped on an error before running the module.
	Host *HostResult
	// ExitCode is Ansible's exit status, or -1 if it did not exit on its
	// own.
	ExitCode int
	// Output is what Ansible printed besides the result: its standard
	// error, and its standard output when that held no result. It is cut
	// to a bounded size.
	Output string
}

// HostResult is one host's entry in Ansible's JSON output.
type HostResult struct {
	Failed      bool
	Unreachable bool
	// Msg, ModuleStderr, Stdout and Stderr are Ansible's own text.
	Msg          string
	ModuleStdout string
	ModuleStderr string
	Stdout       string
	Stderr       string
	// RC is the command's exit status, when the module reports one.
	RC *int
	// Ping is "pong" from a ping module that ran.
	Ping string
	// Facts are the allow-listed facts of a setup module that ran, or nil
	// when the result has no ansible_facts.
	Facts *SetupFacts
}

// maxOutput bounds what is kept of each output stream. A one-host module
// result is a few kilobytes.
const maxOutput = 1 << 20

// waitDelay is how long to wait for output to close after Ansible exits or
// is killed, in case a child it left behind still holds it.
const waitDelay = 2 * time.Second

// RunModule runs call.Module against call.Host and returns what Ansible
// reported. Ansible runs with no terminal, empty standard input and its own
// process group, which is killed when ctx ends; RunModule then returns the
// context's cause with whatever Ansible had printed so far. A module that
// fails is not an error: it is in the result.
func RunModule(ctx context.Context, call ModuleCall) (ModuleResult, error) {
	res := ModuleResult{ExitCode: -1}
	path, err := exec.LookPath("ansible")
	if err != nil {
		return res, ErrNotInstalled
	}
	env, err := moduleEnv(call)
	if err != nil {
		return res, err
	}
	// The folder holds only what mangest writes. Ansible also runs in it
	// for a generated inventory, so no ansible.cfg from mangest's own
	// working folder applies.
	dir, err := os.MkdirTemp("", "mangest-ansible-*")
	if err != nil {
		return res, fmt.Errorf("create a folder for the inventory: %w", err)
	}
	defer os.RemoveAll(dir)
	invArgs, workDir, err := moduleInventory(call, dir)
	if err != nil {
		return res, err
	}

	// A repository's file may name a host "all", which the pattern "all"
	// then means instead of the group, and the limit leaves no host. "*"
	// is every host, whatever they are called.
	pattern := "all"
	if call.File != nil {
		pattern = "*"
	}
	args := append([]string{pattern}, invArgs...)
	args = append(args, "--module-name", call.Module)
	if call.Args != "" {
		args = append(args, "--args", call.Args)
	}
	if call.Become {
		args = append(args, "--become", "--become-method", "sudo", "--become-user", "root")
		if call.BecomePasswordFile != "" {
			args = append(args, "--become-password-file", call.BecomePasswordFile)
		}
	}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = workDir
	cmd.Env = childEnv(env...)
	// A nil Stdin reads from the null device: empty input, so a prompt
	// gets end of file instead of waiting.
	cmd.Stdin = nil
	var stdout, stderr boundedBuffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	startAlone(cmd)
	cmd.WaitDelay = waitDelay

	runErr := cmd.Run()
	exited := cmd.ProcessState != nil && cmd.ProcessState.Exited()
	if exited {
		res.ExitCode = cmd.ProcessState.ExitCode()
	}
	res.Host = parseHostResult(stdout.Bytes(), call.Host.Name)
	out := stderr.String()
	if res.Host == nil {
		out = joinText(out, stdout.String())
	}
	res.Output = out

	var exitErr *exec.ExitError
	switch {
	case exited:
		// Ansible ended on its own, so what it reported stands, even if
		// ctx ended while it was being collected.
		return res, nil
	case ctx.Err() != nil:
		return res, context.Cause(ctx)
	case runErr == nil, errors.As(runErr, &exitErr), errors.Is(runErr, exec.ErrWaitDelay):
		// Killed by something else: the result says Ansible did not finish.
		return res, nil
	}
	return res, fmt.Errorf("run ansible: %w", runErr)
}

// moduleInventory writes what Ansible reads the host from into dir, and
// returns the inventory options and the folder Ansible runs in. For a
// repository's file that is the file itself, then the overlay and the
// settings (WriteSettings) when User or KeyFile is set, and a limit to the
// host given through a file, never on the command line.
func moduleInventory(call ModuleCall, dir string) (args []string, workDir string, err error) {
	if call.File == nil {
		inventory, err := Inventory([]Host{call.Host})
		if err != nil {
			return nil, "", err
		}
		invPath := filepath.Join(dir, "inventory.json")
		if err := os.WriteFile(invPath, inventory, 0o600); err != nil {
			return nil, "", fmt.Errorf("write inventory: %w", err)
		}
		return []string{"--inventory", invPath}, dir, nil
	}
	f := call.File
	if !filepath.IsAbs(f.Dir) {
		return nil, "", fmt.Errorf("ansible: module: %q is not an absolute path", f.Dir)
	}
	if call.Host.Name == "" || hasControl(call.Host.Name) {
		return nil, "", fmt.Errorf("ansible: module: host name %q cannot be limited to", call.Host.Name)
	}
	// An absolute path, so a file whose name starts with "-" is not read
	// as an option.
	args = []string{"--inventory", filepath.Join(f.Dir, filepath.FromSlash(f.Path))}
	if f.User != "" || f.KeyFile != "" {
		overlayPath := filepath.Join(dir, "overlay.yml")
		if err := WriteOverlay(overlayPath, []string{call.Host.Name}, f.User, f.KeyFile); err != nil {
			return nil, "", fmt.Errorf("host %s: %w", call.Host.Name, err)
		}
		extraPath := filepath.Join(dir, "settings.json")
		if err := WriteSettings(extraPath, f.User, f.KeyFile); err != nil {
			return nil, "", fmt.Errorf("host %s: %w", call.Host.Name, err)
		}
		args = append(args, "--inventory", overlayPath, "--extra-vars", "@"+extraPath)
	}
	limitPath := filepath.Join(dir, "limit")
	if err := os.WriteFile(limitPath, []byte(call.Host.Name+"\n"), 0o600); err != nil {
		return nil, "", fmt.Errorf("write limit: %w", err)
	}
	return append(args, "--limit", "@"+limitPath), f.Dir, nil
}

// stdoutCallback prints one JSON document for the whole call.
const stdoutCallback = "json"

// moduleEnv is added to mangest's own environment for each module run. The
// values win over any ansible.cfg, because Ansible reads its environment
// before its config files.
func moduleEnv(call ModuleCall) ([]string, error) {
	env := []string{
		// One JSON document on stdout instead of text meant for people.
		"ANSIBLE_LOAD_CALLBACK_PLUGINS=1",
		"ANSIBLE_STDOUT_CALLBACK=" + stdoutCallback,
		"ANSIBLE_NOCOLOR=1",
		"ANSIBLE_FORCE_COLOR=0",
		// Ansible adds StrictHostKeyChecking=no to ssh when this is off.
		"ANSIBLE_HOST_KEY_CHECKING=True",
		// Only the JSON inventory mangest writes is read, and the script
		// plugin never runs anything.
		"ANSIBLE_INVENTORY_ENABLED=yaml",
		"ANSIBLE_ASK_PASS=False",
		"ANSIBLE_BECOME_ASK_PASS=False",
		// An ansible.cfg or the environment can switch privilege escalation
		// on for every call. A call that did not ask for it would then go
		// through sudo, and a ping would test sudo instead of Python.
		"ANSIBLE_BECOME=" + strconv.FormatBool(call.Become),
		"ANSIBLE_RETRY_FILES_ENABLED=False",
	}
	if f := call.File; f != nil {
		// The file is read as a run reads it: only the INI and YAML
		// inventory plugins, the overlay is block YAML (WriteOverlay), and
		// a file they cannot read fails the call. The later values win
		// over the generated inventory's setting above.
		env = append(env,
			"ANSIBLE_INVENTORY_ENABLED=ansible.builtin.ini,ansible.builtin.yaml",
			"ANSIBLE_INVENTORY_UNPARSED_FAILED=True",
			"ANSIBLE_INVENTORY_ANY_UNPARSED_IS_FAILED=True",
			"ANSIBLE_HOST_PATTERN_MISMATCH=warning",
			// Ansible's log and the callbacks that write each result to a
			// file (tree, junit) would keep the whole result, every
			// variable of the file in it, where the repository's
			// ansible.cfg or the environment says. mangest keeps only the
			// few it may, so Ansible keeps nothing.
			// Naming only the stdout callback, which loads anyway, turns
			// the others off: an empty list stops ad-hoc Ansible with a
			// crash (measured on 2.21.4).
			"ANSIBLE_LOG_PATH="+os.DevNull,
			"ANSIBLE_CALLBACKS_ENABLED="+stdoutCallback)
		if f.Config != "" {
			env = append(env, "ANSIBLE_CONFIG="+f.Config)
		}
	}
	// Only ssh reads the known-hosts path. A local call must work whatever
	// the data folder is called, even a name ssh cannot be given.
	if call.Host.Connection == ConnectionSSH {
		ssh, err := SSHArgs(call.KnownHostsFile)
		if err != nil {
			return nil, err
		}
		env = append(env, "ANSIBLE_SSH_ARGS="+ssh)
	}
	return env, nil
}

// SSHArgs returns the ssh options mangest gives Ansible, as one string in
// the shell-like syntax of Ansible's ssh_args. Host keys are checked against
// knownHosts only, never the user's own known-hosts file. A host whose key
// is not there, or differs from the one there, makes ssh refuse to
// connect; nothing is ever added to it. ssh never prompts, and every call
// logs in afresh, so a connection test always tests a real login.
func SSHArgs(knownHosts string) (string, error) {
	if err := CheckSSHPath(knownHosts); err != nil {
		return "", fmt.Errorf("known-hosts file %q %w: move mangest's data folder to a path without quotes, backslashes, \"${\", \"{{\", \"{%%\", \"{#\" or control characters", knownHosts, err)
	}
	// Double quotes keep a path with spaces one file for ssh.
	userKnownHosts := `UserKnownHostsFile="` + sshPath(knownHosts) + `"`
	return strings.Join([]string{
		// ssh keeps an option's first value and Ansible puts these before a
		// playbook's or inventory's ssh_common_args and ssh_extra_args, so
		// those cannot add a key source or let ssh write one.
		"-o", "GlobalKnownHostsFile=/dev/null",
		"-o", "KnownHostsCommand=none",
		"-o", "UpdateHostKeys=no",
		"-o", "StrictHostKeyChecking=yes",
		"-o", shellQuote(userKnownHosts),
		"-o", "BatchMode=yes",
		// Log in with the server's key file only, not every key the user
		// has, so the test says whether that key works.
		"-o", "IdentitiesOnly=yes",
		"-o", "ControlMaster=no",
		"-o", "ControlPath=none",
	}, " "), nil
}

// CheckSSHPath says why path cannot reach ssh as a file option
// (IdentityFile, UserKnownHostsFile) through Ansible and still name the
// same file, or returns nil. ssh reads the option inside double quotes,
// where a backslash or a double quote changes the text, and replaces
// ${NAME} with an environment variable, with no way to write it literally.
// Ansible reads {{, {% and {# in a host variable as a template. A percent
// sign is fine: sshPath writes it as %%.
func CheckSSHPath(path string) error {
	switch {
	case !filepath.IsAbs(path):
		return errors.New("is not an absolute path")
	case strings.ContainsAny(path, `"\`):
		return errors.New("has a double quote or a backslash")
	case strings.Contains(path, "${"):
		return errors.New(`has "${"`)
	case strings.Contains(path, "{{"), strings.Contains(path, "{%"), strings.Contains(path, "{#"):
		return errors.New(`has "{{", "{%" or "{#"`)
	case hasControl(path):
		return errors.New("has a control character")
	}
	return nil
}

// sshPath writes a path checked by CheckSSHPath for an ssh file option.
// ssh reads % as the start of a token such as %h, and %% as a percent sign.
func sshPath(path string) string {
	return strings.ReplaceAll(path, "%", "%%")
}

// shellQuote quotes s for Ansible's shlex split of ssh_args.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func hasControl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// parseHostResult finds name's result in the JSON callback's output:
// plays[0].tasks[0].hosts[name]. Text Ansible printed before the JSON,
// such as a warning, is skipped.
func parseHostResult(stdout []byte, name string) *HostResult {
	start := jsonStart(stdout)
	if start < 0 {
		return nil
	}
	var doc struct {
		Plays []struct {
			Tasks []struct {
				Hosts map[string]rawHostResult `json:"hosts"`
			} `json:"tasks"`
		} `json:"plays"`
	}
	if err := json.NewDecoder(bytes.NewReader(stdout[start:])).Decode(&doc); err != nil {
		return nil
	}
	for _, p := range doc.Plays {
		for _, t := range p.Tasks {
			if h, ok := t.Hosts[name]; ok {
				return h.result()
			}
		}
	}
	return nil
}

// jsonStart is the offset of the first line that starts a JSON object.
func jsonStart(b []byte) int {
	for off := 0; off < len(b); {
		if b[off] == '{' {
			return off
		}
		nl := bytes.IndexByte(b[off:], '\n')
		if nl < 0 {
			return -1
		}
		off += nl + 1
	}
	return -1
}

// rawHostResult takes Ansible's values as they come: a module may put a
// list or an object where text usually is.
type rawHostResult struct {
	Failed       bool            `json:"failed"`
	Unreachable  bool            `json:"unreachable"`
	Msg          json.RawMessage `json:"msg"`
	ModuleStdout json.RawMessage `json:"module_stdout"`
	ModuleStderr json.RawMessage `json:"module_stderr"`
	Stdout       json.RawMessage `json:"stdout"`
	Stderr       json.RawMessage `json:"stderr"`
	RC           *int            `json:"rc"`
	Ping         json.RawMessage `json:"ping"`
	// Facts is read only by parseSetupFacts, which keeps the allow-list.
	Facts json.RawMessage `json:"ansible_facts"`
}

func (r rawHostResult) result() *HostResult {
	return &HostResult{
		Failed:       r.Failed,
		Unreachable:  r.Unreachable,
		Msg:          text(r.Msg),
		ModuleStdout: text(r.ModuleStdout),
		ModuleStderr: text(r.ModuleStderr),
		Stdout:       text(r.Stdout),
		Stderr:       text(r.Stderr),
		RC:           r.RC,
		Ping:         text(r.Ping),
		Facts:        parseSetupFacts(r.Facts),
	}
}

// text is a JSON string's value, or other JSON as compact text.
func text(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return string(raw)
	}
	return buf.String()
}

// Text returns Ansible's own words for what happened: the message, then
// the module's and the command's error output, each once, in that order.
func (h *HostResult) Text() string {
	if h == nil {
		return ""
	}
	return joinText(h.Msg, h.ModuleStderr, h.Stderr)
}

// joinText joins the non-empty parts with a newline, leaving out a part
// another one already contains.
func joinText(parts ...string) string {
	var kept []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		dup := false
		for i, k := range kept {
			if strings.Contains(k, p) {
				dup = true
				break
			}
			if strings.Contains(p, k) {
				kept[i] = p
				dup = true
				break
			}
		}
		if !dup {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, "\n")
}

// boundedBuffer keeps the first maxOutput bytes written to it and drops the
// rest, so a program that prints without end cannot fill memory.
type boundedBuffer struct {
	buf bytes.Buffer
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if room := maxOutput - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (b *boundedBuffer) Bytes() []byte  { return b.buf.Bytes() }
func (b *boundedBuffer) String() string { return b.buf.String() }
