package repos

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Operations, as GitError.Op names them.
const (
	OpConnect = "connect"
	OpSync    = "sync"
)

// GitError is git failing to clone or sync a repository: it could not reach
// or read it, or did not finish in time.
type GitError struct {
	// Op is OpConnect or OpSync.
	Op string
	// Message says in plain words what happened and what to do.
	Message string
	// Output is git's own text.
	Output string
	// HostKey is set when git was not run because the repository's git
	// host has no confirmed key (docs/api-slice-7.md, "The repository's git
	// host").
	HostKey *UntrustedHostError
	// NoCopy is set when a sync failed and mangest has no earlier copy of
	// the repository to use instead.
	NoCopy bool
}

func (e *GitError) Error() string { return "git " + e.Op + ": " + e.Message }

// maxOutput bounds what is kept of git's output. Its error text is a few
// lines.
const maxOutput = 64 << 10

// waitDelay is how long to wait for output to close after git exits or is
// killed, in case a child it left behind still holds it.
const waitDelay = 2 * time.Second

// localRepoEnv is what "git rev-parse --local-env-vars" prints: variables
// that point git at a repository other than the one in its working folder.
// mangest is often started from inside a repository or a git hook, and git
// would otherwise act on that repository instead of the checkout.
var localRepoEnv = []string{
	"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_CONFIG", "GIT_CONFIG_PARAMETERS",
	"GIT_CONFIG_COUNT", "GIT_OBJECT_DIRECTORY", "GIT_DIR", "GIT_WORK_TREE",
	"GIT_IMPLICIT_WORK_TREE", "GIT_GRAFT_FILE", "GIT_INDEX_FILE",
	"GIT_NO_REPLACE_OBJECTS", "GIT_REPLACE_REF_BASE", "GIT_PREFIX",
	"GIT_SHALLOW_FILE", "GIT_COMMON_DIR",
}

// allowedProtocols are the transports git may use. ext:: and other helpers
// would run a program named in the URL.
const allowedProtocols = "file:git:http:https:ssh"

// gitEnv is mangest's environment for git: never a prompt, English messages
// mangest can recognise, and only the transports git reaches repositories
// with. The machine's git credentials (an SSH agent, a credential helper)
// stay in effect, because mangest relies on them for private
// repositories.
func gitEnv() []string {
	drop := map[string]bool{}
	for _, name := range localRepoEnv {
		drop[name] = true
	}
	for _, name := range []string{"GIT_TERMINAL_PROMPT", "GIT_ASKPASS", "SSH_ASKPASS_REQUIRE", "GIT_ALLOW_PROTOCOL", "LC_ALL"} {
		drop[name] = true
	}
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if !drop[name] {
			env = append(env, kv)
		}
	}
	return append(env,
		"GIT_TERMINAL_PROMPT=0",
		// Empty, git asks no askpass program, not even core.askPass or
		// SSH_ASKPASS, and falls back to the terminal prompt, which is off.
		"GIT_ASKPASS=",
		// ssh has no terminal either (see startAlone), and this keeps it
		// from asking through a window.
		"SSH_ASKPASS_REQUIRE=never",
		"GIT_ALLOW_PROTOCOL="+allowedProtocols,
		"LC_ALL=C",
	)
}

// gitConfig is given to every git command. No hook runs, since mangest
// runs only git's own code. With credential.interactive off, git asks no
// one for a login when its credential helpers have none, not even through
// a prompt program, and fails at once.
var gitConfig = []string{
	"-c", "core.hooksPath=" + os.DevNull,
	"-c", "credential.interactive=false",
}

// failure is a git command that ran and did not succeed.
type failure struct {
	output   string
	timedOut bool
}

func (f *failure) Error() string {
	if f.timedOut {
		return "git timed out"
	}
	return "git failed: " + f.output
}

// errTimedOut is the cause of a git context whose time limit passed.
var errTimedOut = errors.New("git took longer than its time limit")

// runGit runs git with args in dir. checkout, when not "", is the checkout
// git works on: it is named outright, so git never looks for a repository
// in the folders above. It returns git's standard output. A git that exits
// with an error, or is stopped by the time limit in ctx (errTimedOut), is a
// *failure. When ctx ends for another reason, the context's cause is
// returned.
func runGit(ctx context.Context, dir, checkout string, args ...string) (string, error) {
	return runGitEnv(ctx, dir, checkout, nil, args...)
}

// runGitEnv is runGit with env added to mangest's environment for git.
func runGitEnv(ctx context.Context, dir, checkout string, env []string, args ...string) (string, error) {
	path, err := exec.LookPath("git")
	if err != nil {
		return "", ErrGitMissing
	}
	full := append([]string{}, gitConfig...)
	if checkout != "" {
		full = append(full, "--git-dir="+filepath.Join(checkout, ".git"), "--work-tree="+checkout)
	}
	full = append(full, args...)
	cmd := exec.CommandContext(ctx, path, full...)
	cmd.Dir = dir
	cmd.Env = append(gitEnv(), env...)
	// A nil Stdin reads from the null device, so a prompt gets end of file
	// instead of waiting.
	cmd.Stdin = nil
	var stdout, stderr boundedBuffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	startAlone(cmd)
	cmd.WaitDelay = waitDelay

	runErr := cmd.Run()
	if cmd.ProcessState != nil && cmd.ProcessState.Exited() {
		if cmd.ProcessState.ExitCode() == 0 {
			return stdout.String(), nil
		}
		return "", &failure{output: joinText(stderr.String(), stdout.String())}
	}
	if errors.Is(context.Cause(ctx), errTimedOut) {
		return "", &failure{output: joinText(stderr.String(), stdout.String()), timedOut: true}
	}
	if ctx.Err() != nil {
		return "", context.Cause(ctx)
	}
	return "", fmt.Errorf("run git %s: %w", args[0], runErr)
}

// describe turns a failure into a GitError with a plain message. branch is
// the branch the operation asked for, or "".
func describe(op string, f *failure, branch string, limit time.Duration) *GitError {
	return &GitError{Op: op, Message: message(op, f, branch, limit), Output: f.output}
}

func message(op string, f *failure, branch string, limit time.Duration) string {
	out := strings.ToLower(f.output)
	has := func(parts ...string) bool {
		for _, p := range parts {
			if strings.Contains(out, p) {
				return true
			}
		}
		return false
	}
	switch {
	case f.timedOut:
		return fmt.Sprintf("git did not finish within %s, so mangest stopped it. Check that this machine can reach the repository, then try again.", duration(limit))
	case branch != "" && (has("couldn't find remote ref") || (has("remote branch") && has("not found"))):
		return noBranch(op, branch)
	case has("terminal prompts disabled", "could not read username", "could not read password",
		"unable to get password from user",
		"authentication failed", "permission denied (publickey", "permission denied, please try again",
		"host key verification failed", "access denied", "returned error: 401", "returned error: 403"):
		return "git could not log in to the repository. mangest uses the git login already set up on this machine for the user it runs as, such as an SSH key or a credential helper. Set one up, then try again."
	case has("does not exist", "does not appear to be a git repository", "not a git repository",
		"repository not found", "not found", "could not resolve host", "connection refused",
		"timed out", "no route to host", "network is unreachable", "unable to access",
		"could not read from remote repository"):
		if op == OpSync {
			return "git could not reach the repository at its url. Check that the repository still exists and that this machine can reach it, then sync again."
		}
		return "git could not find a repository at that url, or could not reach it. Check the url, and that this machine can reach it."
	}
	if op == OpSync {
		return "git could not fetch the repository. git's own message says why."
	}
	return "git could not clone the repository. git's own message says why."
}

// noBranch says the repository does not have the branch op asked for.
func noBranch(op, branch string) string {
	if op == OpSync {
		return fmt.Sprintf("The repository no longer has a branch named %s, so mangest cannot sync it. Connect the repository again with a branch that exists.", branch)
	}
	return fmt.Sprintf("The repository has no branch named %s. Check the name, or leave branch out to use the repository's default branch.", branch)
}

// duration writes a time limit in plain words.
func duration(d time.Duration) string {
	if d >= 2*time.Minute && d%time.Minute == 0 {
		return fmt.Sprintf("%d minutes", d/time.Minute)
	}
	if s := d.Round(time.Second) / time.Second; s != 1 {
		return fmt.Sprintf("%d seconds", s)
	}
	return "1 second"
}

// joinText joins the non-empty parts with a newline.
func joinText(parts ...string) string {
	var kept []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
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

func (b *boundedBuffer) String() string { return b.buf.String() }
