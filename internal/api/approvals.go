package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"mangest/internal/access"
	"mangest/internal/approvals"
	"mangest/internal/runs"
	"mangest/internal/schedules"
	"mangest/internal/webhooks"
)

// Approve and reject are reached by any role: the request is looked up
// first (approval_not_found), then the role is checked in the handler, in
// the order of docs/api-slice-7.md, "Approve" and "Reject".
func (s *Server) routeApprovals() {
	s.handleProject("GET", "/approvals", access.Viewer, s.listApprovals)
	s.handleProject("POST", "/approvals/{id}/approve", access.Viewer, s.approveRequest)
	s.handleProject("POST", "/approvals/{id}/reject", access.Viewer, s.rejectRequest)
	s.routeReview()
}

var errNoApprovals = errors.New("api: no approvals service configured")

var errApprovalNotFound = &apiError{
	status:  http.StatusNotFound,
	code:    "approval_not_found",
	message: "There is no approval request with that id in this project.",
}

var errSelfApproval = &apiError{
	status:  http.StatusConflict,
	code:    "self_approval_forbidden",
	message: "You asked for this request or saved the task version it is for, so someone else has to approve it: another admin, or an operator who may run in protected environments. If only the person who asked and the person who saved the version could approve it, the one who saved the version should start the run themselves, so the other can approve it.",
}

// errChangedTarget: docs/api-execution.md, 23.
var errChangedTarget = &apiError{
	status:  http.StatusConflict,
	code:    "changed_target_forbidden",
	message: "You changed a server, login, credential or host key this schedule runs with since it was last approved, so someone else has to approve it: another admin, or an operator who may run in protected environments.",
}

var errRequesterForbidden = &apiError{
	status:  http.StatusConflict,
	code:    "requester_forbidden",
	message: "The person who asked for this run may no longer run this task on these servers, so it cannot start. Reject the request, or give them the right again.",
}

// maxNote is the longest note a decider may leave (recommended, not ruled).
const maxNote = 500

func notPendingError(status string) *apiError {
	return &apiError{
		status:  http.StatusConflict,
		code:    "approval_not_pending",
		message: fmt.Sprintf("This approval request is %s, so it can no longer be decided. Ask for the run again if it is still needed.", status),
		details: map[string]any{"status": status},
	}
}

func taskChangedSinceRequest(version int64) *apiError {
	return &apiError{
		status:  http.StatusConflict,
		code:    "task_changed",
		message: "The task was changed after this request was made, so approving it would run something else. Reject it; the person who asked can ask again.",
		details: map[string]any{"version": version},
	}
}

func approvalError(err error) error {
	var np *approvals.NotPendingError
	var tc *approvals.TaskChangedError
	switch {
	case errors.Is(err, approvals.ErrNotFound):
		return errApprovalNotFound
	case errors.As(err, &np):
		return notPendingError(np.Status)
	case errors.Is(err, approvals.ErrNotPending):
		return &apiError{status: http.StatusConflict, code: "approval_not_pending",
			message: "This approval request is no longer pending, so it can no longer be decided. Ask for the run again if it is still needed."}
	case errors.As(err, &tc):
		return taskChangedSinceRequest(tc.Version)
	case errors.Is(err, approvals.ErrSelfApproval):
		return errSelfApproval
	case errors.Is(err, approvals.ErrChangedTarget):
		return errChangedTarget
	}
	return revisionError(err)
}

type approvalList struct {
	Approvals []approvals.Approval `json:"approvals"`
}

func (s *Server) listApprovals(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.approvals == nil {
		return errNoApprovals
	}
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	switch status {
	case "", approvals.StatusPending, approvals.StatusApproved, approvals.StatusRejected, approvals.StatusCancelled, approvals.StatusExpired,
		approvals.StatusRevoked:
	default:
		return validationError("status", "status must be pending, approved, rejected, cancelled, expired or revoked.")
	}
	list, err := s.approvals.List(r.Context(), sc.project, status)
	if err != nil {
		return approvalError(err)
	}
	for i := range list {
		if list[i].MayDecide, err = s.mayApproveNow(r.Context(), sc, list[i]); err != nil {
			return err
		}
		if list[i].Status == approvals.StatusPending {
			n, err := s.eligibleApprovers(r.Context(), sc.project, list[i])
			if err != nil {
				return err
			}
			list[i].EligibleApprovers = &n
		}
	}
	writeJSON(w, http.StatusOK, approvalList{Approvals: list})
	return nil
}

// decision looks up the request the path names.
func (s *Server) decision(r *http.Request, sc scope) (approvals.Approval, error) {
	id, err := pathID(r, errApprovalNotFound)
	if err != nil {
		return approvals.Approval{}, err
	}
	cur, err := s.approvals.Get(r.Context(), sc.project, id)
	if err != nil {
		return approvals.Approval{}, approvalError(err)
	}
	return cur, nil
}

// decisionNote reads the body of approve and reject: {} or {"note"}.
func decisionNote(w http.ResponseWriter, r *http.Request) (string, error) {
	fields, err := decodeObject(w, r, "note")
	if err != nil {
		return "", err
	}
	var note string
	if _, err := fields.take("note", &note); err != nil {
		return "", err
	}
	if utf8.RuneCountInString(strings.TrimSpace(note)) > maxNote {
		return "", validationError("note", fmt.Sprintf("Keep the note to %d characters or fewer.", maxNote))
	}
	return note, nil
}

// mayDecide is steps 3 and 4 of "Who may approve": sc may run the task, and
// may run on every chosen server's protected environment.
func (s *Server) mayDecide(ctx context.Context, sc scope, app approvals.Approval) error {
	may, err := s.access.MayRunTask(ctx, sc.person, sc.role, sc.project, app.TaskID)
	if err != nil {
		return taskError(err, nil)
	}
	if !may {
		return errTaskForbidden
	}
	return s.checkProtectedAccessFor(ctx, sc, app.TaskID, app.ServerIDs, false)
}

// mayApproveNow is may_decide: the request is pending and not expired, its
// files are kept (docs/api-execution.md, 9), the caller is an operator or
// admin, neither the asker nor the saver of the version (D12) nor someone
// who changed what a schedule's request runs on in its window (23), unless
// every environment allows a self-review (19), and passes steps 3 and 4 of
// "Who may approve". The eligible count and the queue are made of it.
func (s *Server) mayApproveNow(ctx context.Context, sc scope, app approvals.Approval) (bool, error) {
	if app.Status != approvals.StatusPending || sc.role < access.Operator || app.Revision.Files != "kept" {
		return false, nil
	}
	if ok, err := s.selfReviewOK(ctx, sc, app); err != nil || !ok {
		return false, err
	}
	if err := s.mayDecide(ctx, sc, app); err != nil {
		var ae *apiError
		if errors.As(err, &ae) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// askerScope is the scope of the person who asked, as a run they start
// would have it, or requester_forbidden when they may no longer run the
// task on those servers.
func (s *Server) askerScope(ctx context.Context, sc scope, app approvals.Approval) (scope, error) {
	person, err := s.access.Person(ctx, app.RequestedBy)
	if errors.Is(err, access.ErrNoPerson) {
		return scope{}, errRequesterForbidden
	}
	if err != nil {
		return scope{}, err
	}
	role, err := s.access.Role(ctx, person, sc.project)
	if err != nil {
		return scope{}, err
	}
	asker := scope{project: sc.project, base: sc.base, person: person, role: role}
	if err := s.mayDecide(ctx, asker, app); err != nil {
		var ae *apiError
		if errors.As(err, &ae) {
			return scope{}, errRequesterForbidden
		}
		return scope{}, err
	}
	return asker, nil
}

type approvedRunOut struct {
	Approval approvals.Approval `json:"approval"`
	Run      runs.Run           `json:"run"`
}

// approveRequest follows docs/api-slice-7.md, "Approve".
func (s *Server) approveRequest(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.approvals == nil || s.tasks == nil || s.runs == nil {
		return errNoApprovals
	}
	ctx := r.Context()
	cur, err := s.decision(r, sc)
	if err != nil {
		return err
	}
	if sc.role < access.Operator {
		return forbidden(access.Operator.String())
	}
	note, review, err := decisionBody(w, r)
	if err != nil {
		return err
	}
	if cur.Status != approvals.StatusPending {
		return notPendingError(cur.Status)
	}
	if ok, err := s.selfReviewOK(ctx, sc, cur); err != nil {
		return err
	} else if !ok && cur.SelfApproval(sc.person.ID) {
		return errSelfApproval
	} else if !ok {
		return errChangedTarget
	}
	if err := s.mayDecide(ctx, sc, cur); err != nil {
		return err
	}
	if !cur.Pinned() {
		return taskChangedSinceRequest(cur.CurrentTaskVersion)
	}
	if cur.Kind == approvals.KindSchedule {
		return s.approveSchedule(w, r, sc, cur, note, review)
	}
	// Before the claim, so the request, the review token and the launch
	// hold are left as they were.
	if err := s.projectStopped(ctx, sc.project); err != nil {
		return err
	}
	asker, err := s.askerScope(ctx, sc, cur)
	if err != nil {
		return err
	}
	// Refusals a person's run gets over host keys (D13, D14) come first,
	// with their own answers, before the binding's drift check.
	if t, err := s.tasks.Get(ctx, sc.project, cur.TaskID); err == nil {
		if err := s.checkBoundTrust(ctx, sc.project, t.RepositoryID, cur.ServerIDs); err != nil {
			return err
		}
	}
	// docs/api-execution.md, 8.2: nothing is decided without the approver's
	// own review. Checked last before the claim, which checks the token
	// itself, so a request that cannot be approved at all says why first.
	if strings.TrimSpace(review.Token) == "" {
		return errReviewTokenMissing
	}
	// S3: the claim compares this with the fingerprint of what the review
	// showed; worked out here, outside its transaction (B3).
	if review.ImpactKey, err = s.impactKey(ctx, sc, cur); err != nil {
		return err
	}
	claimed, err := s.approvals.ClaimApprove(ctx, sc.project, cur.ID, sc.person.ID, sc.person.DisplayName, note, review, nil)
	if err != nil {
		return s.claimError(ctx, sc, cur, err)
	}
	// From here the outcome is kept even when the approver's connection
	// drops: the run's start and the request's end are written with a
	// context that is not cancelled with it.
	keep := context.WithoutCancel(ctx)
	defer s.approvals.EndLaunch(keep, claimed.LaunchClaim)
	if s.beforeApprovedLaunch != nil {
		s.beforeApprovedLaunch()
	}
	{
		// Started as the asker. docs/api-execution.md, 6.1: the run
		// is the approved revision, or nothing: no sync, the approved
		// snapshot's files, the task's definition at the approved version,
		// and the last guard just before Ansible starts.
		var run runs.Run
		if cv, verr := s.taskVersionNow(ctx, sc.project, claimed.TaskID); verr != nil {
			err = verr
		} else if claimed.TaskVersion == nil || cv != *claimed.TaskVersion {
			err = taskChangedSinceRequest(cv)
		} else if run, err = s.launchBound(withProvenance(ctx, approvalProvenance(sc)), asker,
			approvals.Launch{Approval: claimed, Claim: claimed.LaunchClaim, Role: "approved"}); err == nil {
			final, err := s.approvals.Finish(keep, sc.project, cur.ID, run.ID)
			if err != nil {
				// Once more: a run an approval started keeps its run_id
				// and its task.run_approved.
				if final, err = s.approvals.Finish(keep, sc.project, cur.ID, run.ID); err != nil {
					return err
				}
			}
			w.Header().Set("Location", sc.base+"/runs/"+strconv.FormatInt(run.ID, 10))
			writeJSON(w, http.StatusAccepted, approvedRunOut{Approval: final, Run: run})
			return nil
		}
	}
	// The run did not start: the request stays pending, undecided.
	if rerr := s.approvals.RevertPending(keep, sc.project, cur.ID); rerr != nil {
		return errors.Join(err, rerr)
	}
	return err
}

type approvedScheduleOut struct {
	Approval approvals.Approval `json:"approval"`
	Schedule schedules.Schedule `json:"schedule"`
}

// approveSchedule approves a schedule's request: nothing starts, and the
// schedule gets its next start (D2).
func (s *Server) approveSchedule(w http.ResponseWriter, r *http.Request, sc scope, cur approvals.Approval, note string, review approvals.Review) error {
	if s.schedules == nil || cur.ScheduleID == nil {
		return errNoSchedules
	}
	ctx := r.Context()
	schID := *cur.ScheduleID
	if strings.TrimSpace(review.Token) == "" {
		return errReviewTokenMissing
	}
	var err error
	if review.ImpactKey, err = s.impactKey(ctx, sc, cur); err != nil {
		return err
	}
	app, err := s.approvals.ClaimApprove(ctx, sc.project, cur.ID, sc.person.ID, sc.person.DisplayName, note, review,
		func(ctx context.Context, tx *sql.Tx, app approvals.Approval) error {
			return s.schedules.ApprovedIn(ctx, tx, sc.project, schID, app)
		})
	if errors.Is(err, schedules.ErrInputsChanged) {
		return inputsChangedError(nil)
	}
	if err != nil {
		return s.claimError(ctx, sc, cur, err)
	}
	sch, err := s.schedules.Get(ctx, sc.project, schID)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, approvedScheduleOut{Approval: app, Schedule: sch})
	return nil
}

// rejectRequest follows docs/api-slice-7.md, "Reject".
func (s *Server) rejectRequest(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.approvals == nil {
		return errNoApprovals
	}
	ctx := r.Context()
	cur, err := s.decision(r, sc)
	if err != nil {
		return err
	}
	if sc.person.ID != cur.RequestedBy && sc.role < access.Admin {
		if sc.role < access.Operator {
			return forbidden(access.Operator.String())
		}
		if err := s.mayDecide(ctx, sc, cur); err != nil {
			return err
		}
	}
	note, err := decisionNote(w, r)
	if err != nil {
		return err
	}
	updated, err := s.approvals.Reject(ctx, sc.project, cur.ID, sc.person.ID, sc.person.DisplayName, note)
	if err != nil {
		return approvalError(err)
	}
	writeJSON(w, http.StatusOK, updated)
	return nil
}

// customRunApprovalError refuses a custom run into a require_approval
// environment, a dry run too (D1, D11): it has no task version for a
// request to pin, so none is made.
func customRunApprovalError(envNames []string, dry bool) *apiError {
	envs := strings.Join(envNames, ", ")
	message := fmt.Sprintf("A run that changes servers in %s needs a second person's approval, and a playbook run on its own cannot be approved. Save the playbook as a task and run the task.", envs)
	details := map[string]any{"approval_id": nil, "environments": envNames}
	if dry {
		message = fmt.Sprintf("Every run on servers in %s needs a second person's approval, a dry run too, and a playbook run on its own cannot be approved. Save the playbook as a task and run the task.", envs)
		details["dry_run"] = true
	}
	return &apiError{status: http.StatusConflict, code: "approval_required", message: message, details: details}
}

func approvalRequiredError(id int64, envNames []string, dry bool) *apiError {
	envs := strings.Join(envNames, ", ")
	message := fmt.Sprintf("This run changes servers in %s, so a second person has to approve it. Request #%d is waiting for them.", envs, id)
	details := map[string]any{"approval_id": id, "environments": envNames}
	if dry {
		message = fmt.Sprintf("Every run on servers in %s needs a second person's approval, a dry run too. Request #%d is waiting for them.", envs, id)
		details["dry_run"] = true
	}
	return &apiError{status: http.StatusConflict, code: "approval_required", message: message, details: details}
}

// watchApproval reads whom the two-person rule binds in project before a
// change an admin makes. The function it returns, called once the change
// has succeeded, sends the notices of ruling D10 when the change loosened
// the rule: require_approval switched off, or a server that left such an
// environment, moved or gone (docs/api-slice-7.md, "Against whom the rule
// holds"). The change's own event is its record in the trail.
func (s *Server) watchApproval(ctx context.Context, project int64) (func(), error) {
	// docs/api-execution.md, 6.3: whatever loosened the rule,
	// a schedule that no longer needs approval loses its revision in force
	// at once, webhooks or not.
	sweep := func() {
		if s.schedules == nil || s.approvals == nil {
			return
		}
		if err := s.schedules.SweepNotNeeded(context.WithoutCancel(ctx), project); err != nil {
			s.log.Warn("could not clear the revisions of schedules that no longer need approval; their next start does", "project", project, "error", err)
		}
	}
	if s.approvals == nil || s.webhooks == nil {
		return sweep, nil
	}
	before, err := s.approvals.GuardedNow(ctx, project)
	if err != nil {
		return nil, err
	}
	return func() {
		sweep()
		after, err := s.approvals.GuardedNow(context.WithoutCancel(ctx), project)
		if err != nil {
			s.log.Warn("could not tell whether a change loosened two-person approval", "project", project, "error", err)
			return
		}
		off, left := approvals.Loosened(before, after)
		if off {
			s.webhooks.NotifyProjectAsync(project, webhooks.NoticeSwitchedOff)
		}
		if left {
			s.webhooks.NotifyProjectAsync(project, webhooks.NoticeServerLeft)
		}
		// With the host-side lock an environment's self means nothing, so
		// there is nothing to announce.
		if !s.approvals.SelfReviewOff() && approvals.SelfReviewTurnedOn(before, after) {
			s.webhooks.NotifyProjectAsync(project, webhooks.NoticeSelfReviewOn)
		}
	}, nil
}
