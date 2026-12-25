// Package runs runs a playbook from a connected repository against chosen
// servers, and keeps each run's record, output and artifacts.
package runs

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"mangest/internal/ansible"
)

// Run statuses.
const (
	StatusRunning   = "running"
	StatusSucceeded = "succeeded"
	StatusFailed    = "failed"
	StatusCancelled = "cancelled"
	StatusTimedOut  = "timed_out"
)

// Reasons a run ended other than succeeded.
const (
	ReasonServerFailed      = "server_failed"
	ReasonNoServersTargeted = "no_servers_targeted"
	ReasonAnsibleError      = "ansible_error"
	ReasonRestarted         = "restarted"
	ReasonCancelled         = "cancelled"
	ReasonTimedOut          = "timed_out"
)

// Result statuses: one server's part in a run.
const (
	ResultOK          = "ok"
	ResultChanged     = "changed"
	ResultUnreachable = "unreachable"
	ResultFailed      = "failed"
	ResultNotTargeted = "not_targeted"
	// ResultStopped is a server Ansible's summary had not named when the
	// run was cancelled, timed out or cut off by a restart.
	ResultStopped = "stopped"
)

// AllDryNote is the note of a dry run in which no task ran for real
// (docs/api-slice-2.md, "A dry run says what it did").
const AllDryNote = "Dry run: every task ran in dry-run mode. Tasks that run commands are skipped in a dry run, so this is a guide, not a guarantee."

// maxNotedPlaces is how many places a note that mangest cannot tell names.
const maxNotedPlaces = 5

// dryRunNotes are the notes of a dry run that has ended, given the tasks
// that ran for real and the places whose check_mode Ansible can misreport
// (ansible.UntrustedCheckMode). They come before the run's other notes.
func dryRunNotes(ranForReal, untrusted []string) []string {
	var notes []string
	switch n := len(ranForReal); n {
	case 0:
		notes = append(notes, AllDryNote)
	case 1:
		notes = append(notes, "Not a full dry run: 1 task turned dry-run mode off and ran for real, so it may have made changes. It is listed in ran_for_real.")
	default:
		notes = append(notes, fmt.Sprintf("Not a full dry run: %d tasks turned dry-run mode off and ran for real, so they may have made changes. They are listed in ran_for_real.", n))
	}
	if len(untrusted) > 0 {
		shown := untrusted[:min(len(untrusted), maxNotedPlaces)]
		places := strings.Join(shown, ", ")
		if more := len(untrusted) - len(shown); more > 0 {
			places += fmt.Sprintf(" and %d more %s", more, plural(more, "place", "places"))
		}
		notes = append(notes, fmt.Sprintf("mangest cannot tell whether every task ran in dry-run mode: a template or a text value, not a plain true or false, decides whether dry-run mode is on at %s, and Ansible can report such a task as dry when it ran for real. Check what those tasks do before you rely on this dry run.", places))
	}
	return notes
}

// Run is a run record as the API returns it.
type Run struct {
	ID int64 `json:"id"`
	// ProjectID is the project the run belongs to.
	ProjectID    int64   `json:"project_id"`
	RepositoryID int64   `json:"repository_id"`
	Playbook     string  `json:"playbook"`
	ServerIDs    []int64 `json:"server_ids"`
	// Arguments is the arguments object as it was sent.
	Arguments json.RawMessage `json:"arguments"`
	DryRun    bool            `json:"dry_run"`
	// ShowDiff is true when Ansible was given --diff.
	ShowDiff       bool     `json:"show_diff"`
	Tags           []string `json:"tags"`
	SkipTags       []string `json:"skip_tags"`
	TimeoutSeconds int      `json:"timeout_seconds"`
	Status         string   `json:"status"`
	// Reason is nil while the run is running and when it succeeded.
	Reason         *string  `json:"reason"`
	Message        string   `json:"message"`
	Notes          []string `json:"notes"`
	Commit         string   `json:"commit"`
	UsedLastCommit bool     `json:"used_last_commit"`
	AnsibleVersion string   `json:"ansible_version"`
	StartedBy      string   `json:"started_by"`
	// StartedByUserID is the account that started the run, or nil for a
	// starter with no account.
	StartedByUserID *int64 `json:"started_by_user_id"`
	// InventoryPath is the followed file the run's servers came from, or
	// "" for servers added by hand.
	InventoryPath string `json:"inventory_path"`
	// ConfirmedProtected is true when the starter sent confirm_protected.
	ConfirmedProtected bool `json:"confirmed_protected"`
	// TaskID, TaskName and TaskVersion are the task the run was started
	// from, as it was then: nil, "" and nil for a run of a playbook.
	TaskID      *int64 `json:"task_id"`
	TaskName    string `json:"task_name"`
	TaskVersion *int   `json:"task_version"`
	// InventoryRepositoryID and InventoryCommit are the repository and
	// commit of the followed file the servers came from: nil and "" for
	// servers added by hand.
	InventoryRepositoryID *int64     `json:"inventory_repository_id"`
	InventoryCommit       string     `json:"inventory_commit"`
	StartedAt             time.Time  `json:"started_at"`
	FinishedAt            *time.Time `json:"finished_at"`
	// ExitCode is nil while the run is running, and when Ansible was
	// stopped by a signal or never started.
	ExitCode *int `json:"exit_code"`
	// RanForReal names the tasks of a dry run that ran outside dry-run
	// mode, in the order each first started. It is empty for a run that is
	// not a dry run, and for a dry run until it ends.
	RanForReal []string `json:"ran_for_real"`
	// Results has one entry per chosen server, in the order of ServerIDs,
	// once the run has ended. It is empty while the run is running.
	Results []Result `json:"results"`
}

// Result is one chosen server's result in a run.
type Result struct {
	ServerID   int64  `json:"server_id"`
	ServerName string `json:"server_name"`
	// Environment and Address are the server's environment name and
	// address when the run started.
	Environment string         `json:"environment"`
	Address     string         `json:"address"`
	Status      string         `json:"status"`
	Counts      ansible.Counts `json:"counts"`
}
