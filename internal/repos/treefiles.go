package repos

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"

	"mangest/internal/audit"
	"mangest/internal/credentials"
)

// TreeFile is an entry directly inside a folder of a commit, read from
// git's own record of the commit, never from the checkout's folder.
type TreeFile struct {
	// Path is the entry's path from the repository's root, with "/".
	Path string
	// Regular is false for anything but a plain file: a symbolic link, a
	// submodule or a folder. Their contents are not read.
	Regular bool
	Size    int64
	// Content is the file's bytes, or nil when it is not Regular or is
	// larger than the limit ReadFolder was given.
	Content []byte
}

// ErrTooManyFiles means a folder lists more entries than git's answer to
// mangest may hold.
var ErrTooManyFiles = errors.New("repos: the folder has too many files to read")

// ReadFolder lists the entries directly inside dir, a folder path from the
// repository's root with "/", at commit, and reads each plain file of at
// most limit bytes. A folder the commit does not have gives no entries.
// A sync of the repository waits until it is done. Errors: ErrNotFound,
// ErrCheckoutMissing, ErrCommitMissing, ErrTooManyFiles, ErrGitMissing, or
// the context's cause.
func (s *Service) ReadFolder(ctx context.Context, id int64, commit, dir string, limit int64) ([]TreeFile, error) {
	if !fullCommit.MatchString(commit) {
		return nil, fmt.Errorf("repos: read folder: %q is not a full commit hash", commit)
	}
	if dir == "" || path.Clean(dir) != dir || strings.HasPrefix(dir, "/") || strings.HasPrefix(dir, "..") {
		return nil, fmt.Errorf("repos: read folder: %q is not a folder path inside the repository", dir)
	}
	unlock, err := s.locks.lock(ctx, id)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if _, err := s.byID(ctx, id); err != nil {
		return nil, err
	}
	if !s.hasCheckout(id) {
		return nil, ErrCheckoutMissing
	}
	checkout := s.CheckoutDir(id)
	gctx, cancel := context.WithTimeoutCause(ctx, s.timeout, errTimedOut)
	defer cancel()
	git := func(args ...string) (string, error) {
		out, err := runGit(gctx, s.reposDir, checkout, args...)
		var f *failure
		if errors.As(err, &f) {
			return "", fmt.Errorf("repos: read %s at %s of repository %d: %w", dir, commit, id, f)
		}
		return out, err
	}
	if _, err := git("cat-file", "-e", commit+"^{commit}"); err != nil {
		var f *failure
		if errors.As(err, &f) && !f.timedOut {
			return nil, ErrCommitMissing
		}
		return nil, err
	}
	// The trailing "/" lists what is inside the folder, not the folder.
	list, err := git("ls-tree", "-z", "--long", commit, "--", dir+"/")
	if err != nil {
		return nil, err
	}
	if len(list) >= maxOutput {
		return nil, ErrTooManyFiles
	}
	var out []TreeFile
	for _, entry := range strings.Split(strings.TrimSuffix(list, "\x00"), "\x00") {
		if entry == "" {
			continue
		}
		// "<mode> <type> <object> <size>\t<path>", the size "-" for what
		// is not a file.
		meta, name, ok := strings.Cut(entry, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 4 {
			return nil, fmt.Errorf("repos: read %s: git listed %q", dir, entry)
		}
		f := TreeFile{Path: name, Regular: fields[1] == "blob" && (fields[0] == "100644" || fields[0] == "100755")}
		if f.Regular {
			if f.Size, err = strconv.ParseInt(fields[3], 10, 64); err != nil {
				return nil, fmt.Errorf("repos: read %s: size of %s: %w", dir, name, err)
			}
			if f.Size <= limit && f.Size < maxOutput {
				content, err := git("cat-file", "blob", fields[2])
				if err != nil {
					return nil, err
				}
				f.Content = []byte(content)
			}
		}
		out = append(out, f)
	}
	return out, nil
}

// ReadFile reads one plain regular file path at commit of repository id, if
// it exists and is at most limit bytes.
func (s *Service) ReadFile(ctx context.Context, id int64, commit, filePath string, limit int64) (TreeFile, error) {
	if !fullCommit.MatchString(commit) {
		return TreeFile{}, fmt.Errorf("repos: read file: %q is not a full commit hash", commit)
	}
	if filePath == "" || filePath == "." || path.Clean(filePath) != filePath || strings.HasPrefix(filePath, "/") || strings.HasPrefix(filePath, "..") {
		return TreeFile{}, fmt.Errorf("repos: read file: %q is not a path inside the repository", filePath)
	}
	unlock, err := s.locks.lock(ctx, id)
	if err != nil {
		return TreeFile{}, err
	}
	defer unlock()
	if _, err := s.byID(ctx, id); err != nil {
		return TreeFile{}, err
	}
	if !s.hasCheckout(id) {
		return TreeFile{}, ErrCheckoutMissing
	}
	checkout := s.CheckoutDir(id)
	gctx, cancel := context.WithTimeoutCause(ctx, s.timeout, errTimedOut)
	defer cancel()
	git := func(args ...string) (string, error) {
		out, err := runGit(gctx, s.reposDir, checkout, args...)
		var f *failure
		if errors.As(err, &f) {
			return "", fmt.Errorf("repos: read %s at %s of repository %d: %w", filePath, commit, id, f)
		}
		return out, err
	}
	if _, err := git("cat-file", "-e", commit+"^{commit}"); err != nil {
		var f *failure
		if errors.As(err, &f) && !f.timedOut {
			return TreeFile{}, ErrCommitMissing
		}
		return TreeFile{}, err
	}
	list, err := git("ls-tree", "-z", "--long", commit, "--", filePath)
	if err != nil {
		return TreeFile{}, err
	}
	entry := strings.TrimSuffix(list, "\x00")
	if entry == "" {
		return TreeFile{Path: filePath}, nil
	}
	meta, name, ok := strings.Cut(entry, "\t")
	fields := strings.Fields(meta)
	if !ok || len(fields) != 4 || name != filePath {
		return TreeFile{Path: filePath}, nil
	}
	f := TreeFile{Path: name, Regular: fields[1] == "blob" && (fields[0] == "100644" || fields[0] == "100755")}
	if f.Regular {
		if f.Size, err = strconv.ParseInt(fields[3], 10, 64); err != nil {
			return TreeFile{}, fmt.Errorf("repos: read %s: size: %w", filePath, err)
		}
		if f.Size <= limit && f.Size < maxOutput {
			content, err := git("cat-file", "blob", fields[2])
			if err != nil {
				return TreeFile{}, err
			}
			f.Content = []byte(content)
		}
	}
	return f, nil
}

// SetTaskFiles switches task files on or off for repository id of project,
// with the event repository.updated when it changes. It returns the
// repository and whether the switch changed. Errors: ErrNotFound.
func (s *Service) SetTaskFiles(ctx context.Context, project, id int64, on bool) (Repository, bool, error) {
	repo, err := s.Get(ctx, project, id)
	if err != nil {
		return Repository{}, false, err
	}
	if repo.TaskFiles == on {
		return repo, false, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Repository{}, false, fmt.Errorf("repos: set task files: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE repositories SET task_files = ? WHERE project_id = ? AND id = ?`, on, project, id); err != nil {
		return Repository{}, false, fmt.Errorf("repos: set task files: %w", err)
	}
	if err := audit.Record(ctx, tx, audit.Event{ProjectID: project, Action: "repository.updated", SubjectType: "repository",
		SubjectID: id, SubjectName: repo.Name, Changes: audit.Changes{"task_files": {repo.TaskFiles, on}}}); err != nil {
		return Repository{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return Repository{}, false, fmt.Errorf("repos: set task files: %w", err)
	}
	repo.TaskFiles = on
	return repo, true, nil
}

// SetAutoTasks switches auto tasks on or off for repository id of project,
// with the event repository.updated when it changes. It returns the
// repository and whether the switch changed. Errors: ErrNotFound.
func (s *Service) SetAutoTasks(ctx context.Context, project, id int64, on bool) (Repository, bool, error) {
	repo, err := s.Get(ctx, project, id)
	if err != nil {
		return Repository{}, false, err
	}
	if repo.AutoTasks == on {
		return repo, false, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Repository{}, false, fmt.Errorf("repos: set auto tasks: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE repositories SET auto_tasks = ? WHERE project_id = ? AND id = ?`, on, project, id); err != nil {
		return Repository{}, false, fmt.Errorf("repos: set auto tasks: %w", err)
	}
	if err := audit.Record(ctx, tx, audit.Event{ProjectID: project, Action: "repository.updated", SubjectType: "repository",
		SubjectID: id, SubjectName: repo.Name, Changes: audit.Changes{"auto_tasks": {repo.AutoTasks, on}}}); err != nil {
		return Repository{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return Repository{}, false, fmt.Errorf("repos: set auto tasks: %w", err)
	}
	repo.AutoTasks = on
	return repo, true, nil
}

// SetAuthCredential attaches or clears a repository's git credential.
func (s *Service) SetAuthCredential(ctx context.Context, project, id int64, credID *int64) (Repository, bool, error) {
	repo, err := s.Get(ctx, project, id)
	if err != nil {
		return Repository{}, false, err
	}
	var next *int64
	if credID != nil && *credID > 0 {
		if s.creds == nil {
			return Repository{}, false, errors.New("repos: credentials service is not configured")
		}
		if _, err := s.creds.ValidateRef(ctx, project, *credID, credentials.KindGitSSHKey, credentials.KindGitToken); err != nil {
			return Repository{}, false, err
		}
		v := *credID
		next = &v
	}
	if equalInt64Ptr(repo.AuthCredentialID, next) {
		return repo, false, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Repository{}, false, fmt.Errorf("repos: set auth credential: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE repositories SET auth_credential_id = ? WHERE project_id = ? AND id = ?`, nullID(next), project, id); err != nil {
		return Repository{}, false, fmt.Errorf("repos: set auth credential: %w", err)
	}
	if err := audit.Record(ctx, tx, audit.Event{ProjectID: project, Action: "repository.updated", SubjectType: "repository",
		SubjectID: id, SubjectName: repo.Name, Changes: audit.Changes{"auth_credential_id": {int64PtrOrNil(repo.AuthCredentialID), int64PtrOrNil(next)}}}); err != nil {
		return Repository{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return Repository{}, false, fmt.Errorf("repos: set auth credential: %w", err)
	}
	repo.AuthCredentialID = next
	return repo, true, nil
}

func equalInt64Ptr(a, b *int64) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func int64PtrOrNil(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}
