package repos

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"mangest/internal/audit"
	"mangest/internal/credentials"
	"mangest/internal/store"
)

// Connect validates in, clones the repository and records it in project,
// with the event repository.connected. The clone is made in a staging
// folder and moved to repos/<id> in the same transaction that records it,
// so a failure at any step leaves neither a folder nor a record. Errors:
// *FieldError, ErrNameTaken, ErrGitMissing, *GitError, or the context's
// cause.
func (s *Service) Connect(ctx context.Context, project int64, in Input) (Repository, error) {
	repo, ferr := in.Validate()
	if ferr != nil {
		return Repository{}, ferr
	}
	if ferr := s.checkSource(repo.URL); ferr != nil {
		return Repository{}, ferr
	}
	repo.ProjectID = project
	if repo.AuthCredentialID != nil {
		if s.creds == nil {
			return Repository{}, errors.New("repos: credentials service is not configured")
		}
		if _, err := s.creds.ValidateRef(ctx, project, *repo.AuthCredentialID, credentials.KindGitSSHKey, credentials.KindGitToken); err != nil {
			return Repository{}, err
		}
	}
	// Refuse a taken name before spending time on a clone. The insert
	// checks again, for a repository connected meanwhile.
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM repositories WHERE project_id = ? AND name = ?`,
		project, repo.Name).Scan(&n); err != nil {
		return Repository{}, fmt.Errorf("look up repository name: %w", err)
	}
	if n > 0 {
		return Repository{}, ErrNameTaken
	}
	if err := s.checkGitHost(ctx, project, repo.URL, false); err != nil {
		var u *UntrustedHostError
		if errors.As(err, &u) {
			return Repository{}, &GitError{Op: OpConnect, HostKey: u, Message: untrustedMessage(u, "connect the repository again")}
		}
		return Repository{}, err
	}

	staging, err := os.MkdirTemp(s.reposDir, stagingPrefix)
	if err != nil {
		return Repository{}, fmt.Errorf("create a folder for the clone: %w", err)
	}
	defer func() {
		// Still there unless it became repos/<id>.
		_ = removeTree(staging)
	}()

	extraEnv, secret, cleanAuth, err := s.gitAuthEnv(ctx, project, repo.AuthCredentialID)
	if err != nil {
		return Repository{}, err
	}
	defer cleanAuth()

	repo.Branch, repo.Commit, err = s.clone(ctx, OpConnect, repo.URL, repo.Branch, staging, extraEnv)
	if err != nil {
		var ge *GitError
		if errors.As(err, &ge) && hostKeyRefused(ge.Output) {
			s.seeGitHostKey(context.WithoutCancel(ctx), project, repo.URL, "connect")
		}
		return Repository{}, scrubGitError(err, secret)
	}
	now := s.now().UTC().Truncate(time.Second)
	repo.CreatedAt, repo.SyncedAt = now, now
	repo.SyncStatus = SyncOK
	if repo.ID, err = s.record(ctx, repo, staging); err != nil {
		return Repository{}, err
	}
	return repo, s.withHostKey(ctx, &repo)
}

// clone clones url into dest, an empty folder, and returns the branch it
// checked out and its commit. branch "" means the remote's default branch.
// op is OpConnect, or OpSync for a sync that has no checkout to fetch into.
func (s *Service) clone(ctx context.Context, op, url, branch, dest string, extraEnv []string) (gotBranch, commit string, err error) {
	gctx, cancel := context.WithTimeoutCause(ctx, s.timeout, errTimedOut)
	defer cancel()
	fail := func(err error) (string, string, error) {
		var f *failure
		if errors.As(err, &f) {
			return "", "", describe(op, f, branch, s.timeout)
		}
		return "", "", err
	}

	// --no-local reads the source through git's transport even when it is a
	// folder on this machine, instead of copying or hard-linking the files
	// of its .git folder, so nothing of the source is shared with the
	// checkout. One branch, no tags: a sync fetches only that branch.
	args := []string{"clone", "--quiet", "--no-local", "--no-tags", "--single-branch"}
	if branch != "" {
		args = append(args, "--branch", branch)
	}
	args = append(args, "--", url, dest)
	if _, err := runGitEnv(gctx, s.reposDir, "", extraEnv, args...); err != nil {
		return fail(err)
	}

	// Errors from here on are about what was cloned, not about reaching it.
	var f *failure
	failed := func(err error) bool {
		f = nil
		return err != nil && errors.As(err, &f)
	}
	head, err := runGit(gctx, s.reposDir, dest, "symbolic-ref", "HEAD")
	switch {
	case failed(err) && f.timedOut:
		return fail(err)
	case err != nil && f == nil:
		return "", "", err
	}
	output := strings.TrimSpace(head)
	if f != nil {
		output = f.output
	}
	name, onBranch := strings.CutPrefix(strings.TrimSpace(head), "refs/heads/")
	if f != nil || !onBranch || (branch != "" && name != branch) {
		if branch != "" {
			// --branch also takes a tag, and then leaves HEAD on no branch.
			return "", "", &GitError{Op: op, Output: output, Message: noBranch(op, branch)}
		}
		return "", "", &GitError{Op: op, Output: output,
			Message: "The repository's HEAD does not point at a branch, so mangest cannot tell which branch to use. Give the branch in the request."}
	}

	commit, err = runGit(gctx, s.reposDir, dest, "rev-parse", "--verify", "HEAD^{commit}")
	switch {
	case failed(err) && f.timedOut:
		return fail(err)
	case f != nil:
		then := "connect it again"
		if op == OpSync {
			then = "sync again"
		}
		return "", "", &GitError{Op: op, Output: f.output,
			Message: fmt.Sprintf("The repository has no commits on %s yet, so there is nothing to run. Add a commit to it, then %s.", name, then)}
	case err != nil:
		return "", "", err
	}
	return name, strings.TrimSpace(commit), nil
}

// checkSource refuses a repository on this machine that is mangest's data
// folder, is inside it, or holds it. Cloning it would read from, or write
// into, the folders mangest keeps its own copies in, and a later connect
// or delete could change it.
func (s *Service) checkSource(u string) *FieldError {
	for _, p := range localPaths(u) {
		if overlaps(p, s.data, s.dataDir) {
			return fieldError("url", "url is inside mangest's data folder, or holds it. Connect the repository from a folder outside the data folder, so mangest's own copies never mix with it.")
		}
	}
	return nil
}

// creatorID is the account recorded as a repository's connector: the
// acting person, or the first account when mangest acts by itself, as
// slice 1 recorded every repository.
func creatorID(ctx context.Context) int64 {
	if id := audit.ActorOf(ctx).UserID; id != 0 {
		return id
	}
	return store.AdminUserID
}
