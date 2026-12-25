package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"

	"mangest/internal/access"
	"mangest/internal/audit"
	"mangest/internal/credentials"
	"mangest/internal/inventory"
	"mangest/internal/repos"
	"mangest/internal/tags"
	"mangest/internal/tasks"
)

func (s *Server) routeRepos() {
	s.handleBoth("POST", "/repositories", access.Admin, s.connectRepo)
	s.handleBoth("GET", "/repositories", access.Viewer, s.listRepos)
	s.handleBoth("GET", "/repositories/{id}", access.Viewer, s.getRepo)
	s.handleBoth("POST", "/repositories/{id}/sync", access.Operator, s.syncRepo)
	s.handleBoth("GET", "/repositories/{id}/scan", access.Viewer, s.scanRepo)
	s.handleBoth("GET", "/repositories/{id}/inventory", access.Viewer, s.previewInventory)
	s.handleBoth("DELETE", "/repositories/{id}", access.Admin, s.deleteRepo)
	s.handleBoth("PATCH", "/repositories/{id}", access.Admin, s.changeRepo)
	s.handleBoth("POST", "/repositories/{id}/host-key-probe", access.Admin, s.probeGitHostKey)
	s.handleBoth("POST", "/repositories/{id}/trust-host-key", access.Admin, s.trustGitHostKey)
	s.handleBoth("POST", "/repositories/host-key-probe", access.Admin, s.probeGitHostKey)
	s.handleBoth("POST", "/repositories/trust-host-key", access.Admin, s.trustGitHostKey)
}

// gitHostTarget reads which git host a call is about: the repository of
// {id}, when the path has one, or the url of the body (docs/api-slice-7.md,
// "The repository's git host"). fields are the body's other fields.
func (s *Server) gitHostTarget(w http.ResponseWriter, r *http.Request, sc scope, fields ...string) (id int64, url string, body objectFields, err error) {
	if s.repos == nil {
		return 0, "", nil, errNoRepos
	}
	if r.PathValue("id") != "" {
		found, err := s.projectRepo(r, sc)
		if err != nil {
			return 0, "", nil, err
		}
		if len(fields) == 0 {
			return found.ID, "", nil, noBody(w, r)
		}
		id = found.ID
	} else {
		fields = append(fields, "url")
	}
	raw, err := readBody(w, r)
	if err != nil {
		return 0, "", nil, err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = []byte("{}")
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	if body, err = decodeObject(w, r, fields...); err != nil {
		return 0, "", nil, err
	}
	if id == 0 {
		if _, err := body.take("url", &url); err != nil {
			return 0, "", nil, err
		}
	}
	return id, url, body, nil
}

// probeGitHostKey scans the git host's keys; it writes no file, and
// records a changed key when it sees one.
func (s *Server) probeGitHostKey(w http.ResponseWriter, r *http.Request, sc scope) error {
	id, url, _, err := s.gitHostTarget(w, r, sc)
	if err != nil {
		return err
	}
	res, err := s.repos.ProbeGitHostKey(r.Context(), sc.project, id, url)
	if err != nil {
		return gitHostKeyError(err)
	}
	writeJSON(w, http.StatusOK, res)
	return nil
}

// trustGitHostKey needs {"fingerprint"}, as a server's confirm does, and
// {"url"} when the path names no repository.
func (s *Server) trustGitHostKey(w http.ResponseWriter, r *http.Request, sc scope) error {
	id, url, body, err := s.gitHostTarget(w, r, sc, "fingerprint", "expected_fingerprint")
	if err != nil {
		return err
	}
	var fp, old string
	hasNew, err := body.take("fingerprint", &fp)
	if err != nil {
		return err
	}
	hasOld, err := body.take("expected_fingerprint", &old)
	if err != nil {
		return err
	}
	switch {
	case hasNew && hasOld:
		return validationError("fingerprint", "Send fingerprint alone: expected_fingerprint is its old name.")
	case hasOld:
		fp = old
	case !hasNew:
		return validationError("fingerprint", "fingerprint is required. Give the SHA256 fingerprint of the git host's key, as its provider publishes it or ssh-keygen -lf prints it.")
	}
	res, err := s.repos.TrustGitHostKey(r.Context(), sc.project, id, url, fp)
	if err != nil {
		return gitHostKeyError(err)
	}
	writeJSON(w, http.StatusOK, res)
	return nil
}

// gitHostKeyError maps the repos package's errors, then the scanner's,
// which are the servers package's.
func gitHostKeyError(err error) error {
	if mapped := repoError(err, ""); mapped != err {
		return mapped
	}
	return serverError(err, "")
}

type repoChangeBody struct {
	TaskFiles        *bool                 `json:"task_files"`
	AutoTasks        *bool                 `json:"auto_tasks"`
	AuthCredentialID repos.Optional[int64] `json:"auth_credential_id"`
}

type repoChangeResult struct {
	repos.Repository
	TaskChanges tasks.FileChanges `json:"task_changes"`
	// TasksMade is the slugs of the tasks auto_tasks made in this call.
	TasksMade []string `json:"tasks_made"`
}

// changeRepo switches task files on or off (docs/api-slice-3.md, "The
// switch"). On, the files of the checkout as it is are read at once; off,
// the repository's file tasks are archived.
func (s *Server) changeRepo(w http.ResponseWriter, r *http.Request, sc scope) error {
	found, err := s.projectRepo(r, sc)
	if err != nil {
		return err
	}
	var in repoChangeBody
	if err := decodeJSON(w, r, &in); err != nil {
		return err
	}
	if in.TaskFiles == nil && in.AutoTasks == nil && !in.AuthCredentialID.Sent {
		return validationError("task_files", "Send task_files, auto_tasks, or auth_credential_id.")
	}
	if (in.TaskFiles != nil || in.AutoTasks != nil) && s.tasks == nil {
		return errNoTasks
	}
	repo := found
	out := repoChangeResult{TaskChanges: tasks.NoFileChanges(), TasksMade: []string{}}
	if in.AuthCredentialID.Sent {
		var targetID *int64
		if !in.AuthCredentialID.Null && in.AuthCredentialID.Value != 0 {
			if in.AuthCredentialID.Value < 0 {
				return validationError("auth_credential_id", "auth_credential_id must be a positive credential id, or null.")
			}
			v := in.AuthCredentialID.Value
			targetID = &v
		}
		if repo, _, err = s.repos.SetAuthCredential(r.Context(), sc.project, found.ID, targetID); err != nil {
			return repoError(err, "")
		}
	}
	if in.TaskFiles == nil && in.AutoTasks == nil {
		out.Repository = repo
		writeJSON(w, http.StatusOK, out)
		return nil
	}
	changed := false
	reask := s.reaskAfter(r.Context(), sc.project, &changed)
	defer reask()
	unlock := sync.OnceFunc(s.lockRepoTasks(found.ID))
	defer unlock()
	if in.TaskFiles != nil {
		if repo, _, err = s.repos.SetTaskFiles(r.Context(), sc.project, found.ID, *in.TaskFiles); err != nil {
			return repoError(err, "")
		}
	}
	if in.AutoTasks != nil {
		if repo, _, err = s.repos.SetAutoTasks(r.Context(), sc.project, found.ID, *in.AutoTasks); err != nil {
			return repoError(err, "")
		}
	}
	var (
		scan    repos.Scan
		hasScan bool
	)
	if (in.TaskFiles != nil && repo.TaskFiles) || repo.AutoTasks {
		scan, err = s.repos.Scan(r.Context(), repo.ID)
		if err != nil {
			return repoError(err, "")
		}
		hasScan = true
	}
	if in.TaskFiles != nil {
		if out.TaskChanges, err = s.taskFilesWithScan(r.Context(), repo, scan, hasScan); err != nil {
			return err
		}
		changed = fileTasksChanged(out.TaskChanges)
	}
	// Task files go first, so a playbook with a task file gets that task
	// and not a plain one.
	if repo.AutoTasks {
		if out.TasksMade, err = s.autoTasksWithScan(r.Context(), repo, scan); err != nil {
			return err
		}
	}
	unlock()
	reask()
	out.Repository = repo
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) lockRepoTasks(repoID int64) func() {
	s.repoTaskMu.Lock()
	if s.repoTaskLocks == nil {
		s.repoTaskLocks = map[int64]*sync.Mutex{}
	}
	mu := s.repoTaskLocks[repoID]
	if mu == nil {
		mu = &sync.Mutex{}
		s.repoTaskLocks[repoID] = mu
	}
	s.repoTaskMu.Unlock()
	mu.Lock()
	return mu.Unlock
}

// autoTasks makes a plain task for each playbook of repository repo that
// has none, when the repository has auto_tasks on. The tasks are mangest's
// own: no person made them.
func (s *Server) autoTasks(ctx context.Context, repo repos.Repository) ([]string, error) {
	if s.tasks == nil || !repo.AutoTasks {
		return []string{}, nil
	}
	scan, err := s.repos.Scan(ctx, repo.ID)
	if err != nil {
		return nil, repoError(err, "")
	}
	return s.autoTasksWithScan(ctx, repo, scan)
}

func (s *Server) autoTasksWithScan(ctx context.Context, repo repos.Repository, scan repos.Scan) ([]string, error) {
	if s.tasks == nil || !repo.AutoTasks {
		return []string{}, nil
	}
	ctx = audit.WithActor(context.WithoutCancel(ctx), audit.Mangest)
	return s.tasks.AutoTasks(ctx, repo.ProjectID, repo.ID, scan)
}

// taskFiles reads repository repo's task files in its checkout as it is,
// when it has task files on, and makes its file tasks match them; with
// task files off it archives them. The changes are mangest's own.
func (s *Server) taskFiles(ctx context.Context, repo repos.Repository) (tasks.FileChanges, error) {
	return s.taskFilesWithScan(ctx, repo, repos.Scan{}, false)
}

func (s *Server) taskFilesWithScan(ctx context.Context, repo repos.Repository, scan repos.Scan, hasScan bool) (tasks.FileChanges, error) {
	// The person whose call read the files saves the versions they bring
	// (D12); the trail's actor stays mangest.
	reader := audit.ActorOf(ctx).UserID
	ctx = tasks.WithSavedBy(audit.WithActor(context.WithoutCancel(ctx), audit.Mangest), reader)
	if !repo.TaskFiles {
		return s.tasks.ArchiveFileTasks(ctx, repo.ID)
	}
	if !hasScan {
		var err error
		scan, err = s.repos.Scan(ctx, repo.ID)
		if err != nil {
			return tasks.FileChanges{}, repoError(err, "")
		}
	}
	files, err := s.repos.ReadFolder(ctx, repo.ID, scan.Commit, tasks.FilesFolder, tasks.MaxFileSize)
	if errors.Is(err, repos.ErrTooManyFiles) {
		return tasks.FileChanges{}, &apiError{
			status:  http.StatusUnprocessableEntity,
			code:    "validation_error",
			message: fmt.Sprintf("The repository's %s folder has too many files for mangest to read. Keep fewer task files there.", tasks.FilesFolder),
			details: map[string]any{"field": "task_files"},
		}
	}
	if err != nil {
		return tasks.FileChanges{}, repoError(err, "")
	}
	return s.tasks.SyncFiles(ctx, repo.ProjectID, repo.ID, scan.Commit, scan, files)
}

// fileTasksChanged reports whether a read of task files saved a new task
// version, so the schedules waiting on an older one are asked again. The
// caller asks again only after it lets go of the repository's locks:
// asking again captures a revision, which takes them.
func fileTasksChanged(c tasks.FileChanges) bool {
	return len(c.Updated)+len(c.Added) > 0
}

// reaskAfter returns a func that, once the locks are let go, asks again
// for the stale requests of project when *changed is set. It is deferred
// before the locks are, so it runs after them on every return, as the
// read that saved the versions did.
func (s *Server) reaskAfter(ctx context.Context, project int64, changed *bool) func() {
	return func() {
		if *changed {
			*changed = false
			s.reaskStale(ctx, project)
		}
	}
}

var errRepoNotFound = &apiError{
	status:  http.StatusNotFound,
	code:    "repository_not_found",
	message: "There is no repository with that id in this project. List the repositories to find the one you want.",
}

// errNoRepos stands for a Config without a repositories service, which only
// a test of other calls builds.
var errNoRepos = errors.New("api: no repositories service configured")

func (s *Server) connectRepo(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.repos == nil {
		return errNoRepos
	}
	var in repos.Input
	if err := decodeJSON(w, r, &in); err != nil {
		return err
	}
	repo, err := s.repos.Connect(r.Context(), sc.project, in)
	if err != nil {
		return repoError(err, in.Name.Value)
	}
	// Read back, for the switches' defaults, then make the playbooks' tasks.
	if repo, err = s.repos.Get(r.Context(), sc.project, repo.ID); err != nil {
		return repoError(err, "")
	}
	unlock := s.lockRepoTasks(repo.ID)
	_, taskErr := s.autoTasks(r.Context(), repo)
	if taskErr == nil {
		// A repository just connected has no followed file and no task
		// read from a file yet, so its first clone is a complete sync
		// (docs/api-execution.md, 4.1).
		taskErr = s.markInputsComplete(r.Context(), repo.ID, repo.Commit)
	}
	unlock()
	if taskErr != nil {
		return taskErr
	}
	writeJSON(w, http.StatusCreated, repo)
	return nil
}

type repoList struct {
	Repositories []repos.Repository `json:"repositories"`
}

func (s *Server) listRepos(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.repos == nil {
		return errNoRepos
	}
	tagged, narrow, err := s.tagFilter(r.Context(), r, sc, tags.KindRepository)
	if err != nil {
		return err
	}
	list, err := s.repos.List(r.Context(), sc.project)
	if err != nil {
		return err
	}
	if narrow {
		list = keepRepos(list, tagged)
	}
	writeJSON(w, http.StatusOK, repoList{Repositories: list})
	return nil
}

// projectRepo reads {id} and returns that repository when it belongs to
// the call's project. A repository never moves to another project, so a
// later call by id alone works on the one checked here.
func (s *Server) projectRepo(r *http.Request, sc scope) (repos.Repository, error) {
	if s.repos == nil {
		return repos.Repository{}, errNoRepos
	}
	id, err := pathID(r, errRepoNotFound)
	if err != nil {
		return repos.Repository{}, err
	}
	repo, err := s.repos.Get(r.Context(), sc.project, id)
	if err != nil {
		return repos.Repository{}, repoError(err, "")
	}
	return repo, nil
}

func (s *Server) getRepo(w http.ResponseWriter, r *http.Request, sc scope) error {
	repo, err := s.projectRepo(r, sc)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, repo)
	return nil
}

// syncRepo takes no body, or {}.
func (s *Server) syncRepo(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.repos == nil {
		return errNoRepos
	}
	id, err := pathID(r, errRepoNotFound)
	if err != nil {
		return err
	}
	if err := noBody(w, r); err != nil {
		return err
	}
	if _, err := s.repos.Get(r.Context(), sc.project, id); err != nil {
		return repoError(err, "")
	}
	// The followed files' lock, then the task files' lock, are
	// held across the sync and every read that follows it, in the order of
	// docs/api-execution.md, 4.1, so a request that takes them in turn sees
	// either all of this sync or none of it. Schedules a changed task file
	// made stale are asked again only once both are let go:
	// asking again captures a revision, which takes them.
	changed := false
	reask := s.reaskAfter(r.Context(), sc.project, &changed)
	defer reask()
	unlockFiles, unlockTasks := func() {}, func() {}
	if s.inventory != nil {
		held, err := s.inventory.HoldFiles(r.Context(), id)
		if err != nil {
			return err
		}
		unlockFiles = sync.OnceFunc(held)
		defer unlockFiles()
	}
	if s.tasks != nil {
		unlockTasks = sync.OnceFunc(s.lockRepoTasks(id))
		defer unlockTasks()
	}
	repo, err := s.repos.Sync(r.Context(), id)
	if err != nil {
		return repoError(err, "")
	}
	if s.afterRepoSync != nil {
		s.afterRepoSync()
	}
	out := syncResult{Repository: repo, InventoryChanges: []inventory.Changes{}, TaskChanges: tasks.NoFileChanges(), TasksMade: []string{}}
	if s.inventory != nil {
		// A host the sync drops from a followed file of a guarded
		// environment sends approval.server_left (D10).
		done, err := s.watchApproval(r.Context(), sc.project)
		if err != nil {
			return err
		}
		if out.InventoryChanges, err = s.inventory.AfterSyncHeld(r.Context(), id, s.repos); err != nil {
			return inventoryError(err)
		}
		done()
	}
	inputs := repo.Commit
	if s.tasks != nil {
		// Re-read the repository under the lock so task_files/auto_tasks
		// match the latest PATCH instead of stale pre-lock state.
		latest, err := s.repos.Get(r.Context(), sc.project, id)
		if err != nil {
			return repoError(err, "")
		}
		repo.TaskFiles, repo.AutoTasks = latest.TaskFiles, latest.AutoTasks
		out.Repository = repo
		scan, err := s.repos.Scan(r.Context(), id)
		if err != nil {
			return repoError(err, "")
		}
		if err := s.afterTaskSync(r.Context(), id, scan); err != nil {
			return err
		}
		if repo.TaskFiles {
			if out.TaskChanges, err = s.taskFilesWithScan(r.Context(), repo, scan, true); err != nil {
				return err
			}
			changed = fileTasksChanged(out.TaskChanges)
		}
		if out.TasksMade, err = s.autoTasksWithScan(r.Context(), repo, scan); err != nil {
			return err
		}
		if scan.Commit != repo.Commit {
			inputs = ""
		}
	}
	// Every follow-up read ran at the synced commit: the sync is complete.
	if err := s.markInputsComplete(r.Context(), id, inputs); err != nil {
		return err
	}
	unlockTasks()
	unlockFiles()
	reask()
	writeJSON(w, http.StatusOK, out)
	return nil
}

// markInputsComplete records commit as repository id's last complete
// sync, if it is still the commit mangest has (docs/api-execution.md,
// 4.1). "" records nothing.
func (s *Server) markInputsComplete(ctx context.Context, id int64, commit string) error {
	if commit == "" {
		return nil
	}
	return s.repos.MarkInputsComplete(context.WithoutCancel(ctx), id, commit)
}

// scanRepo scans the checkout as it is; it never syncs.
func (s *Server) scanRepo(w http.ResponseWriter, r *http.Request, sc scope) error {
	found, err := s.projectRepo(r, sc)
	if err != nil {
		return err
	}
	scan, err := s.repos.Scan(r.Context(), found.ID)
	if err != nil {
		return repoError(err, "")
	}
	writeJSON(w, http.StatusOK, scan)
	return nil
}

func (s *Server) deleteRepo(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.repos == nil {
		return errNoRepos
	}
	id, err := pathID(r, errRepoNotFound)
	if err != nil {
		return err
	}
	done, err := s.watchApproval(r.Context(), sc.project)
	if err != nil {
		return err
	}
	if err := s.repos.Delete(r.Context(), sc.project, id); err != nil {
		var left *repos.LeftoverError
		if !errors.As(err, &left) {
			return repoError(err, "")
		}
		// The repository is deleted; the next start removes the copy.
		s.log.Warn("repository deleted, its old checkout stays until the next start", "repository", id, "error", err)
	}
	if s.revisions != nil {
		if err := s.revisions.ReleaseRepository(context.WithoutCancel(r.Context()), id); err != nil {
			s.log.Warn("the approved copies of a deleted repository stay until the next start", "repository", id, "error", err)
		}
	}
	done()
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// repoError turns the repos package's errors into the contract's. Anything
// else passes through to be answered as internal_error.
func repoError(err error, name string) error {
	var (
		fe   *repos.FieldError
		ge   *repos.GitError
		busy *repos.BusyError
	)
	switch {
	case errors.As(err, &fe):
		return validationError(fe.Field, fe.Message)
	case errors.As(err, &ge) && ge.HostKey != nil:
		var repo any
		if ge.HostKey.Repository != nil {
			repo = ge.HostKey.Repository
		}
		code := "host_key_untrusted"
		if ge.HostKey.Changed {
			code = "host_key_changed"
		}
		return &apiError{
			status:  http.StatusConflict,
			code:    code,
			message: ge.Message,
			details: map[string]any{
				"servers":    []any{},
				"git_host":   map[string]any{"host": ge.HostKey.Host, "port": ge.HostKey.Port},
				"repository": repo,
			},
		}
	case errors.As(err, &busy):
		return &apiError{
			status:  http.StatusConflict,
			code:    "repository_busy",
			message: fmt.Sprintf("Run %d of this repository is running, so it cannot be deleted now. Wait for the run to finish or cancel it, then delete the repository.", busy.RunID),
		}
	case errors.As(err, &ge):
		code := "clone_failed"
		if ge.Op == repos.OpSync {
			code = "sync_failed"
		}
		return &apiError{
			status:  http.StatusBadGateway,
			code:    code,
			message: ge.Message,
			details: map[string]any{"output": ge.Output},
		}
	case errors.Is(err, repos.ErrNameTaken):
		return &apiError{
			status:  http.StatusConflict,
			code:    "name_taken",
			message: fmt.Sprintf("A repository named %s already exists. Choose another name, or delete the other repository first.", name),
		}
	case errors.Is(err, repos.ErrNotFound):
		return errRepoNotFound
	case errors.Is(err, repos.ErrInUse):
		return repoInUse
	case errors.Is(err, repos.ErrCheckoutMissing):
		// The contract has no code for this; it is mangest's own state
		// gone wrong, so it is internal_error with advice that fixes it.
		return &apiError{
			status:  http.StatusInternalServerError,
			code:    "internal_error",
			message: "mangest's copy of this repository is missing from its data folder, as after a restored backup. Sync the repository to fetch it again.",
		}
	case errors.Is(err, repos.ErrGitMissing):
		return &apiError{
			status:  http.StatusServiceUnavailable,
			code:    "tool_missing",
			message: "git is not installed, or not on mangest's PATH, so mangest cannot reach the repository. Install git, then try again.",
			details: map[string]any{"tool": "git"},
		}
	case errors.Is(err, credentials.ErrNotFound):
		return validationError("auth_credential_id", "There is no credential with that id in this project.")
	default:
		var mismatch *credentials.KindMismatchError
		if errors.As(err, &mismatch) {
			return credentialError(err)
		}
	}
	return err
}
