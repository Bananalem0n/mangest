package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"mangest/internal/access"
	"mangest/internal/approvals"
	"mangest/internal/revisions"
	"mangest/internal/schedules"
)

// The review a decision needs, revocation, and the review queue
// (docs/api-execution.md, 8.1 to 8.4, and 19).

func (s *Server) routeReview() {
	s.handleProject("GET", "/approvals/{id}/review", access.Viewer, s.reviewRequest)
	s.handleProject("POST", "/approvals/{id}/revoke", access.Admin, s.revokeRequest)
	s.handleProject("GET", "/review-queue", access.Operator, s.reviewQueue)
}

var errReviewTokenMissing = validationError("review_token", "Open the review first, then approve.")

var errReviewForbidden = &apiError{
	status:  http.StatusForbidden,
	code:    "forbidden",
	message: "You may not see the servers of this request: only the person who asked, an admin, or someone who may approve it can open its review.",
	details: map[string]any{},
}

var errUnknownNotAccepted = &apiError{
	status:  http.StatusConflict,
	code:    "review_unknown_not_accepted",
	message: "mangest could not compare everything this approval covers. Tick that you accept the unknown part, then approve again.",
}

const (
	notBoundSentence     = "The Ansible version, collections installed on this machine, the process environment and lookups at run time are not part of an approval."
	notEvaluatedSentence = "mangest compared files and settings. It did not run Ansible, so it cannot say what the playbook will do."
)

// decisionBody reads the body of approve: {"note", "review_token",
// "accept_unknown"}, each optional here; the token is checked later, so a
// request that cannot be approved at all is refused for that first.
func decisionBody(w http.ResponseWriter, r *http.Request) (string, approvals.Review, error) {
	fields, err := decodeObject(w, r, "note", "review_token", "accept_unknown")
	if err != nil {
		return "", approvals.Review{}, err
	}
	var (
		note string
		rv   approvals.Review
	)
	if _, err := fields.take("note", &note); err != nil {
		return "", rv, err
	}
	if utf8.RuneCountInString(strings.TrimSpace(note)) > maxNote {
		return "", rv, validationError("note", fmt.Sprintf("Keep the note to %d characters or fewer.", maxNote))
	}
	if _, err := fields.take("review_token", &rv.Token); err != nil {
		return "", rv, err
	}
	if _, err := fields.take("accept_unknown", &rv.AcceptUnknown); err != nil {
		return "", rv, err
	}
	return note, rv, nil
}

// claimError turns the refusals of a claim into the contract's: a stale
// review answers with a fresh token for the same person.
func (s *Server) claimError(ctx context.Context, sc scope, app approvals.Approval, err error) error {
	var stale *approvals.StaleReviewError
	switch {
	case errors.As(err, &stale):
		details := map[string]any{}
		if rv, _, ierr := s.issueReview(context.WithoutCancel(ctx), sc, app); ierr == nil {
			details["review_token"] = rv.Token
		}
		return &apiError{status: http.StatusConflict, code: "review_stale",
			message: "What you reviewed is no longer what this request would run, or your review is too old. Open the review again, then decide.",
			details: details}
	case errors.Is(err, approvals.ErrUnknownNotAccepted):
		return errUnknownNotAccepted
	}
	return approvalError(err)
}

// maySeeReview: the asker, an admin, or someone who passes steps 1, 3 and
// 4 of "Who may approve" (docs/api-execution.md, 8.1).
func (s *Server) maySeeReview(ctx context.Context, sc scope, app approvals.Approval) error {
	if sc.person.ID == app.RequestedBy || sc.role >= access.Admin {
		return nil
	}
	if sc.role < access.Operator {
		return errReviewForbidden
	}
	if err := s.mayDecide(ctx, sc, app); err != nil {
		var ae *apiError
		if errors.As(err, &ae) {
			return errReviewForbidden
		}
		return err
	}
	return nil
}

// conflicted reports whether sc may not give app an independent approval:
// they asked for it or saved its version (D12), or they changed what a
// schedule's request runs on since its last independent approval
// (docs/api-execution.md, 23). The two stay apart: D12 answers
// self_approval_forbidden, the other changed_target_forbidden.
func (s *Server) conflicted(ctx context.Context, sc scope, app approvals.Approval) (bool, error) {
	if app.SelfApproval(sc.person.ID) {
		return true, nil
	}
	return s.approvals.ChangedTarget(ctx, app, sc.person.ID)
}

// selfReviewOK reports whether sc may approve app though they are
// conflicted: only as a self-review where the host and every environment
// allow it.
func (s *Server) selfReviewOK(ctx context.Context, sc scope, app approvals.Approval) (bool, error) {
	c, err := s.conflicted(ctx, sc, app)
	if err != nil || !c {
		return err == nil, err
	}
	return s.approvals.SelfReviewAllowed(ctx, app)
}

// reviewRef names a revision. InForce, on a baseline, is false when no
// revision is in force and the baseline is the schedule's last approval.
type reviewRef struct {
	ApprovalID  int64  `json:"approval_id"`
	Commit      string `json:"commit"`
	TaskVersion *int64 `json:"task_version"`
	Role        string `json:"role,omitempty"`
	InForce     bool   `json:"in_force"`
	// AuthorFromGit is the commit's author as Git records it, on the
	// candidate only: anyone can write any name into a commit (M10).
	AuthorFromGit *reviewAuthor `json:"author_from_git,omitempty"`
}

type reviewAuthor struct {
	Name string `json:"name"`
	Note string `json:"note"`
}

// authorOf reads the author of the task's repository's commit, or nil when
// mangest's copy no longer has it.
func (s *Server) authorOf(ctx context.Context, project, task int64, commit string) *reviewAuthor {
	if s.repos == nil || s.tasks == nil || commit == "" {
		return nil
	}
	t, err := s.tasks.Get(ctx, project, task)
	if err != nil {
		return nil
	}
	name, err := s.repos.CommitAuthor(ctx, t.RepositoryID, commit)
	if err != nil || name == "" {
		return nil
	}
	return &reviewAuthor{Name: name, Note: "from Git, not checked by mangest: whoever pushed the commit may be someone else"}
}

type reviewUnknown struct {
	What string `json:"what"`
	Why  string `json:"why"`
}

type reviewOut struct {
	ReviewToken string    `json:"review_token"`
	ExpiresAt   time.Time `json:"expires_at"`
	AsOfSync    struct {
		Commit   string     `json:"commit"`
		SyncedAt *time.Time `json:"synced_at"`
		Complete bool       `json:"complete"`
	} `json:"as_of_sync"`
	Candidate reviewRef `json:"candidate"`
	Actual    struct {
		Commit                  string `json:"commit"`
		BindingMatchesCandidate bool   `json:"binding_matches_candidate"`
	} `json:"actual"`
	reviewShown
	NewerCommits *reviewNewer `json:"newer_commits"`
	NotBound     string       `json:"not_bound"`
	NotEvaluated string       `json:"not_evaluated"`
	NotUndone    string       `json:"not_undone"`
	Decision     struct {
		MayApprove bool `json:"may_approve"`
		SelfReview bool `json:"self_review"`
	} `json:"decision"`
}

// reviewRequest follows docs/api-execution.md, 8.1 (stage S3): the request
// beside the approved revision and what is live now, and a fresh review
// token that records the comparison's fingerprint.
func (s *Server) reviewRequest(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.approvals == nil {
		return errNoApprovals
	}
	ctx := r.Context()
	cur, err := s.decision(r, sc)
	if err != nil {
		return err
	}
	if err := s.maySeeReview(ctx, sc, cur); err != nil {
		return err
	}
	rv, worked, err := s.issueReview(ctx, sc, cur)
	if err != nil {
		return approvalError(err)
	}
	out := reviewOut{ReviewToken: rv.Token, ExpiresAt: rv.ExpiresAt, reviewShown: worked.shown,
		NotBound: notBoundSentence, NotEvaluated: notEvaluatedSentence, NotUndone: notUndoneSentence}
	last, err := s.approvals.LastSyncOf(ctx, sc.project, cur.TaskID)
	if err != nil {
		return err
	}
	out.AsOfSync.Commit, out.AsOfSync.SyncedAt, out.AsOfSync.Complete = last.Commit, last.SyncedAt, last.Commit != "" && last.Inputs == last.Commit
	out.Candidate = reviewRef{ApprovalID: cur.ID, Commit: cur.Commit, TaskVersion: cur.TaskVersion, Role: cur.Role,
		AuthorFromGit: s.authorOf(ctx, sc.project, cur.TaskID, cur.Commit)}
	out.Actual.Commit, out.Actual.BindingMatchesCandidate = last.Inputs, rv.LiveMatches
	if last.Commit != "" && cur.Commit != "" && last.Commit != cur.Commit {
		// What is live is as of mangest's last sync, never a
		// fetch of its own.
		at := "an unknown time"
		if last.SyncedAt != nil {
			at = last.SyncedAt.UTC().Format("2006-01-02 15:04 UTC")
		}
		msg := fmt.Sprintf("As of the last sync at %s, Git has newer commits (%.12s); they do not change what this request runs.", at, last.Commit)
		if !out.AsOfSync.Complete {
			msg += " That sync did not finish reading its files."
		}
		out.NewerCommits = &reviewNewer{Commit: last.Commit, SyncedAt: last.SyncedAt, Complete: out.AsOfSync.Complete, Message: msg}
	}
	if out.Decision.MayApprove, err = s.mayApproveNow(ctx, sc, cur); err != nil {
		return err
	}
	if out.Decision.MayApprove {
		if out.Decision.SelfReview, err = s.conflicted(ctx, sc, cur); err != nil {
			return err
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
	return nil
}

// nameEnvironments puts environment names in place of the ids of each
// target's environment field.
func (s *Server) nameEnvironments(ctx context.Context, project int64, targets []revisions.Target) error {
	if s.projects == nil {
		return nil
	}
	envs, err := s.projects.Environments(ctx, project)
	if err != nil {
		return err
	}
	byID := map[string]string{}
	for _, e := range envs {
		byID[fmt.Sprint(e.ID)] = e.Name
	}
	for i := range targets {
		for j, f := range targets[i].Fields {
			if f.Field != "environment" {
				continue
			}
			if n, ok := byID[f.Baseline]; ok {
				targets[i].Fields[j].Baseline = n
			}
			if n, ok := byID[f.Candidate]; ok {
				targets[i].Fields[j].Candidate = n
			}
			if n, ok := byID[f.Actual]; ok {
				targets[i].Fields[j].Actual = n
			}
		}
	}
	return nil
}

type revokeOut struct {
	Approval    approvals.Approval     `json:"approval"`
	StartedRuns []approvals.StartedRun `json:"started_runs"`
}

// revokeRequest follows docs/api-execution.md, 8.3: an admin withdraws an
// approved request. Runs already handed to Ansible are listed, not stopped.
func (s *Server) revokeRequest(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.approvals == nil {
		return errNoApprovals
	}
	ctx := r.Context()
	cur, err := s.decision(r, sc)
	if err != nil {
		return err
	}
	fields, err := decodeObject(w, r, "note")
	if err != nil {
		return err
	}
	var note string
	if _, err := fields.take("note", &note); err != nil {
		return err
	}
	if n := utf8.RuneCountInString(strings.TrimSpace(note)); n == 0 || n > maxNote {
		return validationError("note", fmt.Sprintf("Say in 1 to %d characters why the approval is revoked.", maxNote))
	}
	app, started, err := s.approvals.Revoke(ctx, sc.project, cur.ID, sc.person.ID, sc.person.DisplayName, note,
		func(ctx context.Context, tx *sql.Tx, app approvals.Approval) error {
			if s.schedules == nil {
				return nil
			}
			return s.schedules.RevokedIn(ctx, tx, sc.project, app.ID)
		})
	if err != nil {
		return approvalError(err)
	}
	writeJSON(w, http.StatusOK, revokeOut{Approval: app, StartedRuns: started})
	return nil
}

// eligibleApprovers counts the people who could approve app now (8.4):
// each passes may_decide as they would see it. mangest never loosens the
// rule when it is 0.
func (s *Server) eligibleApprovers(ctx context.Context, project int64, app approvals.Approval) (int, error) {
	ids, err := s.approvals.ActivePeople(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, id := range ids {
		person, err := s.access.Person(ctx, id)
		if errors.Is(err, access.ErrNoPerson) {
			continue
		}
		if err != nil {
			return 0, err
		}
		role, err := s.access.Role(ctx, person, project)
		if err != nil {
			return 0, err
		}
		if role < access.Operator {
			continue
		}
		ok, err := s.mayApproveNow(ctx, scope{project: project, person: person, role: role}, app)
		if err != nil {
			return 0, err
		}
		if ok {
			n++
		}
	}
	return n, nil
}

type queueItem struct {
	Kind              string     `json:"kind"`
	ScheduleID        *int64     `json:"schedule_id"`
	ApprovalID        *int64     `json:"approval_id"`
	TaskID            int64      `json:"task_id"`
	TaskName          string     `json:"task_name"`
	Reason            string     `json:"reason"`
	Message           string     `json:"message"`
	Since             *time.Time `json:"since"`
	MaySeeDetails     bool       `json:"may_see_details"`
	EligibleApprovers *int       `json:"eligible_approvers"`
	Summary           string     `json:"summary"`
	Servers           []string   `json:"servers"`
}

type queueOut struct {
	Items []queueItem `json:"items"`
}

// reviewQueue follows docs/api-execution.md, 8.4: pending requests and
// candidates, and held schedules, with server names only for who may see
// them; others get counts.
func (s *Server) reviewQueue(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.approvals == nil {
		return errNoApprovals
	}
	ctx := r.Context()
	out := queueOut{Items: []queueItem{}}
	pending, err := s.approvals.List(ctx, sc.project, approvals.StatusPending)
	if err != nil {
		return approvalError(err)
	}
	waiting := map[int64]bool{}
	for _, app := range pending {
		item := queueItem{Kind: "request", TaskID: app.TaskID, TaskName: app.TaskName, Reason: "awaiting_approval",
			Message: "Waits for someone who may approve it.", ScheduleID: app.ScheduleID, Servers: []string{}}
		if app.Role == approvals.RoleCandidate {
			item.Kind, item.Reason, item.Message = "candidate", "newer_content", "Newer content waits for review; the approved revision keeps running."
		}
		appID, since := app.ID, app.CreatedAt
		item.ApprovalID, item.Since = &appID, &since
		if app.ScheduleID != nil {
			waiting[*app.ScheduleID] = true
		}
		n, err := s.eligibleApprovers(ctx, sc.project, app)
		if err != nil {
			return err
		}
		item.EligibleApprovers = &n
		if n == 0 {
			item.Message += " Nobody who may approve it is left; mangest does not loosen the rule, so give someone the right."
		}
		if err := s.maySeeReview(ctx, sc, app); err == nil {
			item.MaySeeDetails, item.Servers = true, app.ServerNames
		} else if !errors.Is(err, errReviewForbidden) {
			return err
		}
		if item.Summary, err = s.serverSummary(ctx, sc.project, app.ServerIDs); err != nil {
			return err
		}
		out.Items = append(out.Items, item)
	}
	if s.schedules != nil {
		list, err := s.schedules.ListByProject(ctx, sc.project)
		if err != nil {
			return scheduleError(err)
		}
		for _, sch := range list {
			if sch.HoldReason == "" || (sch.HoldReason == schedules.HoldAwaiting && waiting[sch.ID]) {
				continue
			}
			schID, since := sch.ID, sch.UpdatedAt
			item := queueItem{Kind: "held_schedule", ScheduleID: &schID, TaskID: sch.TaskID, TaskName: sch.TaskName, Reason: sch.HoldReason,
				Message: sch.HoldMessage, Since: &since, Servers: []string{}}
			probe := approvals.Approval{ProjectID: sc.project, TaskID: sch.TaskID, ServerIDs: sch.ServerIDs}
			if sc.role >= access.Admin || s.mayDecide(ctx, sc, probe) == nil {
				item.MaySeeDetails = true
				for _, id := range sch.ServerIDs {
					if srv, err := s.servers.Get(ctx, sc.project, id); err == nil {
						item.Servers = append(item.Servers, srv.Name)
					}
				}
			}
			if item.Summary, err = s.serverSummary(ctx, sc.project, sch.ServerIDs); err != nil {
				return err
			}
			out.Items = append(out.Items, item)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
	return nil
}

// serverSummary counts servers by environment, with no server's name:
// "2 servers in Production".
func (s *Server) serverSummary(ctx context.Context, project int64, ids []int64) (string, error) {
	if s.servers == nil {
		return fmt.Sprintf("%d servers", len(ids)), nil
	}
	count := map[string]int{}
	var order []string
	for _, id := range ids {
		env := "an unknown environment"
		if srv, err := s.servers.Get(ctx, project, id); err == nil {
			env = srv.Environment.Name
		}
		if !slices.Contains(order, env) {
			order = append(order, env)
		}
		count[env]++
	}
	parts := make([]string, 0, len(order))
	for _, env := range order {
		word := "servers"
		if count[env] == 1 {
			word = "server"
		}
		parts = append(parts, fmt.Sprintf("%d %s in %s", count[env], word, env))
	}
	return strings.Join(parts, ", "), nil
}
