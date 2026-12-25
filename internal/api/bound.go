package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"

	"mangest/internal/access"
	"mangest/internal/approvals"
	"mangest/internal/inventory"
	"mangest/internal/repos"
	"mangest/internal/revisions"
	"mangest/internal/runs"
	"mangest/internal/schedules"
	"mangest/internal/servers"
)

// Bound execution of approved runs (docs/api-execution.md, proposed,
// stage S1): a request binds the revision of the last complete sync, and
// an approved start runs exactly that revision, or nothing.

func syncIncompleteError() *apiError {
	return &apiError{
		status:  http.StatusConflict,
		code:    "sync_incomplete",
		message: "mangest's last sync of this repository did not finish reading its files. Sync it again, then ask again.",
	}
}

var errRevisionUnavailable = &apiError{
	status:  http.StatusConflict,
	code:    "revision_unavailable",
	message: "mangest's copy of the approved files could not be made, or is gone. Nothing ran. Ask for the run again.",
}

// errRevisionNoCopy is errRevisionUnavailable when the files are missing
// because the repository's copy is: asking again helps only after a sync.
var errRevisionNoCopy = &apiError{
	status:  http.StatusConflict,
	code:    "revision_unavailable",
	message: "mangest's copy of the repository is missing from its data folder, so the files to approve could not be kept. Nothing ran. Sync the repository, then ask again.",
}

var errUnbound = &apiError{
	status:  http.StatusConflict,
	code:    "revision_unavailable",
	message: "This request was made before approvals covered the exact code and servers, so it cannot start anything. Reject it and ask again.",
}

func inputsChangedError(changes []revisions.Change) *apiError {
	if changes == nil {
		changes = []revisions.Change{}
	}
	return &apiError{
		status:  http.StatusConflict,
		code:    "approval_inputs_changed",
		message: "A server, login, credential or setting this request runs with changed after it was asked for, so approving it would run something else. Reject it and ask again.",
		details: map[string]any{"changes": changes},
	}
}

// revisionError turns the revisions package's errors into the contract's.
func revisionError(err error) error {
	var si *revisions.SyncIncompleteError
	var de *revisions.DriftError
	switch {
	case errors.As(err, &si):
		return syncIncompleteError()
	case errors.As(err, &de):
		return inputsChangedError(de.Changes)
	case errors.Is(err, approvals.ErrUnbound):
		return errUnbound
	case errors.Is(err, repos.ErrCheckoutMissing):
		return errRevisionNoCopy
	case errors.Is(err, revisions.ErrUnavailable):
		return errRevisionUnavailable
	}
	return err
}

// captureRequest captures the revision a request binds, before the
// transaction that records it (docs/api-execution.md, 4.1 and 4.2): under
// the followed files' locks of each repository involved, ascending, then
// the task files' lock of the task's repository, it reads the binding
// with the coherence checks of a request and makes or holds the
// snapshots. The locks are let go when it returns; the record rechecks.
func (s *Server) captureRequest(ctx context.Context, in revisions.Input) (*approvals.Bound, error) {
	if s.revisions == nil || s.approvals == nil {
		return nil, errRevisionUnavailable
	}
	ids := []int64{in.RepositoryID}
	for _, id := range in.ServerIDs {
		srv, err := s.servers.Get(ctx, in.ProjectID, id)
		if err != nil || srv.InventorySourceID == nil || s.inventory == nil {
			continue
		}
		if f, err := s.inventory.Get(ctx, in.ProjectID, *srv.InventorySourceID); err == nil && !slices.Contains(ids, f.RepositoryID) {
			ids = append(ids, f.RepositoryID)
		}
	}
	slices.Sort(ids)
	if s.inventory != nil {
		for _, r := range ids {
			unlock, err := s.inventory.HoldFiles(ctx, r)
			if err != nil {
				return nil, err
			}
			defer unlock()
		}
	}
	if s.tasks != nil {
		defer s.lockRepoTasks(in.RepositoryID)()
	}
	b, err := s.approvals.ReadBinding(ctx, in, true)
	if err != nil {
		return nil, revisionError(err)
	}
	h, err := s.revisions.Capture(ctx, in.ProjectID, in.RepositoryID, b.Commit)
	if err != nil {
		return nil, revisionError(err)
	}
	out := &approvals.Bound{Binding: b, Snapshot: h}
	if b.Other != nil {
		oh, err := s.revisions.Capture(ctx, in.ProjectID, b.Other.RepositoryID, b.Other.Commit)
		if err != nil {
			s.approvals.DropCapture(ctx, out)
			return nil, revisionError(err)
		}
		out.Inventory = &oh
	}
	return out, nil
}

// captureForSchedule is schedules.Capture: the revision a request for sch
// as it is would bind.
func (s *Server) captureForSchedule(ctx context.Context, sch schedules.Schedule) (*approvals.Bound, error) {
	if s.tasks == nil {
		return nil, errNoTasks
	}
	t, err := s.tasks.Get(ctx, sch.ProjectID, sch.TaskID)
	if err != nil {
		return nil, taskError(err, nil)
	}
	_, secretFields, err := s.validateTaskValues(ctx, sch.ProjectID, t, sch.Values)
	if err != nil {
		return nil, err
	}
	return s.captureRequest(ctx, revisions.Input{ProjectID: sch.ProjectID, TaskID: t.ID, TaskVersion: int64(t.Version),
		RepositoryID: t.RepositoryID, ServerIDs: sch.ServerIDs, Values: sch.Values, DryRun: sch.DryRun, ShowDiff: sch.ShowDiff,
		ValueCredentials: credentialIDs(secretFields)})
}

func credentialIDs(fields map[string]int64) []int64 {
	out := []int64{}
	for _, id := range fields {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// handoffRefusedMessage is the message of a bound run its last guard
// stopped (docs/api-execution.md, 6.4). The outcome table reads it to tell
// such a run from one a person stopped.
const handoffRefusedMessage = schedules.StoppedAtGuard

// errPolicyLocked: mangest was started with self-review locked off
// (docs/api-execution.md, 19), which no API call changes.
var errPolicyLocked = &apiError{
	status:  http.StatusConflict,
	code:    "policy_locked",
	message: "This mangest is set up so every approval needs a second person, so self-review cannot be chosen here. Whoever runs mangest can change that.",
}

// damagedMessage is the message of a bound run whose copy of the approved
// files differed from mangest's snapshot (6.1 step 5).
const damagedMessage = "mangest's copy of the approved files had changed, so nothing ran. Ask for the run again."

// launchBound starts the run l claims, as sc, the person it runs as: the
// task's definition at the approved version, the approved values and
// switches, the servers the binding names, and the files of the approved
// snapshot. It never syncs, scans or exports mangest's checkout, and never
// reaches the Git host. The last guard runs just before Ansible starts.
func (s *Server) launchBound(ctx context.Context, sc scope, l approvals.Launch) (runs.Run, error) {
	defer s.approvals.EndLaunch(ctx, l.Claim)
	app := l.Approval
	if app.TaskVersion == nil {
		return runs.Run{}, errUnbound
	}
	t, err := s.tasks.Get(ctx, sc.project, app.TaskID)
	if err != nil {
		return runs.Run{}, taskError(err, nil)
	}
	if t.ArchivedAt != nil {
		return runs.Run{}, errTaskArchived
	}
	if err := s.checkBoundTrust(ctx, sc.project, t.RepositoryID, nil); err != nil {
		return runs.Run{}, err
	}
	// The run-as person's rights are read
	// again at the last guard, inside its transaction.
	l.Recheck = func(ctx context.Context) error { return s.recheckRunAs(ctx, sc, t.ID, app.ServerIDs) }
	vd, err := s.tasks.VersionDetail(ctx, sc.project, app.TaskID, int(*app.TaskVersion))
	if err != nil {
		return runs.Run{}, taskError(err, &t)
	}
	d := vd.Definition
	tv := t
	tv.Version, tv.Playbook, tv.Name, tv.ChangesServers, tv.TimeoutSeconds, tv.Fields =
		int(*app.TaskVersion), d.Playbook, d.Name, d.ChangesServers, d.TimeoutSeconds, d.Fields
	argsJSON, secretFields, err := s.validateTaskValues(ctx, sc.project, tv, app.Values)
	if err != nil {
		return runs.Run{}, err
	}
	snapID, invSnapID := app.SnapshotIDs()
	sn, err := s.revisions.Get(ctx, snapID)
	if err != nil || sn.State != revisions.StateReady {
		return runs.Run{}, errRevisionUnavailable
	}
	chosen, file, cleanup, err := s.boundServers(ctx, sc.project, app, t.RepositoryID, invSnapID)
	if err != nil {
		return runs.Run{}, err
	}
	defer cleanup()
	prov := s.boundProvenance(ctx, sc, l)
	req := runs.Request{
		Provenance:       &prov,
		ProjectID:        sc.project,
		RepositoryID:     t.RepositoryID,
		Playbook:         d.Playbook,
		Servers:          chosen,
		Arguments:        argsJSON,
		DryRun:           app.DryRun,
		ShowDiff:         app.ShowDiff,
		TimeoutSeconds:   d.TimeoutSeconds,
		Commit:           sn.Commit,
		StartedBy:        sc.person.DisplayName,
		StartedByUserID:  sc.person.ID,
		ConfirmProtected: true,
		File:             file,
		Source:           s.revisions.Source(sn),
		TaskID:           t.ID,
		TaskName:         d.Name,
		TaskVersion:      int(*app.TaskVersion),
		SecretFields:     secretFields,
		ApprovalID:       app.ID,
		RevisionRole:     l.Role,
		Verify: func(src string) error {
			got, err := revisions.Digest(src)
			if err != nil {
				return err
			}
			if got != sn.Digest {
				_ = s.revisions.MarkDamaged(context.WithoutCancel(ctx), sn.ID)
				return &runs.RefusedError{Message: damagedMessage}
			}
			return nil
		},
		Handoff: func(ctx context.Context, runID int64, decide func(*sql.Tx) error) error {
			if s.beforeHandoff != nil {
				s.beforeHandoff()
			}
			if err := s.approvals.Handoff(ctx, l, runID, decide); err != nil {
				s.log.Info("a bound run was stopped at its last guard", "run", runID, "approval", app.ID, "why", err)
				// The emergency stop has its own answer (project_stopped).
				var stopped *runs.StoppedError
				if errors.As(err, &stopped) {
					return err
				}
				return &runs.RefusedError{Message: handoffRefusedMessage, Cancel: true}
			}
			return nil
		},
	}
	run, err := s.runs.Start(ctx, req)
	var stopped *runs.StoppedError
	if errors.As(err, &stopped) {
		return runs.Run{}, s.startError(run, err)
	}
	var re *runs.RefusedError
	if errors.As(err, &re) {
		// Refused before Ansible started: nothing ran. The run stays in the
		// history, ended as the refusal says.
		ae := errRevisionUnavailable
		if re.Cancel {
			ae = &apiError{status: http.StatusConflict, code: "approval_inputs_changed", message: re.Message}
		}
		return runs.Run{}, s.startError(run, &apiError{status: ae.status, code: ae.code, message: re.Message})
	}
	if err != nil {
		return runs.Run{}, s.startError(run, err)
	}
	return run, nil
}

// errRunAsLost: at the last guard, the person a bound run runs as may no
// longer run it.
var errRunAsLost = errors.New("api: the person the run runs as may no longer run it")

// recheckRunAs reads again, as they are now, the rights of sc.person to run
// task taskID on serverIDs: an account that exists and is enabled, a role
// in the project, the task's right and the protected environments' right.
// Any of them gone is errRunAsLost. It only reads.
func (s *Server) recheckRunAs(ctx context.Context, sc scope, taskID int64, serverIDs []int64) error {
	person, err := s.access.Person(ctx, sc.person.ID)
	if errors.Is(err, access.ErrNoPerson) {
		return errRunAsLost
	}
	if err != nil {
		return err
	}
	if person.Disabled {
		return errRunAsLost
	}
	role, err := s.access.Role(ctx, person, sc.project)
	if err != nil {
		return err
	}
	if role == access.None {
		return errRunAsLost
	}
	may, err := s.access.MayRunTask(ctx, person, role, sc.project, taskID)
	if err != nil {
		return err
	}
	if !may {
		return errRunAsLost
	}
	now := scope{project: sc.project, base: sc.base, person: person, role: role}
	if err := s.checkTaskProtectedAccess(ctx, now, taskID, serverIDs); err != nil {
		var ae *apiError
		if errors.Is(err, errEnvironmentForbidden) || errors.As(err, &ae) {
			return errRunAsLost
		}
		return err
	}
	return nil
}

// checkBoundTrust refuses a bound start whose repository's git host is no
// longer trusted (a trust change fails closed, though nothing is fetched),
// and, with serverIDs, one whose servers' host keys ruling D14 refuses,
// with the answers a person's run gets for them.
func (s *Server) checkBoundTrust(ctx context.Context, project, repository int64, serverIDs []int64) error {
	if err := s.repos.CheckGitTrust(ctx, project, repository); err != nil {
		return repoError(err, "")
	}
	if len(serverIDs) == 0 {
		return nil
	}
	chosen := make([]servers.Server, 0, len(serverIDs))
	for _, id := range serverIDs {
		srv, err := s.servers.Get(ctx, project, id)
		if err != nil {
			continue // the claim reports a server that is gone
		}
		chosen = append(chosen, srv)
	}
	if err := servers.HostKeyError(chosen); err != nil {
		return runError(err)
	}
	return nil
}

// boundServers reads the servers the approval binds, as they are now: the
// claim and the last guard check they still match the binding. Servers of
// a followed file come from the file in the snapshot; one in another
// repository, from that repository's snapshot, copied for the run.
func (s *Server) boundServers(ctx context.Context, project int64, app approvals.Approval, repository, invSnapID int64) ([]servers.Server, *runs.File, func(), error) {
	none := func() {}
	chosen := make([]servers.Server, len(app.ServerIDs))
	for i, id := range app.ServerIDs {
		srv, err := s.servers.Get(ctx, project, id)
		if errors.Is(err, servers.ErrNotFound) {
			return nil, nil, none, inputsChangedError([]revisions.Change{{ServerID: id, What: "removed"}})
		}
		if err != nil {
			return nil, nil, none, err
		}
		if !srv.InInventory {
			return nil, nil, none, inputsChangedError([]revisions.Change{{ServerID: id, What: "removed"}})
		}
		chosen[i] = srv
	}
	first := chosen[0].InventorySourceID
	if first == nil {
		return chosen, nil, none, nil
	}
	if s.inventory == nil {
		return nil, nil, none, errNoRuns
	}
	f, err := s.inventory.Get(ctx, project, *first)
	if errors.Is(err, inventory.ErrSourceNotFound) {
		return nil, nil, none, inputsChangedError([]revisions.Change{{ServerID: chosen[0].ID, What: "inventory_file"}})
	}
	if err != nil {
		return nil, nil, none, err
	}
	file := &runs.File{Path: f.Path, User: f.SSHUser, KeyFile: f.SSHKeyPath, SSHCredentialID: f.SSHCredentialID, BecomeCredentialID: f.BecomeCredentialID}
	if f.RepositoryID == repository {
		return chosen, file, none, nil
	}
	other := revisions.OtherOf(app.BindingJSON())
	if other == nil || invSnapID == 0 || other.SourceID != f.ID {
		return nil, nil, none, errRevisionUnavailable
	}
	isn, err := s.revisions.Get(ctx, invSnapID)
	if err != nil || isn.State != revisions.StateReady {
		return nil, nil, none, errRevisionUnavailable
	}
	dir, err := s.runs.CopyRepositoryFrom(ctx, s.revisions.Source(isn), isn.RepositoryID, isn.Commit)
	if err != nil {
		return nil, nil, none, fmt.Errorf("copy the approved inventory: %w", err)
	}
	drop := func() {
		if err := s.runs.DropCopy(dir); err != nil {
			s.log.Warn("a copy of the inventory's repository was left", "path", dir, "error", err)
		}
	}
	// The run's copy of the other repository is checked against its
	// snapshot, as the main one is (6.1 step 5): accidental-change
	// detection, not tamper-proofing.
	got, err := revisions.Digest(filepath.Join(dir, "files"))
	if err != nil {
		drop()
		return nil, nil, none, fmt.Errorf("check the approved inventory: %w", err)
	}
	if got != isn.Digest {
		drop()
		_ = s.revisions.MarkDamaged(context.WithoutCancel(ctx), isn.ID)
		return nil, nil, none, &apiError{status: http.StatusConflict, code: errRevisionUnavailable.code, message: damagedMessage}
	}
	file.RepositoryID, file.Commit, file.Copy = isn.RepositoryID, isn.Commit, dir
	return chosen, file, drop, nil
}
