// Package repos keeps the git repositories mangest has connected, each with
// a read-only checkout in the data folder. docs/api.md, section
// Repositories, is the contract for its records. mangest never commits to,
// pushes to, or edits files in a checkout.
package repos

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"time"

	"mangest/internal/servers"
)

// Repository is a repository record as the API returns it.
type Repository struct {
	ID        int64  `json:"id"`
	ProjectID int64  `json:"project_id"`
	Name      string `json:"name"`
	URL       string `json:"url"`
	Branch    string `json:"branch"`
	// Commit is the full hash of the checkout's HEAD.
	Commit string `json:"commit"`
	// Writable is always false: this slice only reads repositories.
	Writable  bool      `json:"writable"`
	SyncedAt  time.Time `json:"synced_at"`
	CreatedAt time.Time `json:"created_at"`
	// SyncStatus is SyncOK, or SyncFailed after a sync that answered
	// sync_failed. SyncError and SyncDetail are then that sync's message
	// and git's text, and Commit and SyncedAt stay at the last good copy.
	// The next good sync clears them.
	SyncStatus   string     `json:"sync_status"`
	SyncError    string     `json:"sync_error"`
	SyncDetail   string     `json:"sync_detail"`
	SyncFailedAt *time.Time `json:"sync_failed_at"`
	// TaskFiles is true when the project reads task files from this
	// repository (docs/api-slice-3.md, "Task files").
	TaskFiles bool `json:"task_files"`
	// AutoTasks is true when mangest makes a plain task for each playbook
	// that has none (docs/api-slice-3.md, "A task for each playbook").
	AutoTasks bool `json:"auto_tasks"`
	// AuthCredentialID is the optional git_ssh_key or git_token credential
	// used to authenticate clone and sync operations.
	AuthCredentialID *int64 `json:"auth_credential_id"`
	// SSHHost and SSHPort are the address and port git reaches the
	// repository at by ssh, "" and 0 for any other url. The HostKey fields
	// are the project's git host key for them (docs/api-slice-7.md, "The
	// repository's git host").
	SSHHost            string `json:"ssh_host"`
	SSHPort            int    `json:"ssh_port"`
	HostKeyState       string `json:"host_key_state"`
	HostKeyType        string `json:"host_key_type"`
	HostKeyFingerprint string `json:"host_key_fingerprint"`
	// When and by whom the confirmed key was confirmed, and the key the
	// host sent instead while HostKeyState is changed (ruling D14).
	HostKeyConfirmedAt        *time.Time `json:"host_key_confirmed_at"`
	HostKeyConfirmedBy        string     `json:"host_key_confirmed_by"`
	HostKeyChangedFingerprint string     `json:"host_key_changed_fingerprint"`
	HostKeyChangedType        string     `json:"host_key_changed_type"`
	HostKeyChangedAt          *time.Time `json:"host_key_changed_at"`
}

// The values of Repository.SyncStatus.
const (
	SyncOK     = "synced"
	SyncFailed = "sync_failed"
)

// Input is the body of POST /api/repositories.
type Input struct {
	Name   Optional[string] `json:"name"`
	URL    Optional[string] `json:"url"`
	Branch Optional[string] `json:"branch"`
	// Writable is never accepted, whatever its value. It is read so that
	// sending it is refused with a message about writing, not as an unknown
	// field.
	Writable Optional[json.RawMessage] `json:"writable"`
	// AutoTasks is the repository's auto_tasks switch, true unless sent as
	// false.
	AutoTasks Optional[bool] `json:"auto_tasks"`
	// AuthCredentialID attaches a git_ssh_key or git_token credential.
	AuthCredentialID Optional[int64] `json:"auth_credential_id"`
}

// Optional is a request field. It tells a field left out from one sent as
// null: null is not leaving a field out.
type Optional[T any] struct {
	// Sent is true when the field is in the request, even as null.
	Sent bool
	// Null is true when the field was sent as null.
	Null  bool
	Value T
}

// Some returns a field sent with v.
func Some[T any](v T) Optional[T] { return Optional[T]{Sent: true, Value: v} }

// UnmarshalJSON takes null as well as a value.
func (o *Optional[T]) UnmarshalJSON(b []byte) error {
	*o = Optional[T]{Sent: true}
	if string(bytes.TrimSpace(b)) == "null" {
		o.Null = true
		return nil
	}
	return json.Unmarshal(b, &o.Value)
}

// given reports that the field was sent with a value, not null.
func (o Optional[T]) given() bool { return o.Sent && !o.Null }

// UnmarshalJSON reads the body one field at a time. A value of the wrong
// type comes back as a *json.UnmarshalTypeError whose Field is the field's
// name, which encoding/json does not promise for a field with its own
// UnmarshalJSON. A name must match exactly, and any other name is refused
// with encoding/json's text for an unknown field.
func (in *Input) UnmarshalJSON(b []byte) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	start, err := dec.Token()
	if err != nil {
		return err
	}
	if start != json.Delim('{') {
		return &json.UnmarshalTypeError{Value: jsonKind(start), Type: reflect.TypeFor[Input](), Offset: dec.InputOffset()}
	}
	*in = Input{}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return err
		}
		name, _ := key.(string)
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return err
		}
		field := in.field(name)
		if field == nil {
			return fmt.Errorf("json: unknown field %q", name)
		}
		if err := field.UnmarshalJSON(raw); err != nil {
			var typ *json.UnmarshalTypeError
			if !errors.As(err, &typ) {
				return err
			}
			named := *typ
			named.Struct, named.Field = "Input", name
			return &named
		}
	}
	_, err = dec.Token()
	return err
}

func (in *Input) field(name string) json.Unmarshaler {
	switch name {
	case "name":
		return &in.Name
	case "url":
		return &in.URL
	case "branch":
		return &in.Branch
	case "writable":
		return &in.Writable
	case "auto_tasks":
		return &in.AutoTasks
	case "auth_credential_id":
		return &in.AuthCredentialID
	}
	return nil
}

// jsonKind names a JSON value by its first token, as encoding/json does in
// an UnmarshalTypeError.
func jsonKind(tok json.Token) string {
	switch tok.(type) {
	case nil:
		return "null"
	case bool:
		return "bool"
	case float64, json.Number:
		return "number"
	case string:
		return "string"
	}
	return "array"
}

// FieldError is a field that is missing or breaks its rule.
type FieldError struct {
	Field   string
	Message string
}

func (e *FieldError) Error() string { return e.Field + ": " + e.Message }

func fieldError(field, format string, args ...any) *FieldError {
	return &FieldError{Field: field, Message: fmt.Sprintf(format, args...)}
}

var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// Validate checks in against the contract's field rules, in the order of
// its table, and returns the repository it describes. Branch is "" when the
// remote's default branch is to be used. The first field that fails is
// returned as a *FieldError.
func (in Input) Validate() (Repository, *FieldError) {
	var r Repository

	if !in.Name.given() || in.Name.Value == "" {
		return r, fieldError("name", "name is required. Give the repository a short name such as ops-playbooks.")
	}
	if !namePattern.MatchString(in.Name.Value) {
		return r, fieldError("name", "name may hold only lowercase letters, digits and hyphens, must start with a letter or digit, and may be at most 63 characters long.")
	}
	r.Name = in.Name.Value

	if !in.URL.given() || in.URL.Value == "" {
		return r, fieldError("url", "url is required. Give the repository's git URL, such as git@example.com:team/ops.git, or the full path of a repository on this machine.")
	}
	if err := checkURL(in.URL.Value); err != nil {
		return r, err
	}
	r.URL = in.URL.Value

	if in.Branch.Null {
		return r, fieldError("branch", "branch must be a branch name. Leave it out to use the repository's default branch.")
	}
	if in.Branch.Value != "" {
		if err := checkBranch(in.Branch.Value); err != nil {
			return r, err
		}
	}
	r.Branch = in.Branch.Value

	if in.Writable.Sent {
		return r, fieldError("writable", "writable cannot be sent: mangest only reads repositories for now, so it is always false. Remove the field and send the request again.")
	}
	r.AutoTasks = true
	if in.AutoTasks.Sent {
		if in.AutoTasks.Null {
			return r, fieldError("auto_tasks", "auto_tasks must be true or false. Leave it out to make a task for each playbook.")
		}
		r.AutoTasks = in.AutoTasks.Value
	}
	if in.AuthCredentialID.Sent && !in.AuthCredentialID.Null {
		if in.AuthCredentialID.Value <= 0 {
			return r, fieldError("auth_credential_id", "auth_credential_id must be a positive credential id, or null.")
		}
		id := in.AuthCredentialID.Value
		r.AuthCredentialID = &id
	}
	return r, nil
}

// schemes are the URL schemes git reaches a repository with. git hands any
// other scheme to a helper program named after it, so others are refused.
var schemes = map[string]bool{
	"https": true, "http": true, "ssh": true, "git": true, "file": true,
	"git+ssh": true, "ssh+git": true,
}

// scpLike is git's short form for ssh, [user@]host:path.
var scpLike = regexp.MustCompile(`^(?:[^@:/\s]+@)?(?:[A-Za-z0-9._-]+|\[[0-9A-Fa-f:.%A-Za-z]+\]):`)

// scpLogin is a user:password@ at the start of an scp-like URL, which git
// would read as host "user" and send the rest on as a path.
var scpLogin = regexp.MustCompile(`^[^@/]*:[^@/]*@`)

// transportPrefix is git's <transport>::<address> form, which runs a helper
// program instead of reaching a repository.
var transportPrefix = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*::`)

const badURL = "url must be a git URL, such as https://example.com/team/ops.git, ssh://git@example.com/team/ops.git or git@example.com:team/ops.git, or the full path of a repository on this machine, starting with /."

// checkURL takes the URL forms git reaches a repository with, and nothing
// git would run a program for. The URL is stored and returned, so it may
// not hold a password.
func checkURL(u string) *FieldError {
	switch {
	case len(u) > 4096:
		return fieldError("url", "url is longer than 4096 characters.")
	case strings.ContainsFunc(u, func(r rune) bool { return r < 0x20 || r == 0x7f }):
		return fieldError("url", "url has a control character in it, such as a line break. Remove it.")
	case strings.TrimSpace(u) != u:
		return fieldError("url", "url starts or ends with a space. Remove it.")
	case strings.HasPrefix(u, "-"):
		// git would read it as an option.
		return fieldError("url", badURL)
	}
	if filepath.IsAbs(u) {
		return nil
	}
	if scheme, _, ok := strings.Cut(u, "://"); ok {
		if !schemes[strings.ToLower(scheme)] {
			return fieldError("url", badURL)
		}
		// A query or fragment often carries a token (?access_token=...),
		// and git sends a query to the server. A repository URL needs
		// neither.
		if strings.ContainsAny(u, "?#") {
			return fieldError("url", "url has a ? or # part in it. mangest stores and shows the url, and that part often holds a token, so remove it and set up git's credential helper or an SSH key on this machine instead.")
		}
		parsed, err := url.Parse(u)
		if err != nil {
			return fieldError("url", badURL)
		}
		if parsed.User != nil {
			if _, hasPassword := parsed.User.Password(); hasPassword {
				return noSecrets()
			}
			// Over http a user name in the URL is often a token.
			if s := strings.ToLower(parsed.Scheme); s == "http" || s == "https" {
				return noSecrets()
			}
		}
		if strings.ToLower(parsed.Scheme) != "file" && parsed.Host == "" {
			return fieldError("url", badURL)
		}
		if strings.ToLower(parsed.Scheme) != "file" && !servers.ValidHost(parsed.Hostname()) {
			return badHostURL()
		}
		return nil
	}
	if scpLogin.MatchString(u) {
		return noSecrets()
	}
	if transportPrefix.MatchString(u) || !scpLike.MatchString(u) {
		return fieldError("url", badURL)
	}
	if host, _, ok := sshHost(u); ok && !servers.ValidHost(host) {
		return badHostURL()
	}
	return nil
}

// badHostURL refuses a url whose host ssh or a known-hosts file could read
// as an option or a pattern (docs/api-slice-7.md, "Which addresses are
// taken").
func badHostURL() *FieldError {
	return fieldError("url", "The host in url must be a host name or an IP address, such as git.example.com or 192.0.2.10.")
}

func noSecrets() *FieldError {
	return fieldError("url", "url has a login in it. mangest stores and shows the url, so it must not hold a password or token. Remove the login and set up git's credential helper or an SSH key on this machine instead.")
}

// checkBranch takes the names git accepts for a branch (git
// check-ref-format --branch), and none that git could read as an option.
func checkBranch(b string) *FieldError {
	bad := func() *FieldError {
		return fieldError("branch", "branch is not a name git allows for a branch. Check it for spaces or characters such as ~ ^ : ? * [ \\, or leave branch out to use the repository's default branch.")
	}
	switch {
	case len(b) > 255:
		return fieldError("branch", "branch is longer than 255 characters.")
	case strings.HasPrefix(b, "-"), b == "@", b == "HEAD":
		return bad()
	case strings.ContainsAny(b, " ~^:?*[\\"),
		strings.ContainsFunc(b, func(r rune) bool { return r < 0x20 || r == 0x7f }),
		strings.Contains(b, ".."), strings.Contains(b, "@{"), strings.Contains(b, "//"),
		strings.HasPrefix(b, "/"), strings.HasSuffix(b, "/"), strings.HasSuffix(b, "."):
		return bad()
	}
	for _, part := range strings.Split(b, "/") {
		if strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return bad()
		}
	}
	return nil
}

// ErrNotFound means no repository has the id.
var ErrNotFound = errors.New("no such repository")

// ErrNameTaken means another repository has the name.
var ErrNameTaken = errors.New("a repository with that name exists")

// ErrGitMissing means the git program is not on PATH.
var ErrGitMissing = errors.New("git is not on PATH")

// ErrInUse means a followed inventory file of the repository needs it:
// repository_in_use.
var ErrInUse = errors.New("a followed inventory file is in the repository")
