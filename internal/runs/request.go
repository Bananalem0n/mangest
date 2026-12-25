package runs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"mangest/internal/ansible"
	"mangest/internal/servers"
	"mangest/internal/store"
)

// Limits and defaults from docs/api.md, section "Start a run".
const (
	DefaultTimeoutSeconds = 1800
	MaxTimeoutSeconds     = 86400
)

// DefaultStartedBy is who starts every run until mangest has logins.
const DefaultStartedBy = "admin"

// ErrInvalidRequest means a Request breaks a rule of docs/api.md. The API
// checks requests first and answers with its own errors; this is the last
// guard.
var ErrInvalidRequest = errors.New("invalid run request")

// Request is a run to start. The caller has synced the repository, checked
// the playbook against a scan of commit, and loaded the chosen servers.
type Request struct {
	// ProjectID is the project the run belongs to, and the one its
	// repository and servers must belong to. 0 means project 1.
	ProjectID    int64
	RepositoryID int64
	// Playbook is the playbook's path in the repository, with "/".
	Playbook string
	// PlaybookHosts are the hosts values of the playbook's plays, from the
	// scan. They name what the playbook asked for when it matched no
	// chosen server.
	PlaybookHosts []string
	// Servers are the chosen servers, in the order they were given.
	Servers []servers.Server
	// Arguments is a JSON object, or empty for {}.
	Arguments json.RawMessage
	DryRun    bool
	// ShowDiff gives Ansible --diff.
	ShowDiff bool
	Tags     []string
	SkipTags []string
	// TimeoutSeconds is 0 for DefaultTimeoutSeconds.
	TimeoutSeconds int
	// Commit is the full hash of the commit the run uses.
	Commit         string
	UsedLastCommit bool
	// StartedBy is "" for DefaultStartedBy.
	StartedBy string
	// StartedByUserID is the starter's account, or 0 for the one
	// StartedBy names, if any (starterID).
	StartedByUserID int64
	// ConfirmProtected is the starter's confirm_protected, recorded as the
	// run's confirmed_protected.
	ConfirmProtected bool
	// SecretFields maps task credential variable names to project credential IDs.
	SecretFields map[string]int64
	// TaskID, TaskName and TaskVersion name the task the run is started
	// from, or are 0, "" and 0 for a run of a playbook.
	TaskID      int64
	TaskName    string
	TaskVersion int
	// File, when set, is the followed file the chosen servers come from.
	// Ansible then reads them from it, in the run's copy of the repository
	// at Commit (docs/api-slice-2.md, "How Ansible is started").
	File *File
	// Source, when set, gives this run the repository's files instead of
	// the Service's Source. The API passes the repos.Pin it synced and
	// scanned through, so the files are those of the commit it checked.
	Source Source
	// Verify, when set, is given the run's copy of the repository's files
	// as soon as it is made, before anything else is written into it. A
	// bound run checks the copy against its snapshot here
	// (docs/api-execution.md, 6.1 step 5). An error ends the run with
	// nothing run.
	Verify func(src string) error
	// Handoff, when set, is the last guard of a bound run: called once
	// everything is prepared, immediately before Ansible's process starts
	// (docs/api-execution.md, 6.4). An error ends the run with no Ansible
	// process; a *RefusedError with Cancel ends it cancelled.
	Handoff func(ctx context.Context, runID int64, decide func(*sql.Tx) error) error
	// ApprovalID and RevisionRole are recorded with a bound run from the
	// start, so a run its last guard refused, never handed to Ansible, is
	// still known as a start of that approval (docs/api-execution.md, 13).
	// Zero and "" for any other run.
	ApprovalID   int64
	RevisionRole string
	// Provenance is why the run starts, recorded with it as its evidence
	// (docs/api-execution.md, 21). Nil means a person's start.
	Provenance *Provenance
}

// RefusedError is a reason a bound run did not start that its starter is
// told as the run's message: Verify or Handoff refused it. With Cancel the
// run ends cancelled, otherwise failed with reason ansible_error.
type RefusedError struct {
	Message string
	Cancel  bool
}

func (e *RefusedError) Error() string { return "runs: refused before Ansible started: " + e.Message }

// File is the followed file a run's servers come from.
type File struct {
	// Path is the file's path in the repository, with "/".
	Path string
	// User and KeyFile are the followed file's ssh_user and ssh_key_path.
	// Either one set replaces the file's for every chosen server.
	User               string
	KeyFile            string
	SSHCredentialID    *int64
	BecomeCredentialID *int64
	// RepositoryID and Commit are the repository the file is in and the
	// commit its servers were read at, when that is another repository of
	// the project than the run's (docs/api-slice-3.md, "Inventory from
	// another repository"). Copy is then that repository's files at Commit,
	// made with CopyRepository before the run's own repository was pinned.
	// All three are zero for a file of the run's own repository.
	RepositoryID int64
	Commit       string
	Copy         string
}

var (
	tagPattern    = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	commitPattern = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
)

// reservedPrefixes start argument names a run may not set: they would
// change where or how Ansible connects, or what mangest gives the run.
var reservedPrefixes = []string{"ansible_", "mangest_"}

// ReservedNames returns the names in args that start with a reserved
// prefix, sorted.
func ReservedNames(args map[string]any) []string {
	var names []string
	for name := range args {
		for _, p := range reservedPrefixes {
			if strings.HasPrefix(name, p) {
				names = append(names, name)
				break
			}
		}
	}
	sort.Strings(names)
	return names
}

// checked is a Request that passed check, with its defaults filled in.
type checked struct {
	unit bool
	Request
	// arguments is the arguments object, its numbers kept as written.
	arguments map[string]any
	// argumentsJSON is the object as sent, without spacing.
	argumentsJSON string
	// playbookPath is Playbook as a path on this machine.
	playbookPath string
	// filePath is File.Path as a path on this machine, or "".
	filePath string
	// versions are what ansible-playbook reported when the run started.
	versions ansible.Versions
}

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInvalidRequest}, a...)...)
}

func (r Request) check() (checked, error) {
	c := checked{Request: r}
	if c.ProjectID == 0 {
		c.ProjectID = store.DefaultProjectID
	}
	if c.ProjectID < 0 {
		return c, invalid("project id %d", r.ProjectID)
	}
	if r.RepositoryID <= 0 {
		return c, invalid("repository id %d", r.RepositoryID)
	}
	c.playbookPath = filepath.FromSlash(r.Playbook)
	if r.Playbook == "" || strings.ContainsAny(r.Playbook, "\\\x00") || !filepath.IsLocal(c.playbookPath) {
		return c, invalid("playbook path %q", r.Playbook)
	}
	if len(r.Servers) == 0 {
		return c, invalid("no server chosen")
	}
	ids, names := map[int64]bool{}, map[string]bool{}
	for _, s := range r.Servers {
		if s.ID <= 0 || s.Name == "" || ids[s.ID] || names[s.Name] {
			return c, invalid("server %d %q is missing an id or a name, or is chosen twice", s.ID, s.Name)
		}
		ids[s.ID], names[s.Name] = true, true
	}
	if f := r.File; f != nil {
		c.filePath = filepath.FromSlash(f.Path)
		if f.Path == "" || strings.ContainsAny(f.Path, "\\\x00") || !filepath.IsLocal(c.filePath) {
			return c, invalid("inventory path %q", f.Path)
		}
		// Ansible is limited to the servers by name, through a file.
		for _, s := range r.Servers {
			if !ansible.LimitName(s.Name) {
				return c, invalid("server name %q cannot come from a file", s.Name)
			}
		}
	}
	if r.StartedByUserID < 0 {
		return c, invalid("starter's account %d", r.StartedByUserID)
	}

	args, compact, err := parseArguments(r.Arguments)
	if err != nil {
		return c, invalid("%v", err)
	}
	c.arguments, c.argumentsJSON = args, compact

	for _, tags := range [][]string{r.Tags, r.SkipTags} {
		for _, tag := range tags {
			if !tagPattern.MatchString(tag) {
				return c, invalid("tag %q", tag)
			}
		}
	}
	if c.Tags == nil {
		c.Tags = []string{}
	}
	if c.SkipTags == nil {
		c.SkipTags = []string{}
	}
	if c.TimeoutSeconds == 0 {
		c.TimeoutSeconds = DefaultTimeoutSeconds
	}
	if c.TimeoutSeconds < 1 || c.TimeoutSeconds > MaxTimeoutSeconds {
		return c, invalid("timeout %d seconds", r.TimeoutSeconds)
	}
	if !commitPattern.MatchString(r.Commit) {
		return c, invalid("commit %q", r.Commit)
	}
	if c.StartedBy == "" {
		c.StartedBy = DefaultStartedBy
	}
	return c, nil
}
