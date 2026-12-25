package approvals

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"mangest/internal/audit"
	"mangest/internal/revisions"
)

// Review policy and the review token (docs/api-execution.md, 8.1 to 8.3,
// 13 and 19).

// ReviewLifetime is how long a review token stays good (O7, proposed).
const ReviewLifetime = 15 * time.Minute

// The revision roles of a bound run.
const (
	RunApproved  = "approved"
	RunCandidate = "candidate"
	RunFallback  = "fallback"
)

var (
	// ErrUnknownNotAccepted is review_unknown_not_accepted: the review had
	// unknown rows and the approver did not accept them.
	ErrUnknownNotAccepted = errors.New("approvals: the review has unknown impact the approver did not accept")
	// ErrIndependentReviewRequired means a self-reviewed approval was asked
	// to start a run where an environment now needs a second person.
	ErrIndependentReviewRequired = errors.New("approvals: a self-review does not cover an environment that needs a second person")
	// ErrOutcomePending means the revision in force is a promoted candidate,
	// a fallback, or an approval not verified yet whose last start has not
	// ended, or whose end has not
	// been taken into account yet: no second start until it is.
	ErrOutcomePending = errors.New("approvals: the outcome of the revision's last start is not known yet")
)

// StaleReviewError is review_stale: the token is unknown, expired, another
// person's, or the baseline or the live binding moved since it was issued.
type StaleReviewError struct{ Why string }

func (e *StaleReviewError) Error() string { return "approvals: the review is stale: " + e.Why }

// Review is what approve sends back from its approver's review. ImpactKey
// is not sent by the approver: the API works the comparison out again just
// before the claim, and the claim compares it with the one the review
// showed (stage S3).
type Review struct {
	Token         string
	AcceptUnknown bool
	ImpactKey     string
}

// ReviewImpact is what a review's comparison was worked out from, and its
// internal fingerprint: the baseline and the live binding key it read, the
// fingerprint of what it showed, and how many of its items mangest could
// not compare (docs/api-execution.md, 8.1, stage S3).
type ReviewImpact struct {
	BaselineID *int64
	LiveKey    string
	Key        string
	Unknown    int
}

// ErrReviewMoved means the baseline or the live binding moved between the
// comparison and the token's record: work the comparison out again.
var ErrReviewMoved = errors.New("approvals: what the review compared moved while it was made")

// IssuedReview is a review token and what the review compares, as it was
// when the token was issued. Live is nil when the live binding could not be
// read at all (the repository is gone).
type IssuedReview struct {
	Token       string
	ExpiresAt   time.Time
	BaselineID  *int64
	LiveMatches bool
	Live        *revisions.Binding
}

// ReviewInputs reads what a review of app compares now: the baseline (the
// schedule's revision in force, when it is another approval), and the live
// binding with its key ("" and nil when it cannot be read).
func (s *Service) ReviewInputs(ctx context.Context, app Approval) (*int64, *revisions.Binding, string, error) {
	base, err := baselineIn(ctx, s.db, app)
	if err != nil {
		return nil, nil, "", err
	}
	live, key, err := liveIn(ctx, s.db, app)
	if err != nil {
		return nil, nil, "", err
	}
	return ptr(base), live, key, nil
}

// PreviousApproval is the approval a schedule's request is shown beside
// when no revision is in force: the latest earlier bound approval of the
// same schedule that was approved, revoked included. Its binding is still
// on its row; its files may be gone. ok is false when there is none.
func (s *Service) PreviousApproval(ctx context.Context, app Approval) (Approval, bool, error) {
	if app.Kind != KindSchedule || app.ScheduleID == nil {
		return Approval{}, false, nil
	}
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT id FROM run_approvals WHERE project_id = ? AND schedule_id = ? AND id < ?
		AND status IN ('approved', 'revoked') AND binding_json <> '' ORDER BY id DESC LIMIT 1`, app.ProjectID, *app.ScheduleID, app.ID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return Approval{}, false, nil
	}
	if err != nil {
		return Approval{}, false, fmt.Errorf("approvals: read the previous approval of request %d: %w", app.ID, err)
	}
	prev, err := s.Get(ctx, app.ProjectID, id)
	if err != nil {
		return Approval{}, false, err
	}
	return prev, true, nil
}

// IssueReview records a fresh review token of app for viewer: the baseline
// (the schedule's revision in force, when it is another approval) and the
// key of the live binding now. The token is random, not a digest, and is
// stored server-side; expired tokens are deleted on the way.
//
// With imp, the token also records the comparison's fingerprint and its
// count of unknowns; imp's baseline and live key must still be the ones
// read here, or it fails with ErrReviewMoved. Without imp (a caller that
// shows no comparison), the token keeps no fingerprint and counts a
// baseline as unknown: stage S1's rule, which fails closed.
func (s *Service) IssueReview(ctx context.Context, app Approval, viewer int64, imp *ReviewImpact) (IssuedReview, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return IssuedReview{}, fmt.Errorf("approvals: begin review: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	now := s.now().UTC().Truncate(time.Second)
	if _, err := tx.ExecContext(ctx, `DELETE FROM approval_reviews WHERE expires_at <= ?`, now.Format(time.RFC3339)); err != nil {
		return IssuedReview{}, fmt.Errorf("approvals: drop expired reviews: %w", err)
	}
	base, err := baselineIn(ctx, tx, app)
	if err != nil {
		return IssuedReview{}, err
	}
	live, key, err := liveIn(ctx, tx, app)
	if err != nil {
		return IssuedReview{}, err
	}
	out := IssuedReview{Token: newReviewToken(), ExpiresAt: now.Add(ReviewLifetime), BaselineID: ptr(base), Live: live,
		LiveMatches: key != "" && key == app.bindingKey}
	impactKey, unknown := "", 0
	if base.Valid {
		unknown = 1
	}
	if imp != nil {
		if (imp.BaselineID == nil) != !base.Valid || (imp.BaselineID != nil && *imp.BaselineID != base.Int64) || imp.LiveKey != key {
			return IssuedReview{}, ErrReviewMoved
		}
		impactKey, unknown = imp.Key, imp.Unknown
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO approval_reviews (approval_id, token, viewer_id, baseline_approval_id, live_binding_key,
		impact_key, unknown_count, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, app.ID, out.Token, viewer, base, key, impactKey, unknown,
		now.Format(time.RFC3339), out.ExpiresAt.Format(time.RFC3339)); err != nil {
		return IssuedReview{}, fmt.Errorf("approvals: record review: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return IssuedReview{}, fmt.Errorf("approvals: commit review: %w", err)
	}
	return out, nil
}

func newReviewToken() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return "r_" + base64.RawURLEncoding.EncodeToString(b)
}

// baselineIn is the approval a schedule's request is compared with: the
// schedule's revision in force, unless that is the request itself. None for
// a one-off run.
func baselineIn(ctx context.Context, q revisions.Querier, app Approval) (sql.NullInt64, error) {
	var base sql.NullInt64
	if app.Kind != KindSchedule || app.ScheduleID == nil {
		return base, nil
	}
	err := q.QueryRowContext(ctx, `SELECT in_force_approval_id FROM task_schedules WHERE project_id = ? AND id = ?`,
		app.ProjectID, *app.ScheduleID).Scan(&base)
	if errors.Is(err, sql.ErrNoRows) {
		return sql.NullInt64{}, nil
	}
	if err != nil {
		return base, fmt.Errorf("approvals: read the baseline of request %d: %w", app.ID, err)
	}
	if base.Valid && base.Int64 == app.ID {
		return sql.NullInt64{}, nil
	}
	return base, nil
}

// liveIn reads app's binding from the live rows: the binding, and its key,
// "" when it cannot be read. A drifted binding still has a key.
func liveIn(ctx context.Context, q revisions.Querier, app Approval) (*revisions.Binding, string, error) {
	repo, err := repositoryOf(ctx, q, app.ProjectID, app.TaskID)
	if err != nil {
		return nil, "", err
	}
	b, err := revisions.Read(ctx, q, app.BindingInput(repo), false)
	var de *revisions.DriftError
	switch {
	case errors.As(err, &de):
		return &b, b.Key, nil
	case errors.Is(err, revisions.ErrUnavailable):
		return nil, "", nil
	case err != nil:
		return nil, "", err
	}
	return &b, b.Key, nil
}

// checkReviewIn is the review check of approve, inside its claim (M8): the
// token is this approver's, for this request, not expired, and neither the
// baseline nor the live binding moved since it was issued, nor the
// comparison the review showed (S3). Unknown impact must be accepted.
func (s *Service) checkReviewIn(ctx context.Context, tx *sql.Tx, app Approval, approver int64, r Review) error {
	if strings.TrimSpace(r.Token) == "" {
		return &StaleReviewError{Why: "no token"}
	}
	var (
		viewer                  int64
		base                    sql.NullInt64
		key, expires, impactKey string
		unknown                 int
	)
	err := tx.QueryRowContext(ctx, `SELECT viewer_id, baseline_approval_id, live_binding_key, expires_at, impact_key, unknown_count
		FROM approval_reviews WHERE token = ? AND approval_id = ?`, r.Token, app.ID).Scan(&viewer, &base, &key, &expires, &impactKey, &unknown)
	if errors.Is(err, sql.ErrNoRows) {
		return &StaleReviewError{Why: "unknown token"}
	}
	if err != nil {
		return fmt.Errorf("approvals: read review: %w", err)
	}
	if viewer != approver {
		return &StaleReviewError{Why: "another person's review"}
	}
	if expires <= s.now().UTC().Format(time.RFC3339) {
		return &StaleReviewError{Why: "expired"}
	}
	now, err := baselineIn(ctx, tx, app)
	if err != nil {
		return err
	}
	if now != base {
		return &StaleReviewError{Why: "the baseline moved"}
	}
	_, liveKey, err := liveIn(ctx, tx, app)
	if err != nil {
		return err
	}
	if liveKey != key {
		return &StaleReviewError{Why: "the live servers or settings moved"}
	}
	// The fingerprints are internal hex strings of the same length; a plain
	// comparison is enough, as neither is a secret.
	if r.ImpactKey != impactKey {
		return &StaleReviewError{Why: "what the review compared changed"}
	}
	if unknown > 0 && !r.AcceptUnknown {
		return ErrUnknownNotAccepted
	}
	return nil
}

// SelfReviewAllowed reports whether app may be approved by its asker or the
// saver of its version: every one of its servers that is in an environment
// requiring approval is in one whose review_by is self, and there is at
// least one (docs/api-execution.md, 19).
func (s *Service) SelfReviewAllowed(ctx context.Context, app Approval) (bool, error) {
	return s.selfReviewAllowedIn(ctx, s.db, app)
}

func (s *Service) selfReviewAllowedIn(ctx context.Context, q revisions.Querier, app Approval) (bool, error) {
	if !s.selfReviewOn {
		return false, nil
	}
	var guarded, notSelf int
	err := q.QueryRowContext(ctx, `SELECT count(*), COALESCE(sum(CASE WHEN e.review_by = 'self' THEN 0 ELSE 1 END), 0)
		FROM servers srv JOIN environments e ON e.project_id = srv.project_id AND e.id = srv.environment_id
		WHERE srv.project_id = ? AND e.protected = 1 AND e.require_approval = 1
		AND srv.id IN (SELECT value FROM json_each(?))`, app.ProjectID, serverIDsJSON(app.ServerIDs)).Scan(&guarded, &notSelf)
	if err != nil {
		return false, fmt.Errorf("approvals: read the review policy of request %d: %w", app.ID, err)
	}
	return guarded > 0 && notSelf == 0, nil
}

// SelfReviewAllowedIn is SelfReviewAllowed read through q, such as the
// transaction of a sweep.
func (s *Service) SelfReviewAllowedIn(ctx context.Context, q revisions.Querier, app Approval) (bool, error) {
	return s.selfReviewAllowedIn(ctx, q, app)
}

// GetIn reads request id of project through q, with no expiry and no
// server names.
func (s *Service) GetIn(ctx context.Context, q Querier, project, id int64) (Approval, error) {
	return scanApproval(q.QueryRowContext(ctx, selectCols+` WHERE a.project_id = ? AND a.id = ?`, project, id))
}

// AllowSelfReview lets environments whose review_by is self allow
// self-review (docs/api-execution.md, 19). Off, the default, self-review is
// locked off whatever the environments say: a host-side lock on the second
// person's approval that no API call changes. Only whoever runs mangest
// turns it on (mangest --allow-self-review).
func (s *Service) AllowSelfReview(on bool) { s.selfReviewOn = on }

// SelfReviewOff reports the host-side lock.
func (s *Service) SelfReviewOff() bool { return !s.selfReviewOn }

func serverIDsJSON(ids []int64) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = fmt.Sprint(id)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

// checkIndependenceIn refuses a self-reviewed approval once an environment
// it runs in needs a second person: a self-review never stands in for one.
func (s *Service) checkIndependenceIn(ctx context.Context, q revisions.Querier, app Approval) error {
	if app.Independent {
		return nil
	}
	ok, err := s.selfReviewAllowedIn(ctx, q, app)
	if err != nil {
		return err
	}
	if !ok {
		return ErrIndependentReviewRequired
	}
	return nil
}

// ChangedTarget reports whether person changed, or caused mangest to
// change, a server, followed file or credential that schedule request app
// runs with, after the schedule's last independent approval
// (docs/api-execution.md, 23). Such a person may approve app only as a
// self-review, where that is allowed. A one-off run's request has no such
// window and is never conflicted this way.
func (s *Service) ChangedTarget(ctx context.Context, app Approval, person int64) (bool, error) {
	return changedTargetIn(ctx, s.db, app, person)
}

// changedTargetIn is ChangedTarget read through q, such as the claim's
// write transaction.
//
// The window is per subject. It starts after the target_change_mark of the
// schedule's last independent approval (approved, or approved and since
// revoked) whose binding named that subject: that approval reviewed every
// change to it before. A self-review starts no window, so it never clears
// its own approver's change. For a subject no independent approval named
// (none yet, or it joined the schedule since), the window starts at the
// schedule's first request: a change before the schedule needed approval
// did not retarget it. A request made since, for whatever reason and by
// whomever, moves none.
//
// A bound request whose binding cannot be read leaves everyone out: who
// changed what it runs on cannot be told (fail closed). An unbound one is
// refused by the claim as unbound.
func changedTargetIn(ctx context.Context, q revisions.Querier, app Approval, person int64) (bool, error) {
	if person == 0 || app.Kind != KindSchedule || app.ScheduleID == nil || !app.Bound() {
		return false, nil
	}
	subj, err := revisions.SubjectsOf(app.bindingJSON)
	if err != nil {
		return true, nil
	}
	type subject struct {
		kind string
		id   int64
	}
	// The first request's own mark, which its approval did not overwrite.
	// A mark that is missing counts as 0: the whole record, which fails
	// closed.
	var first int64
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(min(COALESCE(request_change_mark, 0)), 0) FROM run_approvals
		WHERE project_id = ? AND schedule_id = ?`, app.ProjectID, *app.ScheduleID).Scan(&first); err != nil {
		return false, fmt.Errorf("approvals: the review window of request %d: %w", app.ID, err)
	}
	since := map[subject]int64{}
	for kind, ids := range map[string][]int64{"server": subj.Servers, "inventory_source": subj.Sources, "credential": subj.Credentials} {
		for _, id := range ids {
			since[subject{kind, id}] = first
		}
	}
	if len(since) == 0 {
		return false, nil
	}
	// The latest independent approval that named a subject comes first, so
	// its mark is the subject's window start. It is never later than the
	// mark of the schedule's last independent approval.
	named := map[subject]bool{}
	if err := windowsIn(ctx, q, app, func(covered revisions.Subjects, mark int64) bool {
		for k := range since {
			if !named[k] && covered.Has(k.kind, k.id) {
				named[k] = true
				since[k] = mark
			}
		}
		return len(named) < len(since)
	}); err != nil {
		return false, err
	}
	from := first
	for _, v := range since {
		from = min(from, v)
	}
	rows, err := q.QueryContext(ctx, `SELECT id, subject_type, subject_id FROM target_changes
		WHERE project_id = ? AND id > ? AND changed_by = ? AND subject_type IN ('server', 'inventory_source', 'credential')`,
		app.ProjectID, from, person)
	if err != nil {
		return false, fmt.Errorf("approvals: who changed the targets of request %d: %w", app.ID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var k subject
		if err := rows.Scan(&id, &k.kind, &k.id); err != nil {
			return false, fmt.Errorf("approvals: who changed the targets of request %d: %w", app.ID, err)
		}
		if s, ok := since[k]; ok && id > s {
			return true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("approvals: who changed the targets of request %d: %w", app.ID, err)
	}
	return false, nil
}

// windowsIn calls each with the subjects and the mark of the schedule's
// independent approvals other than app, the latest first, until each
// returns false. An approval whose binding cannot be read named nothing
// (fail closed).
func windowsIn(ctx context.Context, q revisions.Querier, app Approval, each func(revisions.Subjects, int64) bool) error {
	rows, err := q.QueryContext(ctx, `SELECT COALESCE(target_change_mark, 0), COALESCE(binding_json, '') FROM run_approvals
		WHERE project_id = ? AND schedule_id = ? AND id <> ? AND status IN ('approved', 'revoked') AND independent = 1
		ORDER BY COALESCE(target_change_mark, 0) DESC, id DESC`, app.ProjectID, *app.ScheduleID, app.ID)
	if err != nil {
		return fmt.Errorf("approvals: the review windows of request %d: %w", app.ID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var mark int64
		var bound string
		if err := rows.Scan(&mark, &bound); err != nil {
			return fmt.Errorf("approvals: the review windows of request %d: %w", app.ID, err)
		}
		covered, err := revisions.SubjectsOf(bound)
		if err != nil {
			continue
		}
		if !each(covered, mark) {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("approvals: the review windows of request %d: %w", app.ID, err)
	}
	return nil
}

// StartedRun is a run already handed to Ansible under a revoked approval.
type StartedRun struct {
	RunID  int64  `json:"run_id"`
	Status string `json:"status"`
}

// Revoke withdraws an approved request (docs/api-execution.md, 8.3): only
// an approved one; a pending one is rejected instead. In the same
// transaction, then lets the schedules that run it let go of it. It never
// stops a run already handed to Ansible: those still running are returned.
func (s *Service) Revoke(ctx context.Context, project, id, actorID int64, actorName, note string,
	then func(ctx context.Context, tx *sql.Tx, app Approval) error) (Approval, []StartedRun, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Approval{}, nil, fmt.Errorf("approvals: begin revoke: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.expireIn(ctx, tx); err != nil {
		return Approval{}, nil, err
	}
	cur, err := scanApproval(tx.QueryRowContext(ctx, selectCols+` WHERE a.project_id = ? AND a.id = ?`, project, id))
	if err != nil {
		return Approval{}, nil, err
	}
	if cur.Status != StatusApproved {
		return Approval{}, nil, &NotPendingError{Status: cur.Status}
	}
	now := s.now().UTC().Truncate(time.Second)
	res, err := tx.ExecContext(ctx, `UPDATE run_approvals SET status = 'revoked', revoked_by = ?, revoker_name = ?, revoked_at = ?, revoke_note = ?
		WHERE id = ? AND status = 'approved'`, actorID, actorName, now.Format(time.RFC3339), strings.TrimSpace(note), id)
	if err != nil {
		return Approval{}, nil, fmt.Errorf("approvals: revoke %d: %w", id, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Approval{}, nil, ErrNotPending
	}
	if then != nil {
		cur.Status = StatusRevoked
		if err := then(ctx, tx, cur); err != nil {
			return Approval{}, nil, err
		}
	}
	started := []StartedRun{}
	rows, err := tx.QueryContext(ctx, `SELECT id, status FROM runs WHERE approval_id = ? AND handed_at IS NOT NULL AND status = 'running' ORDER BY id`, id)
	if err != nil {
		return Approval{}, nil, fmt.Errorf("approvals: runs of %d: %w", id, err)
	}
	for rows.Next() {
		var r StartedRun
		if err := rows.Scan(&r.RunID, &r.Status); err != nil {
			rows.Close()
			return Approval{}, nil, err
		}
		started = append(started, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Approval{}, nil, err
	}
	ids := make([]int64, len(started))
	for i, r := range started {
		ids[i] = r.RunID
	}
	changes := audit.Changes{"approval_id": [2]any{id, id}, "kind": [2]any{cur.Kind, cur.Kind},
		"status": [2]any{StatusApproved, StatusRevoked}, "note": [2]any{nil, strings.TrimSpace(note)}, "started_runs": [2]any{nil, ids}}
	if cur.ScheduleID != nil {
		changes["schedule_id"] = [2]any{*cur.ScheduleID, *cur.ScheduleID}
	}
	if err := audit.Record(ctx, tx, audit.Event{ProjectID: project, Action: "task.run_approval_revoked", SubjectType: "task",
		SubjectID: cur.TaskID, SubjectName: cur.TaskName, Changes: changes, At: now}); err != nil {
		return Approval{}, nil, err
	}
	if err := tx.Commit(); err != nil {
		return Approval{}, nil, fmt.Errorf("approvals: commit revoke: %w", err)
	}
	s.release(ctx)
	out, err := s.Get(ctx, project, id)
	return out, started, err
}

// scheduleRoleIn is the revision role a start of schedule id under app runs
// as: fallback while the schedule runs its previous verified revision once,
// candidate while a promoted candidate is not verified yet, otherwise
// approved. A candidate or a fallback start waits while an earlier start of
// it has not ended or its end has not been taken into account
// (ErrOutcomePending): its outcome decides what runs next. So does an
// approved start not verified yet, while an earlier one is running or ended
// handed and not succeeded.
func scheduleRoleIn(ctx context.Context, q revisions.Querier, id int64, app Approval) (string, error) {
	var verified, fallback int
	if err := q.QueryRowContext(ctx, `SELECT in_force_verified, running_fallback FROM task_schedules WHERE id = ?`, id).
		Scan(&verified, &fallback); err != nil {
		return "", fmt.Errorf("approvals: read schedule %d: %w", id, err)
	}
	role := RunApproved
	switch {
	case fallback != 0:
		role = RunFallback
	case app.Role == RoleCandidate && verified == 0:
		role = RunCandidate
	}
	if role == RunApproved {
		if verified != 0 {
			return role, nil
		}
		// An approval not verified yet holds its schedule
		// when a start fails after the handoff. A second start while one is
		// running would become the schedule's latest and hide that outcome.
		// A clean failure before the handoff does not wait.
		var open int
		if err := q.QueryRowContext(ctx, `SELECT count(*) FROM runs WHERE approval_id = ? AND revision_role = ?
			AND (status = 'running' OR (handed_at IS NOT NULL AND status <> 'succeeded'))`, app.ID, role).Scan(&open); err != nil {
			return "", fmt.Errorf("approvals: earlier starts of %d: %w", app.ID, err)
		}
		if open > 0 {
			return "", ErrOutcomePending
		}
		return role, nil
	}
	var open int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM runs WHERE approval_id = ? AND revision_role = ? AND status <> 'succeeded'`,
		app.ID, role).Scan(&open); err != nil {
		return "", fmt.Errorf("approvals: earlier starts of %d: %w", app.ID, err)
	}
	if open > 0 {
		return "", ErrOutcomePending
	}
	return role, nil
}

// SuspendsIn reports whether any environment requiring approval among
// serverIDs says suspend while newer content waits for review.
func SuspendsIn(ctx context.Context, q Querier, project int64, serverIDs []int64) (bool, error) {
	var n int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM servers srv
		JOIN environments e ON e.project_id = srv.project_id AND e.id = srv.environment_id
		WHERE srv.project_id = ? AND e.protected = 1 AND e.require_approval = 1 AND e.while_review_pending = 'suspend'
		AND srv.id IN (SELECT value FROM json_each(?))`, project, serverIDsJSON(serverIDs)).Scan(&n); err != nil {
		return false, fmt.Errorf("approvals: read while_review_pending: %w", err)
	}
	return n > 0, nil
}

// Suspends is SuspendsIn read from the database.
func (s *Service) Suspends(ctx context.Context, project int64, serverIDs []int64) (bool, error) {
	return SuspendsIn(ctx, s.db, project, serverIDs)
}

// LastSync is the state of a request's repository as mangest last synced
// it: the commit, the commit of its last complete sync, and when.
type LastSync struct {
	Commit   string
	Inputs   string
	SyncedAt *time.Time
}

// LastSyncOf reads the last sync of the repository of task in project.
func (s *Service) LastSyncOf(ctx context.Context, project, task int64) (LastSync, error) {
	var (
		out    LastSync
		synced sql.NullString
	)
	err := s.db.QueryRowContext(ctx, `SELECT r.commit_hash, r.inputs_commit, r.synced_at FROM tasks t JOIN repositories r ON r.id = t.repository_id
		WHERE t.project_id = ? AND t.id = ?`, project, task).Scan(&out.Commit, &out.Inputs, &synced)
	if errors.Is(err, sql.ErrNoRows) {
		return LastSync{}, nil
	}
	if err != nil {
		return LastSync{}, fmt.Errorf("approvals: last sync of task %d: %w", task, err)
	}
	if synced.Valid && synced.String != "" {
		if t, err := time.Parse(time.RFC3339, synced.String); err == nil {
			out.SyncedAt = &t
		}
	}
	return out, nil
}

// CredentialNames names the credentials ids of project: names only.
func (s *Service) CredentialNames(ctx context.Context, project int64, ids []int64) (map[int64]string, error) {
	out := map[int64]string{}
	for _, id := range ids {
		var name string
		err := s.db.QueryRowContext(ctx, `SELECT name FROM credentials WHERE project_id = ? AND id = ?`, project, id).Scan(&name)
		if errors.Is(err, sql.ErrNoRows) {
			out[id] = "(deleted)"
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("approvals: name credential %d: %w", id, err)
		}
		out[id] = name
	}
	return out, nil
}

// ActivePeople lists the ids of every account that is not disabled, for
// counting who could approve a request.
func (s *Service) ActivePeople(ctx context.Context) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM users WHERE disabled_at IS NULL ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("approvals: list people: %w", err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
