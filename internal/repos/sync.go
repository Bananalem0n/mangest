package repos

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// Sync fetches the repository's branch and moves the checkout to the
// commit the remote has for it. It never merges: the new checkout is a
// fresh copy of that commit, because mangest holds no changes of its own.
// The copy is built beside the checkout and swapped in only when it is
// complete, so a failed sync leaves the checkout and the record as they
// were. A checkout that is missing, as after a restored backup, which holds
// none, is cloned again from the record. Errors: ErrNotFound,
// ErrGitMissing, *GitError, or the context's cause.
func (s *Service) Sync(ctx context.Context, id int64) (Repository, error) {
	unlock, err := s.locks.lock(ctx, id)
	if err != nil {
		return Repository{}, err
	}
	defer unlock()
	return s.sync(ctx, id, true)
}

// sync is Sync for a caller that holds the repository's lock. byHand is
// set for a sync a person asked for, which a kept git host key lets
// through (checkGitHost). A sync that fails with a *GitError is recorded
// on the repository; a good one clears that record.
func (s *Service) sync(ctx context.Context, id int64, byHand bool) (Repository, error) {
	repo, err := s.byID(ctx, id)
	if err != nil {
		return Repository{}, err
	}
	usable, err := s.usableCheckout(ctx, repo)
	if err != nil {
		return Repository{}, err
	}
	repo, err = s.syncCopy(ctx, repo, usable, byHand)
	var failed *GitError
	if errors.As(err, &failed) {
		failed.NoCopy = !usable
	} else if err != nil && !usable && ctx.Err() != nil {
		// The caller left during the clone. With a copy to fall back on that
		// changes nothing; without one the record must not say "synced".
		failed = &GitError{Op: OpSync, NoCopy: true, Output: err.Error(),
			Message: "mangest was stopped while it fetched this repository again, so it has no copy of it yet. Sync the repository again."}
	}
	if failed != nil {
		if rerr := s.recordFailedSync(context.WithoutCancel(ctx), id, failed); rerr != nil {
			return Repository{}, errors.Join(err, rerr)
		}
	}
	return repo, err
}

// hasCheckout reports whether repository id's checkout is in the data
// folder, with its history.
func (s *Service) hasCheckout(id int64) bool {
	info, err := os.Stat(filepath.Join(s.CheckoutDir(id), ".git"))
	return err == nil && info.IsDir()
}

// usableCheckout reports whether repo's checkout is there and git can read
// the commit it is on. A sync clones any other again.
func (s *Service) usableCheckout(ctx context.Context, repo Repository) (bool, error) {
	if !s.hasCheckout(repo.ID) {
		return false, nil
	}
	gctx, cancel := context.WithTimeoutCause(ctx, s.timeout, errTimedOut)
	defer cancel()
	_, err := s.head(gctx, s.CheckoutDir(repo.ID))
	var f *failure
	switch {
	case err == nil:
		return true, nil
	case !errors.As(err, &f):
		return false, err
	case f.timedOut:
		// A slow disk is not a broken copy.
		return true, nil
	}
	return false, nil
}

// recordFailedSync keeps a failed sync's message and git's text on the
// record, which still names the last good copy.
func (s *Service) recordFailedSync(ctx context.Context, id int64, ge *GitError) error {
	now := s.now().UTC().Truncate(time.Second)
	_, err := s.db.ExecContext(ctx, `UPDATE repositories SET sync_status = ?, sync_error = ?, sync_detail = ?,
		sync_failed_at = ? WHERE id = ?`, SyncFailed, ge.Message, ge.Output, now.Format(time.RFC3339), id)
	if err != nil {
		return fmt.Errorf("record the failed sync: %w", err)
	}
	return nil
}

// syncCopy is the sync itself. usable is whether repo has a checkout to
// fetch into; without one the branch is cloned again. Both ways check the
// git host, sign in, and swap the new copy in alike.
func (s *Service) syncCopy(ctx context.Context, repo Repository, usable, byHand bool) (Repository, error) {
	id, dir := repo.ID, s.CheckoutDir(repo.ID)
	if !usable {
		// The data folder may be a new one since the connect checked this.
		if ferr := s.checkSource(repo.URL); ferr != nil {
			return Repository{}, &GitError{Op: OpSync, Output: ferr.Message,
				Message: "This repository's address is inside mangest's data folder, or holds it, so mangest cannot copy it. Start mangest with a data folder somewhere else, then sync again."}
		}
	}

	if err := s.checkGitHost(ctx, repo.ProjectID, repo.URL, byHand); err != nil {
		var u *UntrustedHostError
		if errors.As(err, &u) {
			u.Repository = &RepoRef{ID: repo.ID, Name: repo.Name}
			return Repository{}, &GitError{Op: OpSync, HostKey: u, Message: untrustedMessage(u, "try again")}
		}
		return Repository{}, err
	}
	extraEnv, secret, cleanAuth, err := s.gitAuthEnv(ctx, repo.ProjectID, repo.AuthCredentialID)
	if err != nil {
		return Repository{}, err
	}
	defer cleanAuth()

	work, err := os.MkdirTemp(s.reposDir, syncPrefix+strconv.FormatInt(id, 10)+"-")
	if err != nil {
		return Repository{}, fmt.Errorf("create a folder for the new copy: %w", err)
	}
	defer func() {
		// Holds the old copy after a swap, or the new one after a failure.
		// What cannot be removed now goes when mangest next starts.
		_ = removeTree(work)
	}()
	fresh := filepath.Join(work, "new")

	remote := "refs/remotes/origin/" + repo.Branch
	var commit string
	if usable {
		err = s.fetch(ctx, dir, repo, remote, extraEnv)
	} else {
		_, commit, err = s.clone(ctx, OpSync, repo.URL, repo.Branch, fresh, extraEnv)
	}
	if err != nil {
		var ge *GitError
		if errors.As(err, &ge) && hostKeyRefused(ge.Output) {
			s.seeGitHostKey(context.WithoutCancel(ctx), repo.ProjectID, repo.URL, "sync")
		}
		return Repository{}, scrubGitError(err, secret)
	}

	// From here the work is on this machine and quick. It finishes even if
	// the caller leaves, so a fetched commit is not wasted.
	local, cancelLocal := context.WithTimeoutCause(context.WithoutCancel(ctx), s.timeout, errTimedOut)
	defer cancelLocal()
	if usable {
		if commit, err = s.buildCopy(local, dir, fresh, repo, remote); err != nil {
			return Repository{}, err
		}
	} else if err := os.Mkdir(dir, 0o700); err == nil {
		// An empty folder stands in for the old copy, so the swap, and the
		// start after an interrupted one, work as for any sync.
		defer func() {
			// Only an empty folder goes: the stand-in a failed swap put back.
			_ = os.Remove(dir)
		}()
	} else if !errors.Is(err, fs.ErrExist) {
		return Repository{}, fmt.Errorf("make room for the new copy: %w", err)
	}
	now := s.now().UTC().Truncate(time.Second)
	err = swap(dir, fresh, filepath.Join(work, asideName), func() error {
		res, err := s.db.ExecContext(local, `UPDATE repositories SET commit_hash = ?, synced_at = ?,
			sync_status = ?, sync_error = '', sync_detail = '', sync_failed_at = NULL WHERE id = ?`,
			commit, now.Format(time.RFC3339), SyncOK, id)
		if err != nil {
			return fmt.Errorf("save sync: %w", err)
		}
		return oneRow(res)
	})
	if err != nil {
		return Repository{}, err
	}
	repo.Commit, repo.SyncedAt = commit, now
	repo.SyncStatus, repo.SyncError, repo.SyncDetail, repo.SyncFailedAt = SyncOK, "", "", nil
	if byHand {
		if err := s.clearGitChange(local, repo.ProjectID, repo.URL); err != nil {
			return Repository{}, err
		}
		if err := s.withHostKey(local, &repo); err != nil {
			return Repository{}, err
		}
	}
	return repo, nil
}

// fetch brings repo's branch into its checkout dir, at remote.
func (s *Service) fetch(ctx context.Context, dir string, repo Repository, remote string, extraEnv []string) error {
	gctx, cancel := context.WithTimeoutCause(ctx, s.timeout, errTimedOut)
	defer cancel()
	// The + takes the remote's commit even when its history was rewritten.
	// The url comes from the record, not the checkout's own settings. This
	// adds objects and moves the remote-tracking branch; HEAD, the branch
	// and the files stay as they are.
	_, err := runGitEnv(gctx, dir, dir, extraEnv, "fetch", "--quiet", "--no-tags", "--no-recurse-submodules",
		"--no-auto-maintenance", "--", repo.URL, "+refs/heads/"+repo.Branch+":"+remote)
	var f *failure
	if errors.As(err, &f) {
		return describe(OpSync, f, repo.Branch, s.timeout)
	}
	return err
}
