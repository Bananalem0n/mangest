package tasks

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// designExample is a task file with every kind of key the reader takes.
const designExample = `# .mangest/tasks/fetch-a-file.yml
name: Fetch a file
summary: Copy one file from each server and offer it as a download.
guidance: Use it when someone asks for a log or a config file from a server.
playbook: playbooks/fetch-file.yml
changes_servers: false
timeout_seconds: 600
fields:
  - variable: remote_path
    label: File on the server
    kind: text
    required: true
    help: An absolute path, such as /var/log/syslog.
  - variable: lines
    label: Last lines only
    kind: number
    default: 500
`

// Acceptance: the reader takes the example above; an unknown key,
// a wrong type, a field named ansible_x, a tag, an alias and a file of 64
// KiB are each unreadable, with a line where there is one.
func TestReadTaskFile(t *testing.T) {
	d, err := ReadFile([]byte(designExample))
	if err != nil {
		t.Fatal(err)
	}
	if d.Name != "Fetch a file" || d.ChangesServers || d.TimeoutSeconds != 600 || len(d.Fields) != 2 ||
		d.Fields[1].Default != json.Number("500") || !d.Fields[0].Required {
		t.Errorf("read %+v", d)
	}
	sample, err := os.ReadFile(filepath.Join("..", "..", "examples", "sample-repo-3", ".mangest", "tasks", "show-values.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFile(sample); err != nil {
		t.Errorf("the sample task file: %v", err)
	}
	cases := []struct {
		name, text, want string
	}{
		{"unknown key", "name: x\nnmae: y\nplaybook: p.yml\n", `Line 2: unknown key "nmae"`},
		{"wrong type", "name: x\nplaybook: p.yml\ntimeout_seconds: soon\n", "Line 3: timeout_seconds must be a whole number"},
		{"bool as text", "name: x\nplaybook: p.yml\nchanges_servers: \"no\"\n", "Line 3: changes_servers must be true or false"},
		{"reserved variable", "name: x\nplaybook: p.yml\nfields:\n  - variable: ansible_x\n    label: x\n    kind: text\n", "Line 4: mangest and Ansible keep"},
		{"tag", "name: !vault x\nplaybook: p.yml\n", "Line 1: the tag !vault"},
		{"explicit tag", "name: !!str x\nplaybook: p.yml\n", "Line 1: the tag !!str"},
		{"alias", "name: &n x\nplaybook: *n\n", "Line 1: an anchor"},
		{"no playbook", "name: x\n", "has no playbook"},
		{"two documents", "name: x\nplaybook: p.yml\n---\nname: y\n", "more than one YAML document"},
		{"not a mapping", "- name: x\n", "Line 1: The file must be a mapping"},
		{"unknown field key", "name: x\nplaybook: p.yml\nfields:\n  - variable: a\n    label: a\n    kind: text\n    secret: true\n", `Line 7: unknown key "secret" in a field`},
		{"too large", "name: x\nplaybook: p.yml\nsummary: " + strings.Repeat("a", 64<<10) + "\n", "may be at most"},
		{"leaves the repository", "name: x\nplaybook: ../p.yml\n", "Line 2: playbook must be the path"},
	}
	for _, c := range cases {
		_, err := ReadFile([]byte(c.text))
		var fe *FileError
		if !errors.As(err, &fe) || !strings.Contains(fe.Message, c.want) {
			t.Errorf("%s: %v, want an error with %q", c.name, err, c.want)
		}
	}
}

// Acceptance: the file a task downloads as reads back to the same
// definition.
func TestDownloadReadsBack(t *testing.T) {
	d := Definition{Playbook: "playbooks/a.yml", Name: "A: task", Summary: "One line.", Guidance: "Two\nlines.",
		ChangesServers: true, TimeoutSeconds: 60, Fields: []Field{
			{Variable: "n", Label: "N", Kind: KindNumber, Default: json.Number("2.5"), Choices: []any{}},
			{Variable: "c", Label: "C", Kind: KindChoice, Choices: []any{"yes", json.Number("3")}, Default: "yes", Help: "h", Required: true},
			{Variable: "y", Label: "Y", Kind: KindYesNo, Default: false, Choices: []any{}},
			{Variable: "t", Label: "T", Kind: KindText, Default: "123", Choices: []any{}},
		}}
	text, err := WriteFile(d)
	if err != nil {
		t.Fatal(err)
	}
	back, err := ReadFile(text)
	if err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	if !reflect.DeepEqual(back, d) {
		t.Errorf("read back\n%+v\nwant\n%+v\nfile:\n%s", back, d, text)
	}
	if _, ok := SlugOfFile(".mangest/tasks/fetch-a-file.yml"); !ok {
		t.Error("a task file's name is not a slug")
	}
	for _, p := range []string{".mangest/tasks/Bad.yml", ".mangest/tasks/a.yaml", ".mangest/tasks/sub/a.yml", "a.yml"} {
		if _, ok := SlugOfFile(p); ok {
			t.Errorf("%s taken as a task file", p)
		}
	}
}
