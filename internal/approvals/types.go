package approvals

import (
	"errors"
	"fmt"
	"time"

	"mangest/internal/revisions"
)

const (
	StatusPending   = "pending"
	StatusApproved  = "approved"
	StatusRejected  = "rejected"
	StatusCancelled = "cancelled"
	StatusExpired   = "expired"

	KindRun      = "run"
	KindSchedule = "schedule"

	// Lifetime is how long a request waits for a decision (D3).
	Lifetime = 24 * time.Hour
)

var (
	ErrNotFound     = errors.New("approvals: not found")
	ErrNotPending   = errors.New("approvals: request is no longer pending")
	ErrSelfApproval = errors.New("approvals: the asker, or the saver of the version, cannot approve the request")
	// ErrChangedTarget means the approver changed a server, followed file
	// or credential the schedule's request runs with, after the schedule's
	// last independent approval (docs/api-execution.md, 23): they may
	// approve it only as a self-review, where that is allowed.
	ErrChangedTarget = errors.New("approvals: the approver changed what the request runs on since its last independent approval")
)

// NotPendingError is ErrNotPending with the request's status now.
type NotPendingError struct{ Status string }

func (e *NotPendingError) Error() string {
	return "approvals: request is " + e.Status + ", not pending"
}
func (e *NotPendingError) Is(target error) bool { return target == ErrNotPending }

// TaskChangedError means the task has a newer version than the one the
// request was made for. Version is the task's version now.
type TaskChangedError struct{ Version int64 }

func (e *TaskChangedError) Error() string {
	return fmt.Sprintf("approvals: the task is at version %d, not the one asked for", e.Version)
}

// Approval is the approval object of docs/api-slice-7.md.
type Approval struct {
	ID                 int64          `json:"id"`
	ProjectID          int64          `json:"project_id"`
	Kind               string         `json:"kind"`
	TaskID             int64          `json:"task_id"`
	TaskName           string         `json:"task_name"`
	TaskVersion        *int64         `json:"task_version"`
	CurrentTaskVersion int64          `json:"current_task_version"`
	ScheduleID         *int64         `json:"schedule_id"`
	ScheduleName       string         `json:"schedule_name"`
	ServerIDs          []int64        `json:"server_ids"`
	ServerNames        []string       `json:"server_names"`
	Values             map[string]any `json:"values"`
	DryRun             bool           `json:"dry_run"`
	ShowDiff           bool           `json:"show_diff"`
	UseLastCommit      bool           `json:"use_last_commit"`
	// Commit is the commit mangest had for the task's repository when the
	// request was made, shown to the approver; nothing is pinned to it (D9).
	Commit        string     `json:"commit"`
	Status        string     `json:"status"`
	RequestedBy   int64      `json:"requested_by"`
	RequesterName string     `json:"requester_name"`
	CreatedAt     time.Time  `json:"created_at"`
	ExpiresAt     time.Time  `json:"expires_at"`
	DecidedBy     *int64     `json:"decided_by"`
	DeciderName   string     `json:"decider_name"`
	DecidedAt     *time.Time `json:"decided_at"`
	Note          string     `json:"note"`
	RunID         *int64     `json:"run_id"`
	// MayDecide is worked out for the caller by the API: whether they could
	// approve the request now (docs/api-slice-7.md, "may_decide").
	MayDecide bool `json:"may_decide"`
	// Role, Revision, BindingSummary and SupersededBy are of
	// docs/api-execution.md, section 9.
	Role           string              `json:"role"`
	Revision       Revision            `json:"revision"`
	BindingSummary []revisions.Summary `json:"binding_summary"`
	SupersededBy   *int64              `json:"superseded_by"`
	// Independent is false for an approval its asker or the saver of its
	// task version gave as a self-review (docs/api-execution.md, 19). It
	// never stands in for a second person's approval.
	Independent bool       `json:"independent"`
	RevokedBy   *int64     `json:"revoked_by"`
	RevokerName string     `json:"revoker_name"`
	RevokedAt   *time.Time `json:"revoked_at"`
	RevokeNote  string     `json:"revoke_note"`
	// EligibleApprovers is worked out by the API for a pending request: how
	// many people could approve it now (section 8.4). Null otherwise.
	EligibleApprovers *int `json:"eligible_approvers"`

	// savedBy is the person who saved the task version the request is for,
	// task_versions.saved_by; 0 when mangest saved it or it is unknown.
	savedBy int64
	// The revision, internal: never returned.
	snapshotID, inventorySnapshotID int64
	bindingJSON, bindingKey         string
	// LaunchClaim is the claim of the launch hold ClaimApprove took for a
	// run, "" otherwise. Internal.
	LaunchClaim string `json:"-"`
}

// Revision is what a request is bound to (docs/api-execution.md, section
// 9). Files is kept, released, missing, damaged, or none for a request
// made before bound execution.
type Revision struct {
	Commit         string                    `json:"commit"`
	TaskVersion    *int64                    `json:"task_version"`
	Files          string                    `json:"files"`
	OtherInventory *revisions.OtherInventory `json:"other_inventory"`
}

// Bound reports whether the request covers a revision.
func (a Approval) Bound() bool { return a.snapshotID != 0 && a.bindingKey != "" }

// SnapshotIDs are the request's snapshots: its repository's, and the other
// repository's followed file's, 0 when none.
func (a Approval) SnapshotIDs() (int64, int64) { return a.snapshotID, a.inventorySnapshotID }

// BindingInput is what the request's binding was read for, to read it
// again from the live rows.
func (a Approval) BindingInput(repository int64) revisions.Input {
	in := revisions.Input{ProjectID: a.ProjectID, TaskID: a.TaskID, RepositoryID: repository, ServerIDs: a.ServerIDs,
		Values: a.Values, DryRun: a.DryRun, ShowDiff: a.ShowDiff, ValueCredentials: revisions.ValueCredentialsOf(a.bindingJSON)}
	if a.TaskVersion != nil {
		in.TaskVersion = *a.TaskVersion
	}
	return in
}

// BindingJSON is binding_json, internal.
func (a Approval) BindingJSON() string { return a.bindingJSON }

// Bound is a revision captured for a request before the transaction that
// records it (docs/api-execution.md, 4.2): its snapshots, each held by a
// capture hold, and its binding.
type Bound struct {
	Binding   revisions.Binding
	Snapshot  revisions.Hold
	Inventory *revisions.Hold
}

// RoleCandidate and RoleRequest are the roles of a request.
const (
	RoleRequest   = "request"
	RoleCandidate = "candidate"
	StatusRevoked = "revoked"
)

// ErrUnbound means a request covers no revision, so it can never start a
// run: one made before bound execution, or by a path that did not capture
// one. It is revision_unavailable, fail closed.
var ErrUnbound = errors.New("approvals: the request covers no revision")

// Pinned reports whether the request was made for the task's version now.
func (a Approval) Pinned() bool {
	return a.TaskVersion != nil && *a.TaskVersion == a.CurrentTaskVersion
}

// SelfApproval reports whether person may not approve the request because
// it is their own (D12, docs/api-slice-7.md, "Who may approve", step 2):
// they asked for it, or they saved the task version it is for. Only the
// saver of that one version is refused, so no third person is ever needed.
func (a Approval) SelfApproval(person int64) bool {
	return person != 0 && (a.RequestedBy == person || a.savedBy == person)
}

// Input is what a request holds. ScheduleID is 0 for KindRun.
type Input struct {
	Kind          string
	TaskID        int64
	TaskVersion   int64
	ScheduleID    int64
	ServerIDs     []int64
	Values        map[string]any
	DryRun        bool
	ShowDiff      bool
	UseLastCommit bool
	RequestedBy   int64
	RequesterName string
	// Bound is the revision captured for the request. Without it the
	// request covers none and can never be approved into a run.
	Bound *Bound
	// Role is RoleRequest, or RoleCandidate for newer content on a
	// schedule that has a revision in force.
	Role string
}
