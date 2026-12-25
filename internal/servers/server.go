// Package servers keeps the servers mangest can run playbooks on, and tests
// whether mangest can use each one. docs/api.md, section Servers, is the
// contract for its records.
package servers

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"time"

	"mangest/internal/ansible"
)

// Connection types.
const (
	ConnectionSSH   = ansible.ConnectionSSH
	ConnectionLocal = ansible.ConnectionLocal
)

// DefaultSSHPort is used when a request leaves ssh_port out.
const DefaultSSHPort = 22

// Server is a server record as the API returns it.
type Server struct {
	ID         int64     `json:"id"`
	Name       string    `json:"name"`
	Connection string    `json:"connection"`
	Address    string    `json:"address"`
	SSHUser    string    `json:"ssh_user"`
	SSHPort    int       `json:"ssh_port"`
	SSHKeyPath string    `json:"ssh_key_path"`
	Groups     []string  `json:"groups"`
	UsesSudo   bool      `json:"uses_sudo"`
	CreatedAt  time.Time `json:"created_at"`
	Test       Test      `json:"test"`

	ProjectID   int64       `json:"project_id"`
	Environment Environment `json:"environment"`
	// Origin is OriginManual, or OriginInventory for a server a followed
	// file lists.
	Origin            string `json:"origin"`
	InventorySourceID *int64 `json:"inventory_source_id"`
	// InInventory is false once the file no longer lists the server, and
	// always true for a manual server.
	InInventory     bool       `json:"in_inventory"`
	LeftInventoryAt *time.Time `json:"left_inventory_at"`
	// Status is one of Statuses, worked out from the latest finished test.
	Status string `json:"status"`
	// StatusReason is the message of the test's first failed check, or "".
	StatusReason string `json:"status_reason"`

	SSHCredentialID    *int64 `json:"ssh_credential_id"`
	BecomeCredentialID *int64 `json:"become_credential_id"`
	HostKeyTrusted     bool   `json:"host_key_trusted"`
	HostKeyFingerprint string `json:"host_key_fingerprint"`
	HostKeyType        string `json:"host_key_type"`
	// HostKeyState is HostKeyConfirmed, HostKeyChanged, HostKeySeen or
	// HostKeyNone.
	HostKeyState string `json:"host_key_state"`
	// HostKeyConfirmedAt and HostKeyConfirmedBy say when and by whom the
	// confirmed key was confirmed, when mangest knows.
	HostKeyConfirmedAt *time.Time `json:"host_key_confirmed_at"`
	HostKeyConfirmedBy string     `json:"host_key_confirmed_by"`
	// The key the server sent instead of the confirmed one, while
	// HostKeyState is HostKeyChanged (ruling D14).
	HostKeyChangedFingerprint string     `json:"host_key_changed_fingerprint"`
	HostKeyChangedType        string     `json:"host_key_changed_type"`
	HostKeyChangedAt          *time.Time `json:"host_key_changed_at"`
	// Facts are what mangest last read from the server, or nil.
	Facts *Facts `json:"facts"`

	// keyAddress and keyPort are what the stored key belongs to.
	keyAddress string
	keyPort    int
	// keyKept is set while a changed server's old key was kept by an
	// admin: its connection test may run.
	keyKept bool
}

// Environment is the environment a server is in, as the server object
// shows it.
type Environment struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Protected bool   `json:"protected"`
}

// Origins of a server.
const (
	OriginManual    = "manual"
	OriginInventory = "inventory"
)

// AnsibleHost is the server as an inventory host.
func (s Server) AnsibleHost() ansible.Host {
	return ansible.Host{
		Name:       s.Name,
		Connection: s.Connection,
		Address:    s.Address,
		User:       s.SSHUser,
		Port:       s.SSHPort,
		KeyFile:    s.SSHKeyPath,
		Groups:     s.Groups,
	}
}

// Input is the body of POST …/servers.
type Input struct {
	Name               Optional[string]   `json:"name"`
	Connection         Optional[string]   `json:"connection"`
	Address            Optional[string]   `json:"address"`
	SSHUser            Optional[string]   `json:"ssh_user"`
	SSHPort            Optional[int]      `json:"ssh_port"`
	SSHKeyPath         Optional[string]   `json:"ssh_key_path"`
	Groups             Optional[[]string] `json:"groups"`
	UsesSudo           Optional[bool]     `json:"uses_sudo"`
	EnvironmentID      Optional[int64]    `json:"environment_id"`
	SSHCredentialID    Optional[int64]    `json:"ssh_credential_id"`
	BecomeCredentialID Optional[int64]    `json:"become_credential_id"`
}

// Optional is a request field. It tells a field left out from one sent as
// null, because the contract treats them differently: a local server's
// ssh_* fields must be left out, and null is not leaving them out.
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
// type comes back as a *json.UnmarshalTypeError whose Field starts with the
// field's name, which encoding/json does not promise for a field with its
// own UnmarshalJSON. A name must match exactly, and any other name is
// refused with encoding/json's text for an unknown field.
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
			if typ.Field != "" {
				named.Field += "." + typ.Field
			}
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
	case "connection":
		return &in.Connection
	case "address":
		return &in.Address
	case "ssh_user":
		return &in.SSHUser
	case "ssh_port":
		return &in.SSHPort
	case "ssh_key_path":
		return &in.SSHKeyPath
	case "groups":
		return &in.Groups
	case "uses_sudo":
		return &in.UsesSudo
	case "environment_id":
		return &in.EnvironmentID
	case "ssh_credential_id":
		return &in.SSHCredentialID
	case "become_credential_id":
		return &in.BecomeCredentialID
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

var (
	namePattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	groupPattern = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)
	// The contract leaves the user name's form open. This takes the names
	// Linux and BSD systems allow, and nothing ssh could read as an option.
	userPattern  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$`)
	labelPattern = regexp.MustCompile(`^[A-Za-z0-9_]([A-Za-z0-9_-]{0,61}[A-Za-z0-9_])?$`)
)

// Validate checks in against the contract's field rules, in the order of
// its table, and returns the server it describes with defaults filled in.
// The first field that fails is returned as a *FieldError.
func (in Input) Validate() (Server, *FieldError) {
	var s Server

	if !in.Name.given() {
		return s, fieldError("name", "name is required. Give the server a short name such as web-1.")
	}
	if err := checkName(in.Name.Value); err != nil {
		return s, err
	}
	s.Name = in.Name.Value

	if !in.Connection.given() || in.Connection.Value == "" {
		return s, fieldError("connection", `connection is required. Use "ssh" for a server mangest logs in to, or "local" for this machine.`)
	}
	switch in.Connection.Value {
	case ConnectionSSH, ConnectionLocal:
	default:
		return s, fieldError("connection", `connection must be "ssh" or "local".`)
	}
	s.Connection = in.Connection.Value
	ssh := s.Connection == ConnectionSSH

	if ssh {
		if !in.Address.given() {
			return s, fieldError("address", "address is required for an ssh server. Give its host name or IP address.")
		}
		if err := checkAddress(in.Address.Value); err != nil {
			return s, err
		}
		s.Address = in.Address.Value
	} else if in.Address.Null || in.Address.Value != "" {
		return s, fieldError("address", `address must be "" or left out for a local server, because it is this machine.`)
	}

	if ssh {
		if !in.SSHUser.given() {
			return s, fieldError("ssh_user", "ssh_user is required for an ssh server. Give the user mangest logs in as.")
		}
		if err := checkSSHUser(in.SSHUser.Value); err != nil {
			return s, err
		}
		s.SSHUser = in.SSHUser.Value
	} else if in.SSHUser.Sent {
		return s, fieldError("ssh_user", "ssh_user must be left out for a local server, because mangest does not log in to this machine.")
	}

	if ssh {
		s.SSHPort = DefaultSSHPort
		if in.SSHPort.Sent {
			if in.SSHPort.Null {
				return s, fieldError("ssh_port", "ssh_port must be a number from 1 to 65535. Leave it out to use 22.")
			}
			if err := checkSSHPort(in.SSHPort.Value); err != nil {
				return s, err
			}
			s.SSHPort = in.SSHPort.Value
		}
	} else if in.SSHPort.Sent {
		return s, fieldError("ssh_port", "ssh_port must be left out for a local server, because mangest does not log in to this machine.")
	}

	if in.SSHCredentialID.Sent && !in.SSHCredentialID.Null {
		if !ssh {
			if in.SSHCredentialID.Value > 0 {
				return s, fieldError("ssh_credential_id", "ssh_credential_id must be left out for a local server, because mangest does not log in to this machine.")
			}
		} else if in.SSHCredentialID.Value < 1 {
			return s, fieldError("ssh_credential_id", "ssh_credential_id must be a positive credential id.")
		} else {
			id := in.SSHCredentialID.Value
			s.SSHCredentialID = &id
		}
	}

	if ssh {
		if in.SSHKeyPath.given() {
			if err := checkKeyPath(in.SSHKeyPath.Value); err != nil {
				return s, err
			}
			s.SSHKeyPath = in.SSHKeyPath.Value
		} else if s.SSHCredentialID == nil {
			return s, fieldError("ssh_key_path", "ssh_key_path or ssh_credential_id is required for an ssh server.")
		}
	} else if in.SSHKeyPath.Sent {
		return s, fieldError("ssh_key_path", "ssh_key_path must be left out for a local server, because mangest does not log in to this machine.")
	}

	if in.BecomeCredentialID.Sent && !in.BecomeCredentialID.Null {
		if in.BecomeCredentialID.Value < 1 {
			return s, fieldError("become_credential_id", "become_credential_id must be a positive credential id.")
		}
		id := in.BecomeCredentialID.Value
		s.BecomeCredentialID = &id
	}

	if in.Groups.Null {
		return s, fieldError("groups", "groups must be a list of group names. Leave it out for no groups.")
	}
	groups, err := checkGroups(in.Groups.Value)
	if err != nil {
		return s, err
	}
	s.Groups = groups

	if in.UsesSudo.Null {
		return s, fieldError("uses_sudo", "uses_sudo must be true or false. Leave it out for false.")
	}
	s.UsesSudo = in.UsesSudo.Value

	// Environment.ID stays 0 when environment_id is left out: the project's
	// first environment is looked up when the server is recorded.
	if in.EnvironmentID.Sent {
		if in.EnvironmentID.Null || in.EnvironmentID.Value < 1 {
			return s, fieldError("environment_id", "environment_id must be the id of one of the project's environments. Leave it out to use the project's first environment.")
		}
		s.Environment.ID = in.EnvironmentID.Value
	}
	return s, nil
}

func checkName(name string) *FieldError {
	if name == "" {
		return fieldError("name", "name is required. Give the server a short name such as web-1.")
	}
	if !namePattern.MatchString(name) {
		return fieldError("name", "name may hold only lowercase letters, digits and hyphens, must start with a letter or digit, and may be at most 63 characters long.")
	}
	return nil
}

func checkAddress(addr string) *FieldError {
	if addr == "" {
		return fieldError("address", "address is required for an ssh server. Give its host name or IP address.")
	}
	if !validAddress(addr) {
		return fieldError("address", "address must be a host name or an IP address, such as web-1.example.com or 192.0.2.10.")
	}
	return nil
}

func checkSSHUser(u string) *FieldError {
	if u == "" {
		return fieldError("ssh_user", "ssh_user is required for an ssh server. Give the user mangest logs in as.")
	}
	if !userPattern.MatchString(u) {
		return fieldError("ssh_user", "ssh_user must be a user name of letters, digits, dots, hyphens and underscores, at most 64 characters, not starting with a dot or hyphen.")
	}
	return nil
}

func checkSSHPort(p int) *FieldError {
	if p < 1 || p > 65535 {
		return fieldError("ssh_port", "ssh_port must be a number from 1 to 65535. Leave it out to use 22.")
	}
	return nil
}

// validAddress takes an IP address or a host name made of dot-separated
// labels. A name cannot start with a hyphen, so ssh never reads it as an
// option.
func validAddress(a string) bool {
	if net.ParseIP(a) != nil {
		return true
	}
	name := strings.TrimSuffix(a, ".")
	if name == "" || len(name) > 253 {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if !labelPattern.MatchString(label) {
			return false
		}
	}
	return true
}

// checkKeyPath takes an absolute path that ssh and Ansible pass on as it
// is. The file is not opened: its contents are never read.
func checkKeyPath(p string) *FieldError {
	if p == "" {
		return fieldError("ssh_key_path", "ssh_key_path is required for an ssh server. Give the full path of the private key file mangest logs in with.")
	}
	if !filepath.IsAbs(p) {
		return fieldError("ssh_key_path", "ssh_key_path must be a full path starting with /, such as /home/me/.ssh/id_ed25519.")
	}
	if len(p) > 4096 {
		return fieldError("ssh_key_path", "ssh_key_path is longer than 4096 characters.")
	}
	// The path is stored as sent. These are the few texts that cannot be
	// handed to ssh through Ansible and still name the same file.
	if ansible.CheckSSHPath(p) != nil {
		return &FieldError{Field: "ssh_key_path", Message: `ssh_key_path has text mangest cannot pass to ssh: a double quote, a backslash, a control character, "${", "{{", "{%" or "{#". Move or rename the key file.`}
	}
	return nil
}

// checkGroups returns the groups in the order sent, each once.
func checkGroups(in []string) ([]string, *FieldError) {
	out := []string{}
	seen := map[string]bool{}
	for _, g := range in {
		if !groupPattern.MatchString(g) {
			return nil, fieldError("groups", "Each entry in groups must start with a lowercase letter or underscore and hold only lowercase letters, digits and underscores. %q does not.", g)
		}
		if g == "all" || g == "ungrouped" {
			return nil, fieldError("groups", "groups may not include %q: Ansible gives that group its own meaning.", g)
		}
		if !seen[g] {
			seen[g] = true
			out = append(out, g)
		}
	}
	return out, nil
}
