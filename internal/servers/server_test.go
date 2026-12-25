package servers

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func str(s string) Optional[string] { return Some(s) }
func num(n int) Optional[int]       { return Some(n) }
func yes() Optional[bool]           { return Some(true) }
func null[T any]() Optional[T]      { return Optional[T]{Sent: true, Null: true} }

func sshInput() Input {
	return Input{
		Name:       str("web-1"),
		Connection: str("ssh"),
		Address:    str("192.0.2.10"),
		SSHUser:    str("deploy"),
		SSHKeyPath: str("/home/me/.ssh/id_ed25519"),
	}
}

func localInput() Input {
	return Input{Name: str("this-machine"), Connection: str("local")}
}

// The request body decodes into Input telling apart a field left out, one
// sent as null and one sent with a value.
func TestInputTellsLeftOutFromNull(t *testing.T) {
	var in Input
	body := `{"name": "a", "connection": "local", "ssh_user": null, "ssh_port": null, "groups": ["web"]}`
	if err := json.Unmarshal([]byte(body), &in); err != nil {
		t.Fatal(err)
	}
	if in.Name != str("a") {
		t.Errorf("name %+v", in.Name)
	}
	if in.SSHUser != null[string]() || in.SSHPort != null[int]() {
		t.Errorf("null fields decoded as %+v, %+v", in.SSHUser, in.SSHPort)
	}
	if in.SSHKeyPath != (Optional[string]{}) || in.Address != (Optional[string]{}) || in.UsesSudo != (Optional[bool]{}) {
		t.Errorf("left-out fields decoded as %+v, %+v, %+v", in.SSHKeyPath, in.Address, in.UsesSudo)
	}
	if !in.Groups.Sent || in.Groups.Null || strings.Join(in.Groups.Value, ",") != "web" {
		t.Errorf("groups %+v", in.Groups)
	}

	// A wrong type is still reported with the field's name, so the API can
	// name it.
	err := json.Unmarshal([]byte(`{"ssh_port": "22"}`), &in)
	var typ *json.UnmarshalTypeError
	if !errors.As(err, &typ) || typ.Field != "ssh_port" {
		t.Errorf("err %v, want a type error for ssh_port", err)
	}
	err = json.Unmarshal([]byte(`{"groups": ["web", 1]}`), &in)
	if !errors.As(err, &typ) || typ.Field != "groups.1" {
		t.Errorf("err %v, want a type error for groups.1", err)
	}
}

func TestValidateFillsDefaults(t *testing.T) {
	s, err := sshInput().Validate()
	if err != nil {
		t.Fatal(err)
	}
	if s.SSHPort != 22 || s.Groups == nil || len(s.Groups) != 0 || s.UsesSudo || s.Address != "192.0.2.10" {
		t.Errorf("ssh server %+v", s)
	}

	in := localInput()
	in.Address = str("")
	in.Groups = Some([]string{"web", "_db", "web", "app2"})
	in.UsesSudo = yes()
	s, err = in.Validate()
	if err != nil {
		t.Fatal(err)
	}
	if s.Address != "" || s.SSHUser != "" || s.SSHPort != 0 || s.SSHKeyPath != "" || !s.UsesSudo {
		t.Errorf("local server %+v", s)
	}
	if got := strings.Join(s.Groups, ","); got != "web,_db,app2" {
		t.Errorf("groups %q, want each once in the order sent", got)
	}
}

func TestValidateAcceptsAddresses(t *testing.T) {
	for _, a := range []string{"192.0.2.10", "2001:db8::1", "::1", "web-1", "web-1.example.com", "web-1.example.com.", "my_host.lan", "10"} {
		in := sshInput()
		in.Address = str(a)
		if _, err := in.Validate(); err != nil {
			t.Errorf("address %q: %v", a, err)
		}
	}
	for _, p := range []int{1, 22, 2222, 65535} {
		in := sshInput()
		in.SSHPort = num(p)
		if s, err := in.Validate(); err != nil || s.SSHPort != p {
			t.Errorf("port %d: %v, %d", p, err, s.SSHPort)
		}
	}
}

// The contract asks only for an absolute path. These are kept exactly as
// sent; escaping them for ssh is the inventory's job.
func TestValidateKeepsKeyPathsAsSent(t *testing.T) {
	for _, p := range []string{
		"/fixture/100%-key", "/keys/%d/%h", "/keys/id with space", "/keys/it's", "/keys/a{b}", "/keys/$HOME", "/keys/{x}%",
	} {
		in := sshInput()
		in.SSHKeyPath = str(p)
		s, err := in.Validate()
		if err != nil {
			t.Errorf("key path %q: %v", p, err)
			continue
		}
		if s.SSHKeyPath != p {
			t.Errorf("key path %q kept as %q", p, s.SSHKeyPath)
		}
		if s.AnsibleHost().KeyFile != p {
			t.Errorf("key path %q handed on as %q", p, s.AnsibleHost().KeyFile)
		}
	}
}

// Every rule in docs/api.md's field table, broken one at a time.
func TestValidateNamesTheBadField(t *testing.T) {
	cases := []struct {
		name  string
		field string
		edit  func(*Input)
	}{
		{"name missing", "name", func(in *Input) { in.Name = Optional[string]{} }},
		{"name null", "name", func(in *Input) { in.Name = null[string]() }},
		{"name empty", "name", func(in *Input) { in.Name = str("") }},
		{"name uppercase", "name", func(in *Input) { in.Name = str("Web-1") }},
		{"name starts with hyphen", "name", func(in *Input) { in.Name = str("-web") }},
		{"name underscore", "name", func(in *Input) { in.Name = str("web_1") }},
		{"name space", "name", func(in *Input) { in.Name = str("web 1") }},
		{"name 64 characters", "name", func(in *Input) { in.Name = str(strings.Repeat("a", 64)) }},
		{"connection missing", "connection", func(in *Input) { in.Connection = Optional[string]{} }},
		{"connection null", "connection", func(in *Input) { in.Connection = null[string]() }},
		{"connection empty", "connection", func(in *Input) { in.Connection = str("") }},
		{"connection unknown", "connection", func(in *Input) { in.Connection = str("winrm") }},
		{"connection uppercase", "connection", func(in *Input) { in.Connection = str("SSH") }},
		{"address missing for ssh", "address", func(in *Input) { in.Address = Optional[string]{} }},
		{"address null for ssh", "address", func(in *Input) { in.Address = null[string]() }},
		{"address empty for ssh", "address", func(in *Input) { in.Address = str("") }},
		{"address like an option", "address", func(in *Input) { in.Address = str("-oProxyCommand=touch") }},
		{"address with space", "address", func(in *Input) { in.Address = str("web 1") }},
		{"address with user", "address", func(in *Input) { in.Address = str("root@web-1") }},
		{"address empty label", "address", func(in *Input) { in.Address = str("web..example.com") }},
		{"address label ends in hyphen", "address", func(in *Input) { in.Address = str("web-.example.com") }},
		{"address with template", "address", func(in *Input) { in.Address = str("{{x}}") }},
		{"address for local", "address", func(in *Input) { *in = localInput(); in.Address = str("192.0.2.10") }},
		{"address null for local", "address", func(in *Input) { *in = localInput(); in.Address = null[string]() }},
		{"ssh_user missing for ssh", "ssh_user", func(in *Input) { in.SSHUser = Optional[string]{} }},
		{"ssh_user null for ssh", "ssh_user", func(in *Input) { in.SSHUser = null[string]() }},
		{"ssh_user empty for ssh", "ssh_user", func(in *Input) { in.SSHUser = str("") }},
		{"ssh_user like an option", "ssh_user", func(in *Input) { in.SSHUser = str("-oX") }},
		{"ssh_user with space", "ssh_user", func(in *Input) { in.SSHUser = str("de ploy") }},
		{"ssh_user too long", "ssh_user", func(in *Input) { in.SSHUser = str(strings.Repeat("u", 65)) }},
		{"ssh_user for local", "ssh_user", func(in *Input) { *in = localInput(); in.SSHUser = str("deploy") }},
		{"ssh_user empty for local", "ssh_user", func(in *Input) { *in = localInput(); in.SSHUser = str("") }},
		{"ssh_user null for local", "ssh_user", func(in *Input) { *in = localInput(); in.SSHUser = null[string]() }},
		{"ssh_port 0", "ssh_port", func(in *Input) { in.SSHPort = num(0) }},
		{"ssh_port negative", "ssh_port", func(in *Input) { in.SSHPort = num(-22) }},
		{"ssh_port 65536", "ssh_port", func(in *Input) { in.SSHPort = num(65536) }},
		{"ssh_port null for ssh", "ssh_port", func(in *Input) { in.SSHPort = null[int]() }},
		{"ssh_port for local", "ssh_port", func(in *Input) { *in = localInput(); in.SSHPort = num(22) }},
		{"ssh_port null for local", "ssh_port", func(in *Input) { *in = localInput(); in.SSHPort = null[int]() }},
		{"ssh_key_path missing for ssh", "ssh_key_path", func(in *Input) { in.SSHKeyPath = Optional[string]{} }},
		{"ssh_key_path null for ssh", "ssh_key_path", func(in *Input) { in.SSHKeyPath = null[string]() }},
		{"ssh_key_path empty for ssh", "ssh_key_path", func(in *Input) { in.SSHKeyPath = str("") }},
		{"ssh_key_path relative", "ssh_key_path", func(in *Input) { in.SSHKeyPath = str(".ssh/id_ed25519") }},
		{"ssh_key_path from home", "ssh_key_path", func(in *Input) { in.SSHKeyPath = str("~/.ssh/id_ed25519") }},
		{"ssh_key_path with quote", "ssh_key_path", func(in *Input) { in.SSHKeyPath = str(`/keys/a"b`) }},
		{"ssh_key_path with backslash", "ssh_key_path", func(in *Input) { in.SSHKeyPath = str(`/keys/a\\b`) }},
		{"ssh_key_path ending in backslash", "ssh_key_path", func(in *Input) { in.SSHKeyPath = str(`/keys/a\`) }},
		{"ssh_key_path with environment variable", "ssh_key_path", func(in *Input) { in.SSHKeyPath = str("/keys/${HOME}/id") }},
		{"ssh_key_path with template", "ssh_key_path", func(in *Input) { in.SSHKeyPath = str("/keys/{{ lookup('pipe','id') }}") }},
		{"ssh_key_path with template block", "ssh_key_path", func(in *Input) { in.SSHKeyPath = str("/keys/{% if true %}x{% endif %}") }},
		{"ssh_key_path with template comment", "ssh_key_path", func(in *Input) { in.SSHKeyPath = str("/keys/{# x #}") }},
		{"ssh_key_path with newline", "ssh_key_path", func(in *Input) { in.SSHKeyPath = str("/keys/a\nb") }},
		{"ssh_key_path too long", "ssh_key_path", func(in *Input) { in.SSHKeyPath = str("/" + strings.Repeat("k", 4096)) }},
		{"ssh_key_path for local", "ssh_key_path", func(in *Input) { *in = localInput(); in.SSHKeyPath = str("/k") }},
		{"ssh_key_path empty for local", "ssh_key_path", func(in *Input) { *in = localInput(); in.SSHKeyPath = str("") }},
		{"ssh_key_path null for local", "ssh_key_path", func(in *Input) { *in = localInput(); in.SSHKeyPath = null[string]() }},
		{"group uppercase", "groups", func(in *Input) { in.Groups = Some([]string{"Web"}) }},
		{"group starts with digit", "groups", func(in *Input) { in.Groups = Some([]string{"1web"}) }},
		{"group with hyphen", "groups", func(in *Input) { in.Groups = Some([]string{"web-1"}) }},
		{"group empty", "groups", func(in *Input) { in.Groups = Some([]string{"web", ""}) }},
		{"group all", "groups", func(in *Input) { in.Groups = Some([]string{"all"}) }},
		{"group ungrouped", "groups", func(in *Input) { in.Groups = Some([]string{"ungrouped"}) }},
		{"groups null", "groups", func(in *Input) { in.Groups = null[[]string]() }},
		{"uses_sudo null", "uses_sudo", func(in *Input) { in.UsesSudo = null[bool]() }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := sshInput()
			c.edit(&in)
			_, err := in.Validate()
			if err == nil {
				t.Fatal("accepted")
			}
			if err.Field != c.field {
				t.Errorf("field %q, want %q (%s)", err.Field, c.field, err.Message)
			}
			if !strings.Contains(err.Message, c.field) {
				t.Errorf("message %q does not name %s", err.Message, c.field)
			}
		})
	}
}
