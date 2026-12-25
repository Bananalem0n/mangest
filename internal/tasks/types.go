package tasks

import (
	"errors"
	"fmt"
	"time"
)

// Errors of the task calls. Each is one code of docs/api-slice-3.md.
var (
	ErrNotFound            = errors.New("tasks: no such task in the project")
	ErrVersionNotFound     = errors.New("tasks: the task has no such version")
	ErrRepositoryNotFound  = errors.New("tasks: no such repository in the project")
	ErrEnvironmentNotFound = errors.New("tasks: no such environment in the project")
	ErrArchived            = errors.New("tasks: the task is archived")
	ErrFromFile            = errors.New("tasks: the task is read from a file")
)

// MixedPinSourcesError reports that a task's pinned server groups resolve across
// incompatible inventory sources (manual + inventory, or multiple files).
type MixedPinSourcesError struct{}

func (e *MixedPinSourcesError) Error() string {
	return "tasks: pinned server groups span multiple inventory sources or manual and inventory servers"
}

// Pin names one (environment, group_name) server group pinned to a task.
type Pin struct {
	EnvironmentID   int64  `json:"environment_id"`
	EnvironmentName string `json:"environment_name"`
	GroupName       string `json:"group_name"`
}

// PinInput is an entry sent to SetPins.
type PinInput struct {
	EnvironmentID int64  `json:"environment_id"`
	GroupName     string `json:"group_name"`
}

// SlugTakenError: slug_taken.
type SlugTakenError struct{ Slug string }

func (e *SlugTakenError) Error() string { return fmt.Sprintf("tasks: slug %q is taken", e.Slug) }

// ChangedError: task_changed. Version is the task's version now.
type ChangedError struct{ Version int }

func (e *ChangedError) Error() string {
	return fmt.Sprintf("tasks: the task is at version %d", e.Version)
}

// PlaybookNotFoundError: playbook_not_found. Commit is the scan's.
type PlaybookNotFoundError struct {
	Playbook, Commit string
}

func (e *PlaybookNotFoundError) Error() string {
	return fmt.Sprintf("tasks: %q is not a playbook at %.12s", e.Playbook, e.Commit)
}

// GroupsNotInProjectError: group_not_in_project.
type GroupsNotInProjectError struct{ IDs []int64 }

func (e *GroupsNotInProjectError) Error() string {
	return fmt.Sprintf("tasks: groups %v have no role in the project", e.IDs)
}

// Values of a task's origin, playbook_status and run_access.
const (
	OriginApp  = "app"
	OriginFile = "file"

	PlaybookPresent    = "present"
	PlaybookMissing    = "missing"
	PlaybookUnreadable = "unreadable"

	RunAccessOperators = "operators"
	RunAccessGroups    = "groups"
)

// GroupRef is a group a task was handed to.
type GroupRef struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// TaskLastRun contains only the history visible in the task catalog.
type TaskLastRun struct {
	Status    string `json:"status"`
	StartedAt string `json:"started_at"`
}

// Task is the contract's task object. MayRun is the API's to fill in.
type Task struct {
	ID              int64        `json:"id"`
	ProjectID       int64        `json:"project_id"`
	RepositoryID    int64        `json:"repository_id"`
	Playbook        string       `json:"playbook"`
	Slug            string       `json:"slug"`
	Name            string       `json:"name"`
	Summary         string       `json:"summary"`
	Guidance        string       `json:"guidance"`
	ChangesServers  bool         `json:"changes_servers"`
	TimeoutSeconds  int          `json:"timeout_seconds"`
	Fields          []Field      `json:"fields"`
	Evidence        *Catalog     `json:"-"`
	Origin          string       `json:"origin"`
	SourcePath      string       `json:"source_path"`
	SourceError     string       `json:"source_error"`
	Version         int          `json:"version"`
	PlaybookStatus  string       `json:"playbook_status"`
	PlaybookHosts   []string     `json:"playbook_hosts"`
	RunAccess       string       `json:"run_access"`
	Groups          []GroupRef   `json:"groups"`
	MayRun          bool         `json:"may_run"`
	LastRun         *TaskLastRun `json:"-"`
	Pins            []Pin        `json:"pins"`
	PinnedServerIDs []int64      `json:"pinned_server_ids"`
	Standard        bool         `json:"standard"`
	CreatedByUserID *int64       `json:"created_by_user_id"`
	CreatedAt       time.Time    `json:"created_at"`
	UpdatedByUserID *int64       `json:"updated_by_user_id"`
	UpdatedAt       time.Time    `json:"updated_at"`
	ArchivedAt      *time.Time   `json:"archived_at"`
}

// Definition is the task's current definition.
func (t Task) Definition() Definition {
	return Definition{Playbook: t.Playbook, Name: t.Name, Summary: t.Summary, Guidance: t.Guidance,
		ChangesServers: t.ChangesServers, TimeoutSeconds: t.TimeoutSeconds, Fields: t.Fields, Evidence: t.Evidence}
}
