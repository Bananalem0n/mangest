package runs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"

	"mangest/internal/ansible"
)

// Input is the body of POST /api/runs (docs/api.md, "Start a run").
// Pointers and nil lists tell a field that was left out, or sent as null,
// from one sent with its zero value; nulls tells the two apart.
type Input struct {
	RepositoryID     *int64          `json:"repository_id"`
	Playbook         *string         `json:"playbook"`
	ServerIDs        []int64         `json:"server_ids"`
	Arguments        json.RawMessage `json:"arguments"`
	DryRun           *bool           `json:"dry_run"`
	ShowDiff         *bool           `json:"show_diff"`
	ConfirmProtected *bool           `json:"confirm_protected"`
	Tags             []string        `json:"tags"`
	SkipTags         []string        `json:"skip_tags"`
	TimeoutSeconds   *int            `json:"timeout_seconds"`
	UseLastCommit    *bool           `json:"use_last_commit"`

	// nulls holds the names of the fields sent as null. The contract lets
	// an optional field be left out, not sent as null.
	nulls map[string]bool
}

// UnmarshalJSON reads the body one field at a time, so that a name must
// match exactly: encoding/json would also take "Playbook" for playbook.
// Any other name is refused with encoding/json's text for an unknown
// field. A value of the wrong type comes back as a
// *json.UnmarshalTypeError whose Field is the field's name, or the name
// and a position for an entry of a list.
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
		if bytes.Equal(raw, []byte("null")) {
			if in.nulls == nil {
				in.nulls = map[string]bool{}
			}
			in.nulls[name] = true
			continue
		}
		if err := json.Unmarshal(raw, field); err != nil {
			var typ *json.UnmarshalTypeError
			if !errors.As(err, &typ) {
				return err
			}
			named := *typ
			named.Struct, named.Field = "Input", name
			if raw[0] == '[' {
				// The list was a list, so an entry was wrong.
				named.Field = name + ".0"
				named.Type = reflect.TypeOf(field).Elem().Elem()
			}
			return &named
		}
	}
	_, err = dec.Token()
	return err
}

func (in *Input) field(name string) any {
	switch name {
	case "repository_id":
		return &in.RepositoryID
	case "playbook":
		return &in.Playbook
	case "server_ids":
		return &in.ServerIDs
	case "arguments":
		return &in.Arguments
	case "dry_run":
		return &in.DryRun
	case "show_diff":
		return &in.ShowDiff
	case "confirm_protected":
		return &in.ConfirmProtected
	case "tags":
		return &in.Tags
	case "skip_tags":
		return &in.SkipTags
	case "timeout_seconds":
		return &in.TimeoutSeconds
	case "use_last_commit":
		return &in.UseLastCommit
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

// Valid is an Input that passed Validate, with its defaults filled in.
type Valid struct {
	RepositoryID int64
	Playbook     string
	ServerIDs    []int64
	// Arguments is a JSON object.
	Arguments json.RawMessage
	DryRun    bool
	ShowDiff  bool
	// ConfirmProtected is the caller's word that a run may change a
	// protected environment.
	ConfirmProtected bool
	Tags             []string
	SkipTags         []string
	TimeoutSeconds   int
	UseLastCommit    bool
}

// FieldError is a field of an Input that is missing or invalid. Message
// is for the person who sent it.
type FieldError struct {
	Field   string
	Message string
}

func (e *FieldError) Error() string { return e.Field + ": " + e.Message }

// ReservedError names every argument that starts with a reserved prefix,
// sorted.
type ReservedError struct {
	Names []string
}

func (e *ReservedError) Error() string {
	return "reserved argument names: " + strings.Join(e.Names, ", ")
}

// Message tells the person who sent the arguments what to change.
func (e *ReservedError) Message() string {
	return fmt.Sprintf("mangest and Ansible keep argument names that start with ansible_ or mangest_ for themselves, so %s cannot be sent. Rename %s, then start the run again.",
		joinAnd(e.Names), them(len(e.Names)))
}

// Validate checks in by docs/api.md, field by field in the contract's
// order, and returns the first problem: a *FieldError, or a
// *ReservedError for argument names that start with ansible_ or mangest_.
// It does not look up the records the ids name, or the playbook.
func (in Input) Validate() (Valid, error) {
	v := Valid{Tags: []string{}, SkipTags: []string{}, TimeoutSeconds: DefaultTimeoutSeconds}
	switch {
	case in.RepositoryID == nil:
		return v, &FieldError{"repository_id", "repository_id is missing. Give the id of the repository that holds the playbook."}
	case *in.RepositoryID < 1:
		return v, &FieldError{"repository_id", "repository_id must be a repository's id, a whole number above 0."}
	}
	v.RepositoryID = *in.RepositoryID
	if in.Playbook == nil || *in.Playbook == "" {
		return v, &FieldError{"playbook", "playbook is missing. Give the path of a playbook from the repository's scan."}
	}
	v.Playbook = *in.Playbook
	if len(in.ServerIDs) == 0 {
		return v, &FieldError{"server_ids", "server_ids must list at least one server id."}
	}
	seen := map[int64]bool{}
	for _, id := range in.ServerIDs {
		if id < 1 {
			return v, &FieldError{"server_ids", "Each entry in server_ids must be a server's id, a whole number above 0."}
		}
		if seen[id] {
			return v, &FieldError{"server_ids", fmt.Sprintf("server_ids lists server %d more than once. List each server once.", id)}
		}
		seen[id] = true
	}
	v.ServerIDs = in.ServerIDs

	// Each optional field may be left out for its default, but null is
	// not a value of its type.
	if in.nulls["arguments"] {
		return v, &FieldError{"arguments", "arguments must be a JSON object of names and values. Leave it out to send no arguments."}
	}
	_, compact, err := parseArguments(in.Arguments)
	var reserved *ReservedError
	switch {
	case errors.As(err, &reserved):
		return v, reserved
	case errors.Is(err, ansible.ErrUnreadableVars):
		detail := strings.TrimPrefix(err.Error(), ansible.ErrUnreadableVars.Error()+": ")
		return v, &FieldError{"arguments", fmt.Sprintf("An argument cannot be passed to the playbook unchanged: %s. Change that value, then start the run again.", detail)}
	case err != nil:
		return v, &FieldError{"arguments", "arguments must be a JSON object of names and values."}
	}
	v.Arguments = json.RawMessage(compact)

	if in.nulls["dry_run"] {
		return v, &FieldError{"dry_run", "dry_run must be true or false. Leave it out for false."}
	}
	if in.DryRun != nil {
		v.DryRun = *in.DryRun
	}
	if in.nulls["show_diff"] {
		return v, &FieldError{"show_diff", "show_diff must be true or false. Leave it out for false."}
	}
	if in.ShowDiff != nil {
		v.ShowDiff = *in.ShowDiff
	}
	if in.nulls["confirm_protected"] {
		return v, &FieldError{"confirm_protected", "confirm_protected must be true or false. Leave it out for false."}
	}
	if in.ConfirmProtected != nil {
		v.ConfirmProtected = *in.ConfirmProtected
	}
	for _, f := range []struct {
		name string
		in   []string
		out  *[]string
	}{{"tags", in.Tags, &v.Tags}, {"skip_tags", in.SkipTags, &v.SkipTags}} {
		if in.nulls[f.name] {
			return v, &FieldError{f.name, fmt.Sprintf("%s must be a list of tags. Leave it out for no tags.", f.name)}
		}
		for _, tag := range f.in {
			if !tagPattern.MatchString(tag) {
				return v, &FieldError{f.name, fmt.Sprintf("Each entry in %s may hold only letters, digits, _, . and -, and may not be empty.", f.name)}
			}
		}
		if f.in != nil {
			*f.out = f.in
		}
	}
	if in.nulls["timeout_seconds"] {
		return v, &FieldError{"timeout_seconds", fmt.Sprintf("timeout_seconds must be a whole number from 1 to %d. Leave it out for %d.", MaxTimeoutSeconds, DefaultTimeoutSeconds)}
	}
	if in.TimeoutSeconds != nil {
		if *in.TimeoutSeconds < 1 || *in.TimeoutSeconds > MaxTimeoutSeconds {
			return v, &FieldError{"timeout_seconds", fmt.Sprintf("timeout_seconds must be from 1 to %d.", MaxTimeoutSeconds)}
		}
		v.TimeoutSeconds = *in.TimeoutSeconds
	}
	if in.nulls["use_last_commit"] {
		return v, &FieldError{"use_last_commit", "use_last_commit must be true or false. Leave it out for false."}
	}
	if in.UseLastCommit != nil {
		v.UseLastCommit = *in.UseLastCommit
	}
	return v, nil
}

// errNotObject means the arguments are not one JSON object.
var errNotObject = errors.New("arguments are not one JSON object")

// parseArguments reads raw, the arguments as sent, where empty means {}.
// It returns the object with its numbers kept as written, and
// the object without spacing. Errors: errNotObject, *ReservedError, or
// ansible.ErrUnreadableVars wrapped.
func parseArguments(raw json.RawMessage) (map[string]any, string, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	var args map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&args); err != nil || args == nil {
		return nil, "", errNotObject
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, "", errNotObject
	}
	if names := ReservedNames(args); len(names) > 0 {
		return nil, "", &ReservedError{Names: names}
	}
	// Values are any JSON, but a few cannot pass through Ansible's JSON
	// extra-vars file unchanged; refusing them beats handing a playbook
	// something else.
	if err := ansible.CheckExtraVars(args); err != nil {
		return nil, "", err
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		return nil, "", errNotObject
	}
	return args, compact.String(), nil
}

func them(n int) string {
	if n == 1 {
		return "it"
	}
	return "them"
}
