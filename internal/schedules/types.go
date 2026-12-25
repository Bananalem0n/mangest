package schedules

import (
	"context"
	"errors"
	"time"

	"mangest/internal/approvals"
)

var (
	// ErrNotFound means the project has no schedule with the id.
	ErrNotFound = errors.New("schedules: not found")
	// ErrTaskNotFound means the project has no task with the id.
	ErrTaskNotFound = errors.New("schedules: task not found")
	// ErrTaskArchived means the target task is archived and cannot be scheduled.
	ErrTaskArchived = errors.New("schedules: task is archived")
)

// FieldError reports invalid caller input for a schedule field.
type FieldError struct {
	Field   string
	Message string
}

func (e *FieldError) Error() string { return e.Message }

// The approval statuses of a schedule (docs/api-slice-7.md, "Approval of a
// schedule"), besides the request statuses pending, approved and expired.
const (
	ApprovalNotNeeded = "not_needed"
	ApprovalRejected  = "rejected"
)

// Approval is the schedule object's approval: whether a second person
// approved the schedule (D2), and who.
type Approval struct {
	Status      string     `json:"status"`
	ApprovalID  *int64     `json:"approval_id"`
	TaskVersion *int64     `json:"task_version"`
	DecidedBy   *int64     `json:"decided_by"`
	DeciderName *string    `json:"decider_name"`
	DecidedAt   *time.Time `json:"decided_at"`
}

// Schedule is one recurring cron schedule for a task.
type Schedule struct {
	ID             int64          `json:"id"`
	ProjectID      int64          `json:"project_id"`
	TaskID         int64          `json:"task_id"`
	TaskName       string         `json:"task_name"`
	Name           string         `json:"name"`
	CronExpr       string         `json:"cron_expr"`
	TimeZone       string         `json:"time_zone"`
	ServerIDs      []int64        `json:"server_ids"`
	Values         map[string]any `json:"values"`
	DryRun         bool           `json:"dry_run"`
	ShowDiff       bool           `json:"show_diff"`
	UseLastCommit  bool           `json:"use_last_commit"`
	Enabled        bool           `json:"enabled"`
	PausedReason   string         `json:"paused_reason"`
	RunAsUserID    *int64         `json:"run_as_user_id"`
	RunAsName      string         `json:"run_as_name"`
	Approval       Approval       `json:"approval"`
	NextRunAt      *time.Time     `json:"next_run_at"`
	NextRuns       []time.Time    `json:"next_runs"`
	LastRunAt      *time.Time     `json:"last_run_at"`
	LastRunID      *int64         `json:"last_run_id"`
	LastError      string         `json:"last_error"`
	LastSkipAt     *time.Time     `json:"last_skip_at"`
	LastSkipReason string         `json:"last_skip_reason"`
	CreatedBy      *int64         `json:"created_by"`
	CreatedAt      time.Time      `json:"created_at"`
	UpdatedAt      time.Time      `json:"updated_at"`
	// Revision, HoldReason, HoldMessage and NewerContent are of
	// docs/api-execution.md, section 9.
	Revision     RevisionState `json:"revision"`
	HoldReason   string        `json:"hold_reason"`
	HoldMessage  string        `json:"hold_message"`
	NewerContent bool          `json:"newer_content"`

	approvalID      *int64
	inForceID       *int64
	fallbackID      *int64
	inForceVerified bool
	runningFallback bool
	changesServers  bool
	taskVersion     int64
}

// RevisionState is a schedule's revision in force, its candidate and its
// fallback. RunningFallback is true while the fallback is in force for one
// start after a newly approved revision failed before Ansible started
// (docs/api-execution.md, 13); Note then says what that does not do.
type RevisionState struct {
	InForce         *RevisionRef `json:"in_force"`
	Candidate       *RevisionRef `json:"candidate"`
	Fallback        *RevisionRef `json:"fallback"`
	RunningFallback bool         `json:"running_fallback"`
	Note            string       `json:"note,omitempty"`
}

// RevisionRef names an approval and what it covers. Independent is false
// for a revision in force approved as a self-review.
type RevisionRef struct {
	ApprovalID  int64  `json:"approval_id"`
	Status      string `json:"status,omitempty"`
	Commit      string `json:"commit"`
	TaskVersion *int64 `json:"task_version"`
	Verified    *bool  `json:"verified,omitempty"`
	Independent *bool  `json:"independent,omitempty"`
}

// FallbackNote is said wherever a fallback runs (docs/api-execution.md, 13).
const FallbackNote = "This schedule runs its previous approved revision once, because the newly approved one failed before Ansible started. Running the previous revision does not undo what the failed run changed on the servers."

// The hold reasons of docs/api-execution.md, sections 9, 13 and 19.
const (
	HoldLegacy        = "legacy_approval"
	HoldAwaiting      = "awaiting_approval"
	HoldInputsChanged = "inputs_changed"
	HoldUnavailable   = "revision_unavailable"
	// The recovery holds: nothing is asked for automatically; an admin asks
	// for a fresh review (request-review) once the servers are checked.
	HoldCandidateFailed = "candidate_failed"
	HoldUncertain       = "uncertain_state"
	HoldRunStopped      = "run_stopped"
	HoldRevoked         = "revoked"
	HoldIndependent     = "independent_review_required"
	// ApprovalHeld is the approval status of a schedule held for a reason
	// other than waiting for its first approval.
	ApprovalHeld = "held"
)

// HoldMessages are one plain sentence for each hold reason.
var HoldMessages = map[string]string{
	HoldLegacy:          "Held since the upgrade: approvals now cover the exact code and servers. Ask for a fresh review to start it again.",
	HoldAwaiting:        "Waits for a second person to approve what it runs.",
	HoldInputsChanged:   "Held because a server, login, credential or setting it runs with changed after it was approved. A second person has to approve it again.",
	HoldUnavailable:     "Held because mangest's copy of the approved files is gone or changed. Ask for a fresh review.",
	HoldCandidateFailed: "Held because the newly approved revision failed before Ansible started and no previous approved revision could run instead. Running the previous revision would not undo what a failed run changed on the servers. Ask for a fresh review.",
	HoldUncertain:       "Held because a run of the newly approved revision did not succeed after Ansible started, so the servers may be partly changed. Check the servers, then ask for a fresh review.",
	HoldRunStopped:      "Held because someone stopped its run. Check the servers, then ask for a fresh review.",
	HoldRevoked:         "Held because an admin revoked the approval it ran under. Someone has to ask for a fresh review.",
	HoldIndependent:     "Held because it was approved as a self-review and an environment it runs in now needs a second person. Ask for a fresh review.",
}

// RecoveryHold reports whether reason is a hold no start asks a review for
// by itself: only an admin's request-review ends it.
func RecoveryHold(reason string) bool {
	switch reason {
	case HoldCandidateFailed, HoldUncertain, HoldRunStopped, HoldRevoked, HoldIndependent:
		return true
	}
	return false
}

// StoppedAtGuard is the message of a bound run its last guard stopped
// before Ansible started (docs/api-execution.md, 6.4). Such a run was
// never handed: it is a clean failure, not a person's stop.
const StoppedAtGuard = "Stopped before Ansible started: the approval was revoked, the schedule was paused or changed, or the person it runs as may no longer run it, so nothing ran."

// InForceID is the approval the schedule runs under, or 0.
func (sch Schedule) InForceID() int64 {
	if sch.inForceID == nil {
		return 0
	}
	return *sch.inForceID
}

// TaskVersionNow is the task's version now.
func (sch Schedule) TaskVersionNow() int64 { return sch.taskVersion }

// CandidateID is the pending candidate request, or 0.
func (sch Schedule) CandidateID() int64 {
	if sch.Revision.Candidate == nil {
		return 0
	}
	return sch.Revision.Candidate.ApprovalID
}

// Capture captures the revision a request for sch, as it is, would bind,
// before the transaction that records it (docs/api-execution.md, 4.2).
// The API gives it; it returns nil with no error when no request is
// needed.
type Capture func(ctx context.Context, sch Schedule) (*approvals.Bound, error)

// Input creates a new Schedule.
type Input struct {
	Name          string
	CronExpr      string
	TimeZone      string
	ServerIDs     []int64
	Values        map[string]any
	DryRun        bool
	ShowDiff      bool
	UseLastCommit bool
	Enabled       *bool
}

// Change updates an existing Schedule.
type Change struct {
	Name          *string
	CronExpr      *string
	TimeZone      *string
	ServerIDs     *[]int64
	Values        map[string]any
	HasValues     bool
	DryRun        *bool
	ShowDiff      *bool
	UseLastCommit *bool
	Enabled       *bool
}

// PauseError is what a RunnerFunc returns when the person a schedule runs
// as may no longer start it (Q3): the schedule is paused with Reason, one
// plain sentence, and is not tried again until someone turns it on.
type PauseError struct{ Reason string }

func (e *PauseError) Error() string { return e.Reason }

// SkipError is what a RunnerFunc returns when this start does not happen
// but the schedule stays on, such as one waiting for a second person's
// approval: the start is recorded as skipped, with Reason, and is not a
// start that was tried.
type SkipError struct{ Reason string }

func (e *SkipError) Error() string { return e.Reason }

// ErrTurnedOff is what a RunnerFunc returns when the schedule was turned off
// after the look that found it due: the start is neither a skip nor a start
// that was tried, and nothing is recorded (docs/api-slice-7.md, "Each
// start").
var ErrTurnedOff = errors.New("schedules: the schedule was turned off before its start")

// NoMakerReason is why a schedule with no one to run as is paused (Q3):
// nobody runs as "mangest" or as the owner in its place.
const NoMakerReason = "Paused because the person who made this schedule no longer has an account, and a schedule runs only as the person who made it."

// RunnerFunc starts a scheduled task run and returns its created run ID.
type RunnerFunc func(ctx context.Context, sch Schedule) (int64, error)
