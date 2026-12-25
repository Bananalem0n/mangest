package repos

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
)

// asideName is the folder in a sync's work folder that the old checkout
// is moved to while the new one takes its place.
const asideName = "old"

// buildCopy makes fresh, a new checkout of the commit at remote in the
// checkout dir, on the record's branch and with the record's url as its
// origin, and returns the commit. dir is only read.
func (s *Service) buildCopy(ctx context.Context, dir, fresh string, repo Repository, remote string) (string, error) {
	git := func(checkout string, args ...string) (string, error) {
		out, err := runGit(ctx, s.reposDir, checkout, args...)
		var f *failure
		switch {
		case err == nil:
			return strings.TrimSpace(out), nil
		case !errors.As(err, &f):
			return "", err
		case f.timedOut:
			return "", describe(OpSync, f, repo.Branch, s.timeout)
		}
		return "", &GitError{Op: OpSync, Output: f.output,
			Message: "git fetched the repository but could not make a copy of the new commit, so mangest's copy is still on the commit it had. Sync again, and check mangest's data folder if it keeps happening."}
	}
	target, err := git(dir, "rev-parse", "--verify", "--quiet", remote+"^{commit}")
	if err != nil {
		return "", err
	}
	// A local clone hard-links the objects of mangest's own copy instead
	// of copying them. --no-checkout: the files come from the new commit,
	// below.
	if _, err := git("", "clone", "--quiet", "--local", "--no-checkout", "--no-tags",
		"--single-branch", "--branch", repo.Branch, "--", dir, fresh); err != nil {
		return "", err
	}
	// Brings the fetched commit over, if the clone did not already.
	if _, err := git(fresh, "fetch", "--quiet", "--no-tags", "--no-recurse-submodules",
		"--no-auto-maintenance", "--", dir, "+"+remote+":"+remote); err != nil {
		return "", err
	}
	if _, err := git(fresh, "checkout", "--quiet", "--force", "--no-recurse-submodules", "-B", repo.Branch, target, "--"); err != nil {
		return "", err
	}
	if _, err := git(fresh, "config", "remote.origin.url", repo.URL); err != nil {
		return "", err
	}
	head, err := git(fresh, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err != nil {
		return "", err
	}
	if head != target {
		return "", fmt.Errorf("sync: the new copy is at %s, want %s", head, target)
	}
	return target, nil
}

// swap moves the checkout dir to aside and fresh to dir, then runs save.
// If a step fails, the old checkout goes back to dir, so it always matches
// the record. If mangest stops before that, New's settleSync does it.
func swap(dir, fresh, aside string, save func() error) error {
	if err := os.Rename(dir, aside); err != nil {
		return fmt.Errorf("sync: move the old copy aside: %w", err)
	}
	putBack := func(err error) error {
		if rerr := os.Rename(aside, dir); rerr != nil {
			return errors.Join(err, fmt.Errorf("sync: put the old copy back: %w", rerr))
		}
		return err
	}
	if err := os.Rename(fresh, dir); err != nil {
		return putBack(fmt.Errorf("sync: move the new copy into place: %w", err))
	}
	if err := save(); err != nil {
		if rerr := os.Rename(dir, fresh); rerr != nil {
			return errors.Join(err, fmt.Errorf("sync: move the new copy out: %w", rerr))
		}
		return putBack(err)
	}
	return nil
}
