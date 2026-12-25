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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ErrPlaybookNotInstalled means the ansible-playbook program is not on
// PATH.
var ErrPlaybookNotInstalled = errors.New("ansible-playbook is not on PATH")

// PlaybookCall is one ansible-playbook run, started the way docs/api.md,
// "How Ansible is started", describes.
type PlaybookCall struct {
	// Dir is the working folder: the run's own copy of the repository.
	Dir string
	// Playbook is the playbook's path, relative to Dir.
	Playbook string
	// Inventory and ExtraVars are absolute paths of the inventory and of
	// the JSON file of extra vars that holds the run's arguments.
	Inventory string
	ExtraVars string
	// Limit, for servers from a followed file, is the absolute path of the
	// file of their names (WriteLimit), and Inventory is then that file in
	// Dir. Overlay is the second inventory WriteOverlay wrote, or "" when
	// the followed file's own users and keys apply (docs/api-slice-2.md,
	// "How Ansible is started"). Settings, set with Overlay, is the file of
	// extra vars WriteSettings wrote, read after ExtraVars so its values
	// win.
	Limit    string
	Overlay  string
	Settings string
	// VaultFile, for servers from a followed file, is the vault password
	// file WriteVaultFile wrote, which takes the place of any the
	// repository or the machine names.
	VaultFile string
	// BecomePasswordFile, when non-empty, passes --become-password-file.
	BecomePasswordFile string
	// SecretExtraVars, when non-empty, passes resolved secret variables via -e @path.
	SecretExtraVars string
	// Config is the absolute path of the repository's ansible.cfg, or ""
	// when it has none.
	Config string
	// Check runs the playbook with --check, in dry-run mode.
	Check bool
	// Diff adds --diff, so the output shows the lines Ansible changes in
	// files. Without it a repository's ansible.cfg cannot turn diffs on
	// either: they can show a secret.
	Diff bool
	// Tags and SkipTags become --tags and --skip-tags when not empty.
	Tags     []string
	SkipTags []string
	// SSH is true when a host in the inventory connects over ssh, which
	// then checks and records host keys in KnownHostsFile only.
	SSH            bool
	KnownHostsFile string
}

// args is the command line after the program name. No argument value and
// no host name is on it: they are in the ExtraVars and Limit files.
func (c PlaybookCall) args() []string {
	args := []string{"--inventory", c.Inventory}
	if c.Overlay != "" {
		args = append(args, "--inventory", c.Overlay)
	}
	args = append(args, "--extra-vars", "@"+c.ExtraVars)
	if c.Settings != "" {
		args = append(args, "--extra-vars", "@"+c.Settings)
	}
	if c.SecretExtraVars != "" {
		args = append(args, "--extra-vars", "@"+c.SecretExtraVars)
	}
	if c.BecomePasswordFile != "" {
		args = append(args, "--become-password-file", c.BecomePasswordFile)
	}
	if c.Limit != "" {
		args = append(args, "--limit", "@"+c.Limit)
	}
	if c.Check {
		args = append(args, "--check")
	}
	if c.Diff {
		args = append(args, "--diff")
	}
	// The = form keeps a tag that starts with "-" from being read as an
	// option.
	if len(c.Tags) > 0 {
		args = append(args, "--tags="+strings.Join(c.Tags, ","))
	}
	if len(c.SkipTags) > 0 {
		args = append(args, "--skip-tags="+strings.Join(c.SkipTags, ","))
	}
	// After --, a playbook path that starts with "-" is still a path.
	return append(args, "--", c.Playbook)
}

// inventoryPlugins are the inventory plugins Ansible may read the call's
// inventories with.
func (c PlaybookCall) inventoryPlugins() string {
	if c.Limit != "" {
		return "ansible.builtin.ini,ansible.builtin.yaml"
	}
	return "yaml"
}

// playbookCallback prints a run's output as text, with the summary mangest
// reads.
const playbookCallback = "ansible.builtin.default"

// env is added to mangest's own environment. Ansible reads its environment
// before ansible.cfg, so these values win over the repository's file, which
// otherwise stays in effect for its role and collection paths and the rest.
func (c PlaybookCall) env() ([]string, error) {
	env := []string{
		// Plain text with the summary mangest reads, whatever callback the
		// repository chose.
		"ANSIBLE_STDOUT_CALLBACK=" + playbookCallback,
		"ANSIBLE_NOCOLOR=1",
		"ANSIBLE_FORCE_COLOR=0",
		// Ansible adds StrictHostKeyChecking=no to ssh when this is off.
		"ANSIBLE_HOST_KEY_CHECKING=True",
		// Only the JSON inventory mangest writes is read, and the script
		// plugin never runs anything. A repository's file is read with
		// only the INI and YAML plugins instead, so nothing in it runs
		// either.
		"ANSIBLE_INVENTORY_ENABLED=" + c.inventoryPlugins(),
		// Nothing can be typed in, so nothing may ask.
		"ANSIBLE_ASK_PASS=False",
		"ANSIBLE_BECOME_ASK_PASS=False",
		"ANSIBLE_ASK_VAULT_PASS=False",
		// A retry file would be written beside the playbook.
		"ANSIBLE_RETRY_FILES_ENABLED=False",
		// The warning for a hosts pattern that matches nothing names the
		// pattern for a run that targeted no chosen server; as an error it
		// would end the run before the plays that do match.
		"ANSIBLE_HOST_PATTERN_MISMATCH=warning",
		// Python buffers output to a pipe; each line should reach the run's
		// log as Ansible prints it.
		"PYTHONUNBUFFERED=1",
		// A dry run is read from the task banners (RealTasks): each says
		// whether its task runs in dry-run mode, shows only the
		// task's name, and is printed when the task starts, whatever its
		// result. Cowsay would draw the banners instead of printing them.
		"ANSIBLE_CHECK_MODE_MARKERS=True",
		"ANSIBLE_DISPLAY_ARGS_TO_STDOUT=False",
		"ANSIBLE_DISPLAY_OK_HOSTS=True",
		"ANSIBLE_DISPLAY_SKIPPED_HOSTS=True",
		"ANSIBLE_NOCOWS=True",
		// Diffs only on --diff (Diff): ansible.cfg's [diff] always would
		// otherwise turn them on.
		"ANSIBLE_DIFF_ALWAYS=False",
	}
	if c.Config != "" {
		// Named outright, so a setting in mangest's own environment cannot
		// put another file in its place.
		env = append(env, "ANSIBLE_CONFIG="+c.Config)
	}
	if c.Limit != "" {
		// A file the plugins cannot read fails the run.
		env = append(env,
			"ANSIBLE_INVENTORY_UNPARSED_FAILED=True",
			"ANSIBLE_INVENTORY_ANY_UNPARSED_IS_FAILED=True")
	}
	if c.Limit != "" || c.Overlay != "" || c.SecretExtraVars != "" || c.BecomePasswordFile != "" || c.VaultFile != "" {
		// Ansible's log, and the callbacks that write each result to a
		// file (tree, junit), get the output before mangest hides the
		// inventory's or credentials' secrets in it, where the repository's
		// ansible.cfg or mangest's environment says. So Ansible keeps
		// nothing itself. Naming only the stdout callback, which loads
		// anyway, turns the others off; an empty list would make Ansible
		// fail to load a callback with no name.
		//
		// Results are printed as JSON, where a value stays on one line
		// with the escapes valueHider knows. The repository's ansible.cfg
		// could choose YAML, which folds a long value across lines.
		env = append(env,
			"ANSIBLE_LOG_PATH="+os.DevNull,
			"ANSIBLE_CALLBACKS_ENABLED="+playbookCallback,
			"ANSIBLE_CALLBACK_RESULT_FORMAT=json")
	}
	if c.VaultFile != "" {
		// Both settings are replaced: either one left to the repository
		// or the machine could open an encrypted file whose values
		// mangest has not seen, so cannot hide.
		env = append(env,
			"ANSIBLE_VAULT_PASSWORD_FILE="+c.VaultFile,
			"ANSIBLE_VAULT_IDENTITY_LIST=mangest@"+c.VaultFile)
	}
	if c.SSH {
		ssh, err := SSHArgs(c.KnownHostsFile)
		if err != nil {
			return nil, err
		}
		env = append(env, "ANSIBLE_SSH_ARGS="+ssh)
	}
	return env, nil
}

// Playbook is a started ansible-playbook.
type Playbook struct {
	cmd *exec.Cmd
	// hold is the end of the pipe a held Ansible waits on (StartHeld),
	// until Release or Abort; nil once it is not held.
	hold *os.File
	// gone is closed once Wait has seen Ansible exit, before it reaps it,
	// and exited once Wait has reaped it.
	gone, exited chan struct{}

	// reapMu guards reaped, which Wait sets just before it reaps Ansible.
	// Until then Ansible's pid, and so the id of its process group, is
	// Ansible's even if it has exited: no other process can be given it.
	reapMu sync.Mutex
	reaped bool
}

// whileUnreaped calls f, unless Wait has started to reap Ansible, and
// keeps Wait from reaping it until f returns. It reports whether f was
// called.
func (p *Playbook) whileUnreaped(f func()) bool {
	p.reapMu.Lock()
	defer p.reapMu.Unlock()
	if p.reaped {
		return false
	}
	f()
	return true
}

// StartPlaybook starts ansible-playbook for call and returns once it has
// started. It runs in its own process group with no terminal and empty
// standard input. Its standard output and standard error go, merged in the
// order they were printed, to out, which one goroutine at a time writes to.
// When ctx ends, the whole process group is killed.
func StartPlaybook(ctx context.Context, call PlaybookCall, out io.Writer) (*Playbook, error) {
	p, err := StartHeld(ctx, call, out)
	if err != nil {
		return nil, err
	}
	if err := p.Release(); err != nil {
		_, werr := p.Wait()
		return nil, errors.Join(err, werr)
	}
	return p, nil
}

// StartHeld starts ansible-playbook as StartPlaybook does, but held: its
// process is there, with the pid, start time and process group Ansible
// will have, and Identity can read them, but it runs nothing until Release
// lets it. It returns once that process is what it stays while held.
// Abort, or the end of this program, ends it before Ansible runs.
// Release or Abort must be called before Wait, which must be called
// either way. Where there are no process groups it is not held.
func StartHeld(ctx context.Context, call PlaybookCall, out io.Writer) (*Playbook, error) {
	path, err := exec.LookPath("ansible-playbook")
	if err != nil {
		return nil, ErrPlaybookNotInstalled
	}
	env, err := call.env()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, path, call.args()...)
	cmd.Dir = call.Dir
	cmd.Env = childEnv(env...)
	// A nil Stdin reads from the null device: empty input, so a prompt
	// gets end of file instead of waiting.
	cmd.Stdin = nil
	// The same writer for both makes exec give Ansible one pipe for both,
	// so the order of the lines is kept.
	cmd.Stdout = out
	cmd.Stderr = out
	startAlone(cmd)
	cmd.WaitDelay = waitDelay
	release, ready, given, err := hold(cmd)
	if err != nil {
		return nil, fmt.Errorf("start ansible-playbook: %w", err)
	}
	err = cmd.Start()
	for _, f := range given {
		f.Close()
	}
	if err != nil {
		for _, f := range []*os.File{release, ready} {
			if f != nil {
				f.Close()
			}
		}
		return nil, fmt.Errorf("start ansible-playbook: %w", err)
	}
	if ready != nil {
		waitReady(ready)
		ready.Close()
	}
	return &Playbook{cmd: cmd, hold: release, gone: make(chan struct{}), exited: make(chan struct{})}, nil
}

// Release lets a held ansible-playbook run (see StartHeld). An error means
// it could not be told to: it ends without running Ansible, and Wait says
// how.
func (p *Playbook) Release() error {
	if p.hold == nil {
		return nil
	}
	// Three bytes reach a pipe whole or not at all. Once they have, the
	// process runs Ansible whatever closing the pipe gives.
	_, err := p.hold.Write([]byte("go\n"))
	p.hold.Close()
	p.hold = nil
	if err != nil {
		return fmt.Errorf("start ansible-playbook: %w", err)
	}
	return nil
}

// Abort ends a held ansible-playbook before it runs Ansible. Wait sees it
// exit.
func (p *Playbook) Abort() {
	if p.hold != nil {
		p.hold.Close()
		p.hold = nil
	}
}

// Held reports whether ansible-playbook is held: started by StartHeld
// where there are process groups, and neither released nor aborted yet.
// Abort ends only a held one.
func (p *Playbook) Held() bool { return p.hold != nil }

// Wait waits for ansible-playbook to end and for its output to be written.
// It returns Ansible's exit status, or -1 when it did not exit on its own,
// for example because it was killed. It must be called once, even when
// Stop is used.
func (p *Playbook) Wait() (exitCode int, err error) {
	waitExited(p.cmd.Process.Pid)
	close(p.gone)
	p.reapMu.Lock()
	p.reaped = true
	p.reapMu.Unlock()
	err = p.cmd.Wait()
	close(p.exited)
	if st := p.cmd.ProcessState; st != nil && st.Exited() {
		// A child that kept the output open past waitDelay does not change
		// what Ansible reported.
		return st.ExitCode(), nil
	}
	var exitErr *exec.ExitError
	if err == nil || errors.As(err, &exitErr) || errors.Is(err, exec.ErrWaitDelay) {
		return -1, nil
	}
	return -1, fmt.Errorf("wait for ansible-playbook: %w", err)
}

// Pid is the process id of ansible-playbook, which leads its own process
// group.
func (p *Playbook) Pid() int { return p.cmd.Process.Pid }

var (
	playbookCoreVersion    = regexp.MustCompile(`^ansible-playbook \[core ([^\]\s]+)\]`)
	playbookClassicVersion = regexp.MustCompile(`^ansible-playbook (\d\S*)$`)
	// Only the version number of each line is kept: the rest of the line
	// can name paths in the home folder of mangest's user.
	pythonVersion = regexp.MustCompile(`(?m)^\s*python version = (\d[^\s(]*)`)
	jinjaVersion  = regexp.MustCompile(`(?m)^\s*jinja version = (\d\S*)`)
)

// Versions are what ansible-playbook --version reports of itself and of
// what it runs on, version numbers only. A part it does not report is "".
type Versions struct {
	Core   string `json:"ansible_core"`
	Python string `json:"python"`
	Jinja  string `json:"jinja"`
}

// PlaybookVersion returns the version ansible-playbook reports, such as
// "2.21.4", run in dir. It returns ErrPlaybookNotInstalled when the program
// is missing, and "" with no error when it runs but its version cannot be
// read: a broken Ansible shows in the run itself.
func PlaybookVersion(ctx context.Context, dir string) (string, error) {
	v, err := PlaybookVersions(ctx, dir)
	return v.Core, err
}

// PlaybookVersions is PlaybookVersion with the versions of Python and
// Jinja that ansible-playbook reports beside its own.
func PlaybookVersions(ctx context.Context, dir string) (Versions, error) {
	path, err := exec.LookPath("ansible-playbook")
	if err != nil {
		return Versions{}, ErrPlaybookNotInstalled
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--version")
	cmd.Dir = dir
	// The run's own environment (childEnv), so what is recorded is what a
	// run's Ansible finds, not what mangest's wider environment would.
	cmd.Env = childEnv("ANSIBLE_NOCOLOR=1")
	cmd.Stdin = nil
	var stdout boundedBuffer
	cmd.Stdout = &stdout
	startAlone(cmd)
	cmd.WaitDelay = waitDelay
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return Versions{}, context.Cause(ctx)
		}
		return Versions{}, nil
	}
	return parseVersions(stdout.String()), nil
}

func parseVersions(out string) Versions {
	v := Versions{Core: parsePlaybookVersion(out)}
	if m := pythonVersion.FindStringSubmatch(out); m != nil {
		v.Python = m[1]
	}
	if m := jinjaVersion.FindStringSubmatch(out); m != nil {
		v.Jinja = m[1]
	}
	return v
}

func parsePlaybookVersion(out string) string {
	first, _, _ := strings.Cut(out, "\n")
	first = strings.TrimSpace(first)
	for _, re := range []*regexp.Regexp{playbookCoreVersion, playbookClassicVersion} {
		if m := re.FindStringSubmatch(first); m != nil {
			return m[1]
		}
	}
	return ""
}

// ExtraVars encodes vars as a JSON file of extra vars. Every string in
// it, at any depth, is marked unsafe, so Ansible uses it as text and never
// evaluates a template in it: an argument cannot run a lookup or a command
// on this machine. Names are left as they are; Ansible does not evaluate
// them. vars should be decoded with json.Decoder.UseNumber, so numbers are
// passed on exactly. vars must pass CheckExtraVars.
func ExtraVars(vars map[string]any) ([]byte, error) {
	if err := CheckExtraVars(vars); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(unsafeStrings(vars)); err != nil {
		return nil, fmt.Errorf("encode extra vars: %w", err)
	}
	return buf.Bytes(), nil
}

// unsafeMarker is how Ansible's JSON decoder, which reads a JSON extra-vars
// file, takes a value that must not be templated.
const unsafeMarker = "__ansible_unsafe"

// ErrUnreadableVars means extra vars hold a value Ansible would not read
// back as given from a JSON file.
var ErrUnreadableVars = errors.New("a value Ansible cannot read back as given")

// MaxVarsDepth is how deeply objects and lists may nest in one value.
// Ansible reads the file with Python's recursive JSON decoder, which gives
// up a few hundred levels down (past 250 with ansible-core 2.21 on this
// machine); Ansible then reads the file again as YAML, where every string
// is a template.
const MaxVarsDepth = 100

// markerKeys are the object keys Ansible's JSON decoder takes as its own
// markers. It replaces any object holding one, whatever else the object
// holds, and no JSON spelling of the key escapes that: the decoder sees
// keys decoded. Measured with ansible-core 2.21, which then reads the whole
// file again as YAML, wrappers and all.
var markerKeys = []string{unsafeMarker, "__ansible_vault", "__ansible_type"}

// maxIntegerDigits is the most digits Python reads into an integer.
const maxIntegerDigits = 4300

// CheckExtraVars reports, as ErrUnreadableVars, a value in vars that
// Ansible would not read back as given from the file ExtraVars writes: an
// object holding the key __ansible_unsafe, __ansible_vault or
// __ansible_type at any depth, objects and lists nested deeper than
// MaxVarsDepth, an integer of more than 4300 digits, or a number that does
// not fit a 64-bit float, such as 1e400, which Ansible reads as infinity.
// Each would change the value or make Ansible fail, and the first two
// would make it read the file as YAML, evaluating every string in it.
// Integers are held to the float's range too, though Python reads them
// exactly: mangest's API returns arguments as JSON, and a client that reads
// numbers as 64-bit floats, as a web page does, would show infinity.
func CheckExtraVars(vars map[string]any) error {
	for name, v := range vars {
		if slices.Contains(markerKeys, name) {
			return fmt.Errorf("%w: Ansible takes the name %q as its own marker", ErrUnreadableVars, name)
		}
		if err := checkValue(name, v, 0); err != nil {
			return err
		}
	}
	return nil
}

func checkValue(name string, v any, depth int) error {
	switch v := v.(type) {
	case map[string]any:
		if depth++; depth > MaxVarsDepth {
			return fmt.Errorf("%w: %s nests objects and lists more than %d deep", ErrUnreadableVars, name, MaxVarsDepth)
		}
		for k, e := range v {
			if slices.Contains(markerKeys, k) {
				return fmt.Errorf("%w: %s holds the key %q, which Ansible takes as its own marker", ErrUnreadableVars, name, k)
			}
			if err := checkValue(name, e, depth); err != nil {
				return err
			}
		}
	case []any:
		if depth++; depth > MaxVarsDepth {
			return fmt.Errorf("%w: %s nests objects and lists more than %d deep", ErrUnreadableVars, name, MaxVarsDepth)
		}
		for _, e := range v {
			if err := checkValue(name, e, depth); err != nil {
				return err
			}
		}
	case json.Number:
		digits := strings.TrimPrefix(string(v), "-")
		if !strings.ContainsAny(digits, ".eE") && len(digits) > maxIntegerDigits {
			return fmt.Errorf("%w: %s is an integer of more than %d digits", ErrUnreadableVars, name, maxIntegerDigits)
		}
		// Only overflow is refused. A number too small rounds to 0, as
		// every float rounds to the nearest one there is.
		if _, err := strconv.ParseFloat(string(v), 64); errors.Is(err, strconv.ErrRange) {
			return fmt.Errorf("%w: %s is a number beyond ±1.8e308, the largest a 64-bit float holds", ErrUnreadableVars, name)
		}
	}
	return nil
}

func unsafeStrings(v any) any {
	switch v := v.(type) {
	case string:
		return map[string]any{unsafeMarker: v}
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			out[k] = unsafeStrings(e)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = unsafeStrings(e)
		}
		return out
	}
	return v
}
