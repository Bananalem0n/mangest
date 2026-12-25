package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"mangest/internal/access"
	"mangest/internal/ansible"
	"mangest/internal/iam"
	"mangest/internal/inventory"
	"mangest/internal/repos"
	"mangest/internal/runs"
	"mangest/internal/servers"
)

func (s *Server) routeRuns() {
	s.handleBoth("POST", "/runs", access.Operator, s.startRun)
	s.handleBoth("GET", "/runs", access.Viewer, s.listRuns)
	s.handleBoth("GET", "/runs/{id}", access.Viewer, s.getRun)
	// Anyone with a role may cancel a run they started; cancelRun asks for
	// operator for anyone else's (docs/api-slice-3.md, "Cancel").
	s.handleBoth("POST", "/runs/{id}/cancel", access.Viewer, s.cancelRun)
	s.handleBoth("GET", "/runs/{id}/output", access.Viewer, s.runOutput)
	s.handleBoth("GET", "/runs/{id}/artifacts", access.Viewer, s.listArtifacts)
	s.handleBoth("GET", "/runs/{id}/evidence", access.Viewer, s.runEvidence)
	// Downloads are answered in ServeHTTP, before ServeMux: see
	// artifactRequest. This pattern only makes ServeMux report the route.
	s.handleBoth("GET", "/runs/{id}/artifacts/{path...}", access.Viewer, func(w http.ResponseWriter, r *http.Request, sc scope) error {
		return s.downloadArtifact(w, r, sc, r.PathValue("id"), r.PathValue("path"))
	})
}

var errRunNotFound = &apiError{
	status:  http.StatusNotFound,
	code:    "run_not_found",
	message: "There is no run with that id in this project. List the runs to find the one you want.",
}

var errRunNotRunning = &apiError{
	status:  http.StatusConflict,
	code:    "run_not_running",
	message: "This run has already ended, so there is nothing to cancel. Get the run to see how it ended.",
}

// errNoRuns stands for a Config without a runs service, which only a test
// of other calls builds.
var errNoRuns = errors.New("api: no runs service configured")

// startRun follows docs/api-slice-2.md, "Start a run": validate the body,
// sync the repository and read its followed files again, check the
// playbook against a scan, check the servers, ask for the confirmation a
// protected environment needs, check the servers are free, then record the
// run and start Ansible.
func (s *Server) startRun(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.runs == nil || s.repos == nil || s.servers == nil {
		return errNoRuns
	}
	ctx := r.Context()
	var in runs.Input
	if err := decodeJSON(w, r, &in); err != nil {
		return err
	}
	v, err := in.Validate()
	if err != nil {
		return runError(err)
	}
	// The repository the id names, as part of the body's validation. One
	// of another project is not found.
	if _, err := s.repos.Get(ctx, sc.project, v.RepositoryID); err != nil {
		return repoError(err, "")
	}
	if err := s.checkProtectedAccessFor(ctx, sc, 0, v.ServerIDs, true); err != nil {
		return err
	}
	return s.runPlaybook(w, r, sc, v, nil)
}

// taskRun is the task a run is started from.
type taskRun struct {
	id, version    int64
	name           string
	changesServers bool
	secretFields   map[string]int64
	// pinned: the run was approved for version, and starts only if the
	// task is still that version once the repository is pinned.
	pinned bool
}

// runPlaybook starts a validated run from docs/api-slice-2.md's "Start a
// run" step 2 on. task is nil for the custom run of a playbook.
func (s *Server) runPlaybook(w http.ResponseWriter, r *http.Request, sc scope, v runs.Valid, task *taskRun) error {
	run, err := s.launchPlaybook(r.Context(), sc, v, task)
	if err != nil {
		return err
	}
	w.Header().Set("Location", sc.base+"/runs/"+strconv.FormatInt(run.ID, 10))
	writeJSON(w, http.StatusAccepted, run)
	return nil
}

func (s *Server) launchPlaybook(ctx context.Context, sc scope, v runs.Valid, task *taskRun) (runs.Run, error) {
	// Before the copy and the sync below; the guard is in runs.
	if err := s.projectStopped(ctx, sc.project); err != nil {
		return runs.Run{}, err
	}
	// Servers from a followed file of another repository of the project
	// are run with a copy of that repository, made now, before this run
	// holds any lock: a run that pinned its repository and then waited for
	// another's could wait for a run doing the opposite.
	other, err := s.otherInventory(ctx, sc.project, v.ServerIDs, v.RepositoryID)
	if err != nil {
		return runs.Run{}, err
	}
	if other != nil {
		defer func() {
			if err := s.runs.DropCopy(other.copy); err != nil {
				s.log.Warn("a copy of the inventory's repository was left", "path", other.copy, "error", err)
			}
		}()
	}

	// The followed files are read under their own lock, taken before the
	// repository's, as every reader of them does (inventory.HoldFiles).
	if s.inventory != nil {
		unlock, err := s.inventory.HoldFiles(ctx, v.RepositoryID)
		if err != nil {
			return runs.Run{}, err
		}
		defer unlock()
	}
	// The repository stays pinned from the sync until Ansible has its copy
	// of the files: a sync or a delete started meanwhile waits, so the
	// commit synced here is the one read, scanned, checked and run. The
	// deferred Release covers the early returns; Release may be called
	// twice.
	pin, err := s.repos.Pin(ctx, v.RepositoryID)
	if err != nil {
		return runs.Run{}, repoError(err, "")
	}
	defer pin.Release()
	usedLast := false
	if _, err := pin.Sync(ctx); err != nil {
		var ge *repos.GitError
		if !errors.As(err, &ge) || ge.Op != repos.OpSync || !v.UseLastCommit || ge.NoCopy {
			mapped := repoError(err, "")
			var ae *apiError
			if errors.As(mapped, &ae) && ae.code == "sync_failed" && !ge.NoCopy {
				copied := *ae
				copied.message += " To run the last commit mangest has instead, start the run again with use_last_commit set to true."
				return runs.Run{}, &copied
			}
			return runs.Run{}, mapped
		}
		usedLast = true
	}
	// After a good sync the followed files are read again, at the commit
	// just synced, so the servers below are as that commit lists them.
	// The last commit mangest has was read when it was synced.
	if !usedLast && s.inventory != nil {
		// A host this read drops from a followed file of a guarded
		// environment sends approval.server_left, as a person's sync does
		// (D10).
		done, err := s.watchApproval(ctx, sc.project)
		if err != nil {
			return runs.Run{}, err
		}
		if _, err := s.inventory.AfterSyncHeld(ctx, v.RepositoryID, pinSource{pin, v.RepositoryID}); err != nil {
			return runs.Run{}, inventoryError(err)
		}
		done()
	}
	if s.afterSync != nil {
		s.afterSync()
	}
	if task != nil && task.pinned {
		if cur, err := s.taskVersionNow(ctx, sc.project, task.id); err != nil {
			return runs.Run{}, err
		} else if cur != task.version {
			return runs.Run{}, taskChangedSinceRequest(cur)
		}
	}
	// The scan's commit is the record's, which is what the checkout holds:
	// the one just synced, or the last one mangest has.
	scanned, err := pin.Scan(ctx)
	if err != nil {
		return runs.Run{}, repoError(err, "")
	}
	if !usedLast {
		if err := s.afterTaskSync(ctx, v.RepositoryID, scanned); err != nil {
			return runs.Run{}, err
		}
	}
	i := slices.IndexFunc(scanned.Playbooks, func(p repos.Playbook) bool { return p.Path == v.Playbook })
	if i < 0 {
		return runs.Run{}, &apiError{
			status: http.StatusUnprocessableEntity,
			code:   "playbook_not_found",
			message: fmt.Sprintf("%q is not a playbook in the repository's scan at commit %.12s. Scan the repository to see its playbooks, then choose one of them.",
				v.Playbook, scanned.Commit),
		}
	}
	if task == nil {
		kept, err := s.access.KeptForGroups(ctx, sc.person, sc.role, sc.project, v.RepositoryID, v.Playbook)
		if err != nil {
			return runs.Run{}, err
		}
		if kept {
			return runs.Run{}, &apiError{
				status:  http.StatusForbidden,
				code:    "kept_for_groups",
				message: "Every task on this playbook is kept for groups you are not in, so you cannot run the playbook by itself either. Ask an admin of the project to hand you one of its tasks.",
			}
		}
	}
	var hosts []string
	for _, play := range scanned.Playbooks[i].Plays {
		if play.Hosts != "" && !slices.Contains(hosts, play.Hosts) {
			hosts = append(hosts, play.Hosts)
		}
	}
	chosen, file, err := s.chosenServers(ctx, sc.project, v.ServerIDs, v.RepositoryID, other)
	if err != nil {
		return runs.Run{}, err
	}
	if !v.DryRun && !v.ConfirmProtected && (task == nil || task.changesServers) {
		if names := protectedEnvironments(chosen); len(names) > 0 {
			return runs.Run{}, &apiError{
				status: http.StatusUnprocessableEntity,
				code:   "confirmation_needed",
				message: fmt.Sprintf("This run would change servers in the protected environment %s. Check the servers, then start the run again with confirm_protected set to true.",
					strings.Join(names, ", ")),
				details: map[string]any{"environments": names},
			}
		}
	}
	// A custom run has no task version for an approval to pin, so it is
	// refused outright, a dry run too (docs/api-slice-7.md, D1, D11).
	if task == nil && s.approvals != nil {
		names, err := s.approvals.RequiredEnvironments(ctx, sc.project, v.ServerIDs)
		if err != nil {
			return runs.Run{}, err
		}
		if len(names) > 0 {
			return runs.Run{}, customRunApprovalError(names, v.DryRun)
		}
	}

	req := runs.Request{
		ProjectID:        sc.project,
		RepositoryID:     v.RepositoryID,
		Playbook:         v.Playbook,
		PlaybookHosts:    hosts,
		Servers:          chosen,
		Arguments:        v.Arguments,
		DryRun:           v.DryRun,
		ShowDiff:         v.ShowDiff,
		Tags:             v.Tags,
		SkipTags:         v.SkipTags,
		TimeoutSeconds:   v.TimeoutSeconds,
		Commit:           scanned.Commit,
		UsedLastCommit:   usedLast,
		StartedBy:        sc.person.DisplayName,
		StartedByUserID:  sc.person.ID,
		ConfirmProtected: v.ConfirmProtected,
		File:             file,
		Source:           pin,
	}
	prov := s.provenanceFor(ctx, sc)
	req.Provenance = &prov
	if task != nil {
		req.TaskID, req.TaskName, req.TaskVersion, req.SecretFields = task.id, task.name, int(task.version), task.secretFields
	}
	run, err := s.runs.Start(ctx, req)
	// Ansible has its copy of the files once Start returns. The answer
	// below can wait on a slow client, and the repository must not wait
	// with it: a delete has to see the run and answer repository_busy.
	pin.Release()
	if err != nil {
		return runs.Run{}, s.startError(run, err)
	}
	return run, nil
}

// pinSource reads the followed files of the repository a run's start
// pinned, through its pin, which reading through the repository service
// would wait for.
type pinSource struct {
	pin *repos.Pin
	id  int64
}

func (p pinSource) Scan(ctx context.Context, id int64) (repos.Scan, error) {
	if id != p.id {
		return repos.Scan{}, fmt.Errorf("api: repository %d read through the pin of %d", id, p.id)
	}
	return p.pin.Scan(ctx)
}

func (p pinSource) Export(ctx context.Context, id int64, commit, dest string) error {
	return p.pin.Export(ctx, id, commit, dest)
}

// chosenServers checks the chosen servers, in the order of
// docs/api-slice-2.md, "Start a run", step 4, and returns them with the
// followed file they come from, or nil when they were all added by hand.
// repository is the run's.
func (s *Server) chosenServers(ctx context.Context, project int64, ids []int64, repository int64, other *inventoryCopy) ([]servers.Server, *runs.File, error) {
	chosen := make([]servers.Server, len(ids))
	for i, id := range ids {
		srv, err := s.servers.Get(ctx, project, id)
		if errors.Is(err, servers.ErrNotFound) {
			return nil, nil, serverNotFound(id)
		}
		if err != nil {
			return nil, nil, err
		}
		chosen[i] = srv
	}
	gone := []map[string]any{}
	for _, srv := range chosen {
		if !srv.InInventory {
			gone = append(gone, map[string]any{"id": srv.ID, "name": srv.Name})
		}
	}
	if len(gone) > 0 {
		return nil, nil, &apiError{
			status:  http.StatusUnprocessableEntity,
			code:    "server_not_in_inventory",
			message: "A chosen server is no longer in its inventory file, so it cannot be run on. Choose servers the file still lists, or add the server back to the file and sync.",
			details: map[string]any{"servers": gone},
		}
	}
	first := chosen[0].InventorySourceID
	for _, srv := range chosen[1:] {
		id := srv.InventorySourceID
		if (id == nil) != (first == nil) || (id != nil && *id != *first) {
			return nil, nil, &apiError{
				status:  http.StatusUnprocessableEntity,
				code:    "mixed_servers",
				message: "The chosen servers do not all come from one inventory file, or all from being added by hand. Choose servers of one kind, and start one run for each.",
			}
		}
	}
	if first == nil {
		return chosen, nil, nil
	}
	if s.inventory == nil {
		return nil, nil, errNoRuns
	}
	f, err := s.inventory.Get(ctx, project, *first)
	if err != nil {
		// The servers were read a moment ago with this file: one unfollowed
		// since took its servers with it.
		if errors.Is(err, inventory.ErrSourceNotFound) {
			return nil, nil, serverNotFound(chosen[0].ID)
		}
		return nil, nil, err
	}
	file := &runs.File{
		Path:               f.Path,
		User:               f.SSHUser,
		KeyFile:            f.SSHKeyPath,
		SSHCredentialID:    f.SSHCredentialID,
		BecomeCredentialID: f.BecomeCredentialID,
	}
	if f.RepositoryID != repository {
		// docs/api-slice-3.md, "Inventory from another repository": any
		// repository of the project, at the commit its servers were read
		// at, copied before the run's own repository was pinned.
		if other == nil || other.source != f.ID || other.commit != f.ReadCommit {
			return nil, nil, &apiError{
				status:  http.StatusConflict,
				code:    "repository_busy",
				message: fmt.Sprintf("%s was read again while the run was starting. Start the run again.", f.Path),
			}
		}
		file.RepositoryID, file.Commit, file.Copy = f.RepositoryID, f.ReadCommit, other.copy
	}
	return chosen, file, nil
}

// inventoryCopy is a copy of another repository whose followed file a
// run's servers come from.
type inventoryCopy struct {
	source int64
	commit string
	copy   string
}

// otherInventory copies the repository of the followed file the first
// chosen server comes from, when that is not the run's repository. It
// returns nil when there is nothing to copy, and leaves every refusal to
// the checks of chosenServers.
func (s *Server) otherInventory(ctx context.Context, project int64, ids []int64, repository int64) (*inventoryCopy, error) {
	if s.inventory == nil || len(ids) == 0 {
		return nil, nil
	}
	srv, err := s.servers.Get(ctx, project, ids[0])
	if err != nil || srv.InventorySourceID == nil {
		return nil, nil
	}
	f, err := s.inventory.Get(ctx, project, *srv.InventorySourceID)
	if err != nil || f.RepositoryID == repository || f.ReadCommit == "" {
		return nil, nil
	}
	dir, err := s.runs.CopyRepository(ctx, f.RepositoryID, f.ReadCommit)
	if errors.Is(err, repos.ErrCheckoutMissing) {
		// Not the run's own repository, which its start syncs by itself.
		return nil, &apiError{
			status: http.StatusInternalServerError,
			code:   "internal_error",
			message: fmt.Sprintf("mangest's copy of the repository that holds the inventory file %s is missing from its data folder. Sync that repository, then start the run again.",
				f.Path),
		}
	}
	if err != nil {
		return nil, repoError(err, "")
	}
	return &inventoryCopy{source: f.ID, commit: f.ReadCommit, copy: dir}, nil
}

// protectedEnvironments are the names of the chosen servers' protected
// environments, each once, in the order of the servers.
func protectedEnvironments(chosen []servers.Server) []string {
	var names []string
	for _, srv := range chosen {
		if srv.Environment.Protected && !slices.Contains(names, srv.Environment.Name) {
			names = append(names, srv.Environment.Name)
		}
	}
	return names
}

var errEnvironmentForbidden = &apiError{
	status:  http.StatusForbidden,
	code:    "environment_forbidden",
	message: "You do not have permission to run against a protected environment in this project. Ask an admin to grant protected environment access.",
}

// checkProtectedAccess enforces may_run_protected before a run syncs or
// touches a server in a protected environment.
func (s *Server) checkProtectedAccess(ctx context.Context, sc scope, serverIDs []int64) error {
	return s.checkProtectedAccessFor(ctx, sc, 0, serverIDs, false)
}

func (s *Server) checkTaskProtectedAccess(ctx context.Context, sc scope, taskID int64, serverIDs []int64) error {
	return s.checkProtectedAccessFor(ctx, sc, taskID, serverIDs, true)
}

func (s *Server) checkProtectedAccessFor(ctx context.Context, sc scope, taskID int64, serverIDs []int64, execution bool) error {
	if s.servers == nil {
		return nil
	}
	targets := make([]iam.Target, 0, len(serverIDs))
	needsProtected := false
	for _, id := range serverIDs {
		srv, err := s.servers.Get(ctx, sc.project, id)
		if errors.Is(err, servers.ErrNotFound) {
			return serverNotFound(id)
		}
		if err != nil {
			return err
		}
		targets = append(targets, iam.Target{ID: srv.ID, EnvironmentID: srv.Environment.ID})
		if srv.Environment.Protected {
			needsProtected = true
		}
	}
	if execution {
		if err := s.access.CheckExecution(ctx, sc.project, sc.person.ID, taskID, targets); err != nil {
			return runError(err)
		}
	}
	if !needsProtected {
		return nil
	}
	var (
		allowed bool
		err     error
	)
	if taskID > 0 {
		allowed, err = s.access.MayRunTaskProtected(ctx, sc.person, sc.role, sc.project, taskID)
	} else {
		allowed, err = s.access.MayRunProtected(ctx, sc.person, sc.role, sc.project)
	}
	if err != nil {
		return err
	}
	if !allowed {
		return errEnvironmentForbidden
	}
	return nil
}

// startError answers a start that failed. A run that was recorded but
// whose Ansible did not start stays in the history, ended as failed, and
// its servers are free again. The answer is still an error, because
// docs/api.md answers 202 only once Ansible has started; details.run_id
// names the failed run so that its record can be found.
func (s *Server) startError(run runs.Run, err error) error {
	if run.ID == 0 {
		return runError(err)
	}
	s.log.Error("run could not start", "run", run.ID, "error", err)
	var ae *apiError
	if !errors.As(runError(err), &ae) {
		// run.Message says, in plain words, that nothing ran and what to
		// check; err itself is for the log.
		ae = &apiError{status: http.StatusInternalServerError, code: "internal_error", message: run.Message}
	}
	answer := *ae
	answer.details = map[string]any{"run_id": run.ID}
	for k, v := range ae.details {
		answer.details[k] = v
	}
	return &answer
}

func serverNotFound(id int64) *apiError {
	return &apiError{
		status:  http.StatusNotFound,
		code:    "server_not_found",
		message: fmt.Sprintf("There is no server with id %d. List the servers to find the ones you want.", id),
	}
}

// runError turns the runs package's errors into the contract's. Anything
// else passes through to be answered as internal_error.
func runError(err error) error {
	var (
		fe        *runs.FieldError
		reserved  *runs.ReservedError
		busy      *runs.BusyError
		untrusted *servers.UntrustedError
		stopped   *runs.StoppedError
	)
	switch {
	case errors.As(err, &stopped):
		// A run the last guard refused is recorded, cancelled; its message
		// says so.
		message := "This project's emergency stop is on, so nothing was started. Ask an admin of the project to release it once it is safe."
		if stopped.Recorded {
			message = runs.StoppedAtGuardMessage
		}
		return &apiError{
			status:  http.StatusConflict,
			code:    "project_stopped",
			message: message,
			details: map[string]any{"engaged_at": stopped.EngagedAt, "engaged_by_name": stopped.EngagedByName},
		}
	case errors.Is(err, iam.ErrDenied):
		return &apiError{status: 403, code: "policy_denied", message: "Project execution policy denied this run. Contact a project administrator."}
	case errors.As(err, &untrusted):
		return untrustedError(untrusted, runs.UntrustedMessage(untrusted))
	case errors.As(err, &fe):
		return validationError(fe.Field, fe.Message)
	case errors.As(err, &reserved):
		return &apiError{
			status:  http.StatusUnprocessableEntity,
			code:    "reserved_argument",
			message: reserved.Message(),
			details: map[string]any{"names": reserved.Names},
		}
	case errors.As(err, &busy):
		list := make([]map[string]any, len(busy.Servers))
		for i, b := range busy.Servers {
			list[i] = map[string]any{"id": b.ID, "name": b.Name, "run_id": b.RunID}
		}
		return &apiError{
			status:  http.StatusConflict,
			code:    "server_busy",
			message: busy.Message(),
			details: map[string]any{"servers": list},
		}
	case errors.Is(err, runs.ErrRepositoryDeleted):
		return errRepoNotFound
	case errors.Is(err, runs.ErrServerDeleted):
		return &apiError{
			status:  http.StatusNotFound,
			code:    "server_not_found",
			message: "A chosen server was deleted while the run was starting. List the servers, then start the run again.",
		}
	case errors.Is(err, ansible.ErrPlaybookNotInstalled):
		return &apiError{
			status:  http.StatusServiceUnavailable,
			code:    "tool_missing",
			message: "Ansible is not installed, or not on mangest's PATH, so mangest cannot run the playbook. Install Ansible, then try again.",
			details: map[string]any{"tool": "ansible"},
		}
	case errors.Is(err, runs.ErrNotFound):
		return errRunNotFound
	case errors.Is(err, runs.ErrNotRunning):
		return errRunNotRunning
	}
	return err
}

type runList struct {
	Runs []runView `json:"runs"`
}

// runView is a run as the list and the single run answer it: with
// may_see_results for the caller, so a page hides what it may not open
// (docs/api-workspace.md, "Run results").
type runView struct {
	runs.Run
	MaySeeResults bool `json:"may_see_results"`
}

// errResultsForbidden is the refusal of a run's results to a viewer: the
// project's usual forbidden answer, saying what they may still see.
var errResultsForbidden = &apiError{
	status:  http.StatusForbidden,
	code:    "forbidden",
	message: "You can see this run's status, but not its output or files. Ask a project admin for the operator role, or to hand you the run's task.",
	details: map[string]any{"needs": access.Operator.String()},
}

// maySeeResults is access.MaySeeRunResults for the caller and run.
func (s *Server) maySeeResults(ctx context.Context, sc scope, run runs.Run) (bool, error) {
	return s.access.MaySeeRunResults(ctx, sc.person, sc.role, run.ProjectID, run.StartedByUserID, run.TaskID)
}

// resultsOf returns nil when run id is in the call's project and the
// caller may see what it produced: errRunNotFound first, as for any run
// call, then errResultsForbidden.
func (s *Server) resultsOf(r *http.Request, sc scope, id int64) error {
	run, err := s.runs.Get(r.Context(), id)
	if err != nil {
		return runError(err)
	}
	if run.ProjectID != sc.project {
		return errRunNotFound
	}
	ok, err := s.maySeeResults(r.Context(), sc, run)
	if err != nil {
		return err
	}
	if !ok {
		return errResultsForbidden
	}
	return nil
}

func (s *Server) listRuns(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.runs == nil {
		return errNoRuns
	}
	q := r.URL.Query()
	f := runs.Filter{ProjectID: sc.project}
	for _, p := range []struct {
		name string
		into *int64
	}{{"repository_id", &f.RepositoryID}, {"server_id", &f.ServerID}, {"started_by_user_id", &f.StartedByUserID}, {"task_id", &f.TaskID}} {
		if !q.Has(p.name) {
			continue
		}
		id, err := strconv.ParseInt(q.Get(p.name), 10, 64)
		if err != nil || id < 1 {
			return validationError(p.name, fmt.Sprintf("%s must be an id, a whole number above 0.", p.name))
		}
		*p.into = id
	}
	if q.Has("status") {
		f.Status = q.Get("status")
		if !slices.Contains(runs.Statuses, f.Status) {
			return validationError("status", "status must be one of "+strings.Join(runs.Statuses, ", ")+".")
		}
	}
	if q.Has("limit") {
		n, err := strconv.Atoi(q.Get("limit"))
		if err != nil || n < 1 || n > runs.MaxListLimit {
			return validationError("limit", fmt.Sprintf("limit must be a whole number from 1 to %d.", runs.MaxListLimit))
		}
		f.Limit = n
	}
	if q.Has("since") {
		t, err := time.Parse(time.RFC3339, q.Get("since"))
		if err != nil {
			return validationError("since", "since must be an RFC 3339 timestamp, such as 2026-12-08T00:00:00Z.")
		}
		f.Since = t
	}
	list, err := s.runs.List(r.Context(), f)
	if err != nil {
		return err
	}
	out := runList{Runs: make([]runView, len(list))}
	for i, run := range list {
		ok, err := s.maySeeResults(r.Context(), sc, run)
		if err != nil {
			return err
		}
		out.Runs[i] = runView{run, ok}
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// inProjectRun returns nil when run id belongs to the call's project, and
// errRunNotFound otherwise. A run never moves to another project, so a
// later call by id alone works on the run checked here.
func (s *Server) inProjectRun(r *http.Request, sc scope, id int64) error {
	run, err := s.runs.Get(r.Context(), id)
	if err != nil {
		return runError(err)
	}
	if run.ProjectID != sc.project {
		return errRunNotFound
	}
	return nil
}

func (s *Server) getRun(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.runs == nil {
		return errNoRuns
	}
	id, err := pathID(r, errRunNotFound)
	if err != nil {
		return err
	}
	run, err := s.runs.Get(r.Context(), id)
	if err != nil {
		return runError(err)
	}
	if run.ProjectID != sc.project {
		return errRunNotFound
	}
	ok, err := s.maySeeResults(r.Context(), sc, run)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, runView{run, ok})
	return nil
}

// cancelRun asks a running run to stop and answers 202 with the run as it
// is now: still running, to end cancelled within 15 seconds, or already
// cancelled when Ansible had not started. It takes no body, or {}.
func (s *Server) cancelRun(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.runs == nil {
		return errNoRuns
	}
	id, err := pathID(r, errRunNotFound)
	if err != nil {
		return err
	}
	if err := noBody(w, r); err != nil {
		return err
	}
	run, err := s.runs.Get(r.Context(), id)
	if err != nil {
		return runError(err)
	}
	if run.ProjectID != sc.project {
		return errRunNotFound
	}
	own := run.StartedByUserID != nil && *run.StartedByUserID == sc.person.ID
	if sc.role < access.Operator && !own {
		return forbidden(access.Operator.String())
	}
	run, err = s.runs.Cancel(r.Context(), id)
	if err != nil {
		return runError(err)
	}
	writeJSON(w, http.StatusAccepted, run)
	return nil
}

// runOutput answers ?format=text with the output so far, and the call
// without format with the live output (see liveOutput).
func (s *Server) runOutput(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.runs == nil {
		return errNoRuns
	}
	id, err := pathID(r, errRunNotFound)
	if err != nil {
		return err
	}
	if err := s.resultsOf(r, sc, id); err != nil {
		return err
	}
	switch format := r.URL.Query().Get("format"); format {
	case "text":
	case "":
		return s.liveOutput(w, r, id)
	default:
		return validationError("format", "format must be text, or left out for live output.")
	}
	// The log is opened before the status is sent, so that a log mangest
	// will not read is an error answer and not an empty text.
	out, err := s.runs.OpenOutput(r.Context(), id)
	switch {
	case errors.Is(err, runs.ErrOutputUnreadable):
		s.log.Error("run output not read", "run", id, "error", err)
		return errOutputUnreadable
	case err != nil:
		return runError(err)
	}
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	if out == nil {
		return nil
	}
	defer out.Close()
	// Once the status is sent, a failure can only cut the text short.
	if _, err := io.Copy(w, out); err != nil && r.Context().Err() == nil {
		s.log.Error("run output cut short", "run", id, "error", err)
	}
	return nil
}

var errOutputUnreadable = &apiError{
	status:  http.StatusInternalServerError,
	code:    "internal_error",
	message: "The run's output log is not the file mangest wrote, so mangest will not show it. The run's own record is unchanged.",
}

type artifactList struct {
	Artifacts []runs.Artifact `json:"artifacts"`
}

func (s *Server) listArtifacts(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.runs == nil {
		return errNoRuns
	}
	id, err := pathID(r, errRunNotFound)
	if err != nil {
		return err
	}
	if err := s.resultsOf(r, sc, id); err != nil {
		return err
	}
	list, err := s.runs.Artifacts(r.Context(), id)
	if err != nil {
		return runError(err)
	}
	writeJSON(w, http.StatusOK, artifactList{Artifacts: list})
	return nil
}

var (
	errInvalidPath = &apiError{
		status:  http.StatusBadRequest,
		code:    "invalid_path",
		message: "That path leads outside the run's artifacts folder. Use a path from the run's list of artifacts.",
	}
	errArtifactNotFound = &apiError{
		status:  http.StatusNotFound,
		code:    "artifact_not_found",
		message: "The run has no artifact at that path. List the run's artifacts to find the one you want.",
	}
)

// artifactPath is a download of an artifact as the caller sent its path,
// unescaped.
type artifactPath struct {
	// slice1 is true for the slice-1 path /api/runs/…, which names no
	// project. project is the {project_id} sent otherwise.
	slice1  bool
	project string
	// id is the run's id and rel the artifact's path.
	id, rel string
}

// artifactRequest reports whether r is a download of an artifact, and
// returns its path. It reads the path before ServeMux does, because
// ServeMux cleans "..", "." and "//" out of a path and redirects to the
// result, so a path that leaves the artifacts folder would never reach the
// check that must refuse it.
func artifactRequest(r *http.Request) (artifactPath, bool) {
	escaped := r.URL.EscapedPath()
	a := artifactPath{slice1: true}
	rest, ok := strings.CutPrefix(escaped, "/api/runs/")
	if !ok {
		var projectText string
		if rest, ok = strings.CutPrefix(escaped, "/api/projects/"); !ok {
			return artifactPath{}, false
		}
		if projectText, rest, ok = strings.Cut(rest, "/"); !ok {
			return artifactPath{}, false
		}
		if rest, ok = strings.CutPrefix(rest, "runs/"); !ok {
			return artifactPath{}, false
		}
		project, err := url.PathUnescape(projectText)
		if err != nil {
			return artifactPath{}, false
		}
		a.slice1, a.project = false, project
	}
	idText, after, ok := strings.Cut(rest, "/")
	if !ok {
		return artifactPath{}, false
	}
	relText, ok := strings.CutPrefix(after, "artifacts/")
	if !ok {
		return artifactPath{}, false
	}
	var err error
	if a.id, err = url.PathUnescape(idText); err != nil {
		return artifactPath{}, false
	}
	if a.rel, err = url.PathUnescape(relText); err != nil {
		return artifactPath{}, false
	}
	return a, true
}

func (s *Server) downloadArtifact(w http.ResponseWriter, r *http.Request, sc scope, idText, rel string) error {
	if s.runs == nil {
		return errNoRuns
	}
	id, err := parseID(idText, errRunNotFound)
	if err != nil {
		return err
	}
	if err := s.resultsOf(r, sc, id); err != nil {
		return err
	}
	f, info, err := s.runs.OpenArtifact(r.Context(), id, rel)
	switch {
	case errors.Is(err, runs.ErrInvalidPath):
		return errInvalidPath
	case errors.Is(err, runs.ErrArtifactNotFound):
		return errArtifactNotFound
	case err != nil:
		return runError(err)
	}
	defer f.Close()
	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(rel)})
	if disposition == "" {
		disposition = "attachment"
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", disposition)
	h.Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return nil
	}
	// Once the status is sent, a failure can only cut the file short; the
	// length sent tells the caller it did.
	if _, err := io.CopyN(w, f, info.Size()); err != nil && r.Context().Err() == nil {
		s.log.Error("artifact download cut short", "run", id, "error", err)
	}
	return nil
}

// taskVersionNow is the task's version now; the caller holds the
// repository.
func (s *Server) taskVersionNow(ctx context.Context, project, id int64) (int64, error) {
	v, err := s.tasks.CurrentVersion(ctx, project, id)
	if err != nil {
		return 0, taskError(err, nil)
	}
	return int64(v), nil
}
