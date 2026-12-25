// Package repotest helps tests that connect git repositories. It keeps git
// off the user's own settings and credentials, and makes source
// repositories in temporary folders that check they are never changed by
// anything but the test.
package repotest

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// unsetEnv are variables a test run may inherit that would point git at
// another repository, a credential, a prompt program or an ssh command.
var unsetEnv = []string{
	"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
	"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_COMMON_DIR", "GIT_CONFIG",
	"GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT", "GIT_NAMESPACE",
	"GIT_CEILING_DIRECTORIES", "GIT_ASKPASS", "SSH_ASKPASS",
	"GIT_SSH", "GIT_SSH_COMMAND", "GIT_SSH_VARIANT", "GIT_PROXY_COMMAND",
	"SSH_AUTH_SOCK", "GIT_TRACE", "GIT_REDIRECT_STDERR",
}

// IsolateGit makes every git the tests start read no system or user
// settings, so no credential helper, key or ssh command of the user's is
// used, and no inherited variable points git anywhere else. Call it from
// TestMain before the tests run.
func IsolateGit() error {
	for _, name := range unsetEnv {
		if err := os.Unsetenv(name); err != nil {
			return err
		}
	}
	for name, value := range map[string]string{
		"GIT_CONFIG_NOSYSTEM": "1",
		"GIT_CONFIG_GLOBAL":   os.DevNull,
	} {
		if err := os.Setenv(name, value); err != nil {
			return err
		}
	}
	return nil
}

// Source is a repository a test connects mangest to. Only the test changes
// it, through Git; any other change to its refs, HEAD, settings or working
// tree fails the test, at the next Git call and when the test ends.
type Source struct {
	// Dir is the repository's folder, which a test connects by path.
	Dir  string
	want string
}

// NewSource makes a repository in a temporary folder with one commit on
// branch.
func NewSource(t *testing.T, branch string) *Source {
	t.Helper()
	return NewSourceAt(t, filepath.Join(t.TempDir(), "source"), branch)
}

// NewSourceAt makes a repository in dir, which must not exist yet but
// whose parent may, with one commit on branch.
func NewSourceAt(t *testing.T, dir, branch string) *Source {
	t.Helper()
	s := &Source{Dir: dir}
	if err := os.MkdirAll(filepath.Dir(s.Dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(s.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	s.run(t, "init", "--quiet", "--initial-branch="+branch)
	s.want = s.state(t)
	s.Commit(t, "first")
	t.Cleanup(func() { s.Check(t) })
	return s
}

// Write writes a file in the source's working tree, as the test, without
// adding or committing it.
func (s *Source) Write(t *testing.T, name, content string) {
	t.Helper()
	s.Check(t)
	if err := os.WriteFile(filepath.Join(s.Dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	s.want = s.state(t)
}

// Commit writes a file named after the message and commits it, and
// returns the new commit.
func (s *Source) Commit(t *testing.T, message string) string {
	t.Helper()
	name := strings.ReplaceAll(message, " ", "-") + ".txt"
	s.Check(t)
	if err := os.WriteFile(filepath.Join(s.Dir, name), []byte(message+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.want = s.state(t)
	s.Git(t, "add", "--", name)
	s.Git(t, "commit", "--quiet", "--message", message)
	return s.Head(t)
}

// Git runs git in the source as the test, after checking that nothing else
// changed the source since the test last did, and returns its output.
func (s *Source) Git(t *testing.T, args ...string) string {
	t.Helper()
	s.Check(t)
	out := s.run(t, args...)
	s.want = s.state(t)
	return out
}

// Head returns the commit the source's HEAD is on.
func (s *Source) Head(t *testing.T) string {
	t.Helper()
	return strings.TrimSpace(s.run(t, "rev-parse", "--verify", "HEAD^{commit}"))
}

// Check fails the test if the source changed since the test last changed
// it.
func (s *Source) Check(t *testing.T) {
	t.Helper()
	if got := s.state(t); got != s.want {
		t.Errorf("the source repository changed behind the test.\nbefore:\n%s\nafter:\n%s", s.want, got)
		s.want = got
	}
}

func (s *Source) run(t *testing.T, args ...string) string {
	t.Helper()
	out, err := Run(s.Dir, args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Run runs git in dir with a fixed author and no signing, and returns its
// standard output. A git that fails is an error carrying its output.
func Run(dir string, args ...string) (string, error) {
	full := append([]string{
		"-c", "user.name=mangest test", "-c", "user.email=test@example.invalid",
		"-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false",
		"-c", "core.hooksPath=" + os.DevNull,
	}, args...)
	cmd := exec.Command("git", full...)
	cmd.Dir = dir
	// Reading the source's state must not change it: without this, git
	// status rewrites the index to cache file times.
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s in %s: %v: %s", strings.Join(args, " "), dir, err, stderr.String())
	}
	return stdout.String(), nil
}

// state describes the source's refs, HEAD, settings and every file in its
// working tree, with a hash of each file's contents.
func (s *Source) state(t *testing.T) string {
	t.Helper()
	var b strings.Builder
	head, _ := os.ReadFile(filepath.Join(s.Dir, ".git", "HEAD"))
	fmt.Fprintf(&b, "HEAD: %s", head)
	b.WriteString(s.run(t, "for-each-ref", "--format=%(refname) %(objectname) %(symref)"))
	config, _ := os.ReadFile(filepath.Join(s.Dir, ".git", "config"))
	fmt.Fprintf(&b, "config: %x\n", sha256.Sum256(config))
	fmt.Fprintf(&b, "status:\n%s", s.run(t, "status", "--porcelain=v1", "--ignored", "--untracked-files=all"))
	err := filepath.WalkDir(s.Dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(s.Dir, path)
		if rel == ".git" {
			return filepath.SkipDir
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			fmt.Fprintf(&b, "%s/ %v\n", rel, info.Mode())
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			fmt.Fprintf(&b, "%s -> %s\n", rel, target)
		default:
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			fmt.Fprintf(&b, "%s %v %x\n", rel, info.Mode(), sha256.Sum256(data))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}
