package repos

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ErrCommitMissing means mangest's copy of the repository does not hold
// the commit asked for, for example because a sync after a rewritten
// history left it out.
var ErrCommitMissing = errors.New("mangest's copy of the repository does not have that commit")

// fullCommit is a full commit hash: SHA-1, or SHA-256.
var fullCommit = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// Export writes the repository's files at commit into dest, a folder that
// must not exist yet but whose parent must. dest gets the files only, with
// no .git, so nothing a run does there can reach mangest's checkout or its
// history. The files come from git's own record of the commit, not from the
// checkout's folder, and a sync of the repository waits until the copy is
// done. Errors: ErrNotFound, ErrCheckoutMissing, ErrCommitMissing,
// ErrGitMissing, or the context's cause. On an error, dest may hold part of
// the files.
func (s *Service) Export(ctx context.Context, id int64, commit, dest string) error {
	unlock, err := s.locks.lock(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	return s.export(ctx, id, commit, dest)
}

// CommitAuthor is the author's name of commit as Git records it in
// mangest's copy of the repository: shown to a reviewer, labelled as not
// checked, since anyone can write any name into a commit (finding M10). It
// only reads, under the repository's lock. Errors: ErrNotFound,
// ErrCheckoutMissing, ErrCommitMissing, ErrGitMissing.
func (s *Service) CommitAuthor(ctx context.Context, id int64, commit string) (string, error) {
	if !fullCommit.MatchString(commit) {
		return "", ErrCommitMissing
	}
	unlock, err := s.locks.lock(ctx, id)
	if err != nil {
		return "", err
	}
	defer unlock()
	if _, err := s.byID(ctx, id); err != nil {
		return "", err
	}
	if !s.hasCheckout(id) {
		return "", ErrCheckoutMissing
	}
	gitDir := filepath.Join(s.CheckoutDir(id), ".git")
	gctx, cancel := context.WithTimeoutCause(ctx, s.timeout, errTimedOut)
	defer cancel()
	out, err := runGit(gctx, s.reposDir, "", "--git-dir="+gitDir, "log", "-1", "--no-show-signature", "--format=%an", commit+"^{commit}", "--")
	var f *failure
	if errors.As(err, &f) && !f.timedOut {
		return "", ErrCommitMissing
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// MarkInputsComplete records commit as the repository's last complete
// sync, inputs_commit, when it is still the commit mangest has: the sync
// and every read that follows it ran at it (docs/api-execution.md, 4.1).
func (s *Service) MarkInputsComplete(ctx context.Context, id int64, commit string) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE repositories SET inputs_commit = ? WHERE id = ? AND commit_hash = ?`,
		commit, id, commit); err != nil {
		return fmt.Errorf("repos: record the complete sync of repository %d: %w", id, err)
	}
	return nil
}

// export is Export for a caller that holds the repository's lock.
func (s *Service) export(ctx context.Context, id int64, commit, dest string) error {
	if !fullCommit.MatchString(commit) {
		return fmt.Errorf("repos: export: %q is not a full commit hash", commit)
	}
	if !filepath.IsAbs(dest) {
		return fmt.Errorf("repos: export: %q is not an absolute path", dest)
	}
	if _, err := s.byID(ctx, id); err != nil {
		return err
	}
	if !s.hasCheckout(id) {
		return ErrCheckoutMissing
	}
	gitDir := filepath.Join(s.CheckoutDir(id), ".git")
	if err := os.Mkdir(dest, 0o700); err != nil {
		return fmt.Errorf("repos: export: %w", err)
	}
	// git writes the files through an index of its own, kept beside dest,
	// so the checkout's index is never touched.
	tmp, err := os.MkdirTemp(filepath.Dir(dest), ".export-index-")
	if err != nil {
		return fmt.Errorf("repos: export: %w", err)
	}
	defer os.RemoveAll(tmp)
	env := []string{"GIT_INDEX_FILE=" + filepath.Join(tmp, "index")}

	gctx, cancel := context.WithTimeoutCause(ctx, s.timeout, errTimedOut)
	defer cancel()
	git := func(args ...string) error {
		full := append([]string{"--git-dir=" + gitDir, "--work-tree=" + dest}, args...)
		_, err := runGitEnv(gctx, s.reposDir, "", env, full...)
		var f *failure
		if errors.As(err, &f) {
			return fmt.Errorf("repos: export %s of repository %d: %w", commit, id, f)
		}
		return err
	}
	if err := git("cat-file", "-e", commit+"^{commit}"); err != nil {
		var f *failure
		if errors.As(err, &f) && !f.timedOut {
			return ErrCommitMissing
		}
		return err
	}
	if err := git("read-tree", commit+"^{commit}"); err != nil {
		return err
	}
	return git("checkout-index", "--all", "--force")
}
