package tasks

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"
)

// Task files: docs/api-slice-3.md, "Task files".
const (
	// FilesFolder holds a repository's task files.
	FilesFolder = ".mangest/tasks"
	// MaxFileSize is the largest task file read. git's answer to mangest
	// is held to 64 KiB, so a file must be smaller than that.
	MaxFileSize = 64<<10 - 1
)

// FileError is a task file that cannot be read. Message is one plain
// sentence that starts with the line, when there is one.
type FileError struct {
	Line    int
	Message string
}

func (e *FileError) Error() string { return e.Message }

func fileError(line int, format string, args ...any) *FileError {
	msg := fmt.Sprintf(format, args...)
	if line > 0 {
		msg = fmt.Sprintf("Line %d: %s", line, msg)
	}
	return &FileError{Line: line, Message: msg}
}

// SlugOfFile is the slug a task file's name gives, and false when the
// file is not a task file: not directly in FilesFolder, not ending in .yml,
// or a name that is not a slug.
func SlugOfFile(p string) (string, bool) {
	name, ok := strings.CutPrefix(p, FilesFolder+"/")
	if !ok || strings.Contains(name, "/") {
		return "", false
	}
	slug, ok := strings.CutSuffix(name, ".yml")
	if !ok || !slugPattern.MatchString(slug) {
		return "", false
	}
	return slug, true
}

// ReadFile reads a task file into a definition and checks it as a request
// is checked. It reads YAML as a tree and evaluates nothing: a tag, an
// anchor, an alias, a key that is not in the list or a value of the wrong
// type is a *FileError with its line.
func ReadFile(content []byte) (Definition, error) {
	if len(content) > MaxFileSize {
		return Definition{}, fileError(0, "The file is %d bytes; a task file may be at most %d.", len(content), MaxFileSize)
	}
	dec := yaml.NewDecoder(bytes.NewReader(content))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return Definition{}, fileError(0, "The file is empty. Give at least name and playbook.")
		}
		return Definition{}, fileError(0, "The file is not valid YAML: %s.", strings.TrimPrefix(err.Error(), "yaml: "))
	}
	var more yaml.Node
	if err := dec.Decode(&more); !errors.Is(err, io.EOF) {
		return Definition{}, fileError(more.Line, "The file holds more than one YAML document. Keep one task per file.")
	}
	if len(doc.Content) != 1 {
		return Definition{}, fileError(0, "The file is empty. Give at least name and playbook.")
	}
	top := doc.Content[0]
	if err := plain(top); err != nil {
		return Definition{}, err
	}
	if top.Kind != yaml.MappingNode {
		return Definition{}, fileError(top.Line, "The file must be a mapping of keys such as name and playbook.")
	}
	d := Definition{ChangesServers: true, TimeoutSeconds: DefaultTimeout, Fields: []Field{}}
	seen := map[string]bool{}
	for i := 0; i < len(top.Content); i += 2 {
		k, v := top.Content[i], top.Content[i+1]
		key, err := keyOf(k, seen)
		if err != nil {
			return Definition{}, err
		}
		if err := plain(v); err != nil {
			return Definition{}, err
		}
		switch key {
		case "name":
			d.Name, err = stringOf(key, v)
		case "summary":
			d.Summary, err = stringOf(key, v)
		case "guidance":
			d.Guidance, err = stringOf(key, v)
		case "playbook":
			d.Playbook, err = stringOf(key, v)
		case "changes_servers":
			d.ChangesServers, err = boolOf(key, v)
		case "timeout_seconds":
			d.TimeoutSeconds, err = intOf(key, v)
		case "fields":
			d.Fields, err = fieldsOf(v)
		case "evidence":
			d.Evidence, err = evidenceOf(v)
		default:
			return Definition{}, fileError(k.Line, "unknown key %q. A task file may have name, summary, guidance, playbook, changes_servers, timeout_seconds, fields and evidence.", key)
		}
		if err != nil {
			return Definition{}, err
		}
	}
	for _, need := range []string{"name", "playbook"} {
		if !seen[need] {
			return Definition{}, fileError(0, "The file has no %s. A task file needs name and playbook.", need)
		}
	}
	checked, ferr := d.Check()
	if ferr != nil {
		return Definition{}, fileError(lineOf(top, ferr.Field), "%s", ferr.Message)
	}
	return checked, nil
}

// lineOf finds the line of the key a definition's field name starts with,
// such as fields.1.variable, or 0.
func lineOf(top *yaml.Node, field string) int {
	parts := strings.Split(field, ".")
	n := top
	line := 0
	for _, p := range parts {
		switch n.Kind {
		case yaml.MappingNode:
			found := false
			for i := 0; i < len(n.Content); i += 2 {
				if n.Content[i].Value == p {
					line, n, found = n.Content[i].Line, n.Content[i+1], true
					break
				}
			}
			if !found {
				return line
			}
		case yaml.SequenceNode:
			i, err := strconv.Atoi(p)
			if err != nil || i < 0 || i >= len(n.Content) {
				return line
			}
			n = n.Content[i]
			line = n.Line
		default:
			return line
		}
	}
	return line
}

// plain refuses an anchor, an alias or a tag a person wrote, anywhere in
// n: mangest reads a task file as plain data.
func plain(n *yaml.Node) error {
	if n.Kind == yaml.AliasNode {
		return fileError(n.Line, "an alias (*) is not allowed in a task file. Write the value out.")
	}
	if n.Anchor != "" {
		return fileError(n.Line, "an anchor (&) is not allowed in a task file.")
	}
	switch n.Tag {
	case "!!str", "!!int", "!!float", "!!bool", "!!null", "!!map", "!!seq":
	default:
		return fileError(n.Line, "the tag %s is not allowed in a task file. Write plain values.", n.Tag)
	}
	if n.Style&yaml.TaggedStyle != 0 {
		return fileError(n.Line, "the tag %s is not allowed in a task file. Write plain values.", n.Tag)
	}
	for _, c := range n.Content {
		if err := plain(c); err != nil {
			return err
		}
	}
	return nil
}

func keyOf(k *yaml.Node, seen map[string]bool) (string, error) {
	if k.Kind != yaml.ScalarNode || k.Tag != "!!str" {
		return "", fileError(k.Line, "every key must be a plain word such as name.")
	}
	if seen[k.Value] {
		return "", fileError(k.Line, "the key %q is given twice.", k.Value)
	}
	seen[k.Value] = true
	return k.Value, nil
}

func stringOf(key string, v *yaml.Node) (string, error) {
	if v.Kind != yaml.ScalarNode || v.Tag != "!!str" {
		return "", fileError(v.Line, "%s must be a text.", key)
	}
	return v.Value, nil
}

func boolOf(key string, v *yaml.Node) (bool, error) {
	if v.Kind != yaml.ScalarNode || v.Tag != "!!bool" {
		return false, fileError(v.Line, "%s must be true or false.", key)
	}
	b, err := strconv.ParseBool(strings.ToLower(v.Value))
	if err != nil {
		return false, fileError(v.Line, "%s must be true or false.", key)
	}
	return b, nil
}

func intOf(key string, v *yaml.Node) (int, error) {
	if v.Kind != yaml.ScalarNode || v.Tag != "!!int" {
		return 0, fileError(v.Line, "%s must be a whole number.", key)
	}
	n, err := strconv.ParseInt(strings.ReplaceAll(v.Value, "_", ""), 0, 64)
	if err != nil || n < math.MinInt32 || n > math.MaxInt32 {
		return 0, fileError(v.Line, "%s must be a whole number.", key)
	}
	return int(n), nil
}

// scalarOf reads a field's default or choice: nil, a string, a json.Number
// or a bool.
func scalarOf(key string, v *yaml.Node) (any, error) {
	if v.Kind != yaml.ScalarNode {
		return nil, fileError(v.Line, "%s must be a text, a number, true or false.", key)
	}
	switch v.Tag {
	case "!!null":
		return nil, nil
	case "!!str":
		return v.Value, nil
	case "!!bool":
		return boolOf(key, v)
	case "!!int":
		n, err := strconv.ParseInt(strings.ReplaceAll(v.Value, "_", ""), 0, 64)
		if err != nil {
			return nil, fileError(v.Line, "%s is a number mangest cannot read.", key)
		}
		return json.Number(strconv.FormatInt(n, 10)), nil
	case "!!float":
		f, err := strconv.ParseFloat(strings.ReplaceAll(v.Value, "_", ""), 64)
		if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
			return nil, fileError(v.Line, "%s is a number mangest cannot read.", key)
		}
		return json.Number(strconv.FormatFloat(f, 'g', -1, 64)), nil
	}
	return nil, fileError(v.Line, "%s must be a text, a number, true or false.", key)
}

func fieldsOf(v *yaml.Node) ([]Field, error) {
	if v.Kind != yaml.SequenceNode {
		return nil, fileError(v.Line, "fields must be a list.")
	}
	out := []Field{}
	for _, item := range v.Content {
		if item.Kind != yaml.MappingNode {
			return nil, fileError(item.Line, "each entry of fields must be a mapping with variable, label and kind.")
		}
		f := Field{Choices: []any{}}
		seen := map[string]bool{}
		for i := 0; i < len(item.Content); i += 2 {
			k, val := item.Content[i], item.Content[i+1]
			key, err := keyOf(k, seen)
			if err != nil {
				return nil, err
			}
			switch key {
			case "variable":
				f.Variable, err = stringOf(key, val)
			case "label":
				f.Label, err = stringOf(key, val)
			case "kind":
				f.Kind, err = stringOf(key, val)
			case "help":
				f.Help, err = stringOf(key, val)
			case "required":
				f.Required, err = boolOf(key, val)
			case "credential_kind":
				f.CredentialKind, err = stringOf(key, val)
			case "default":
				f.Default, err = scalarOf(key, val)
			case "choices":
				if val.Kind != yaml.SequenceNode {
					return nil, fileError(val.Line, "choices must be a list.")
				}
				for _, c := range val.Content {
					cv, err := scalarOf("each choice", c)
					if err != nil {
						return nil, err
					}
					f.Choices = append(f.Choices, cv)
				}
			default:
				return nil, fileError(k.Line, "unknown key %q in a field. A field may have variable, label, kind, default, choices, help, required and credential_kind.", key)
			}
			if err != nil {
				return nil, err
			}
		}
		out = append(out, f)
	}
	return out, nil
}

// fileField is a form field as a task file writes it.
type fileField struct {
	Variable       string `yaml:"variable"`
	Label          string `yaml:"label"`
	Kind           string `yaml:"kind"`
	CredentialKind string `yaml:"credential_kind,omitempty"`
	Default        any    `yaml:"default,omitempty"`
	Choices        []any  `yaml:"choices,omitempty"`
	Help           string `yaml:"help,omitempty"`
	Required       bool   `yaml:"required,omitempty"`
}

type fileTask struct {
	Name           string        `yaml:"name"`
	Summary        string        `yaml:"summary,omitempty"`
	Guidance       string        `yaml:"guidance,omitempty"`
	Playbook       string        `yaml:"playbook"`
	ChangesServers bool          `yaml:"changes_servers"`
	TimeoutSeconds int           `yaml:"timeout_seconds"`
	Fields         []fileField   `yaml:"fields,omitempty"`
	Evidence       *fileEvidence `yaml:"evidence,omitempty"`
}

// yamlValue turns a form value into one YAML writes as it is: a number as
// a number, not as the text json.Number holds.
func yamlValue(v any) any {
	n, ok := v.(json.Number)
	if !ok {
		return v
	}
	if i, err := n.Int64(); err == nil {
		return i
	}
	f, _ := n.Float64()
	return f
}

// WriteFile is the definition as a task file, which ReadFile reads back to
// the same definition.
func WriteFile(d Definition) ([]byte, error) {
	ft := fileTask{Name: d.Name, Summary: d.Summary, Guidance: d.Guidance, Playbook: d.Playbook,
		ChangesServers: d.ChangesServers, TimeoutSeconds: d.TimeoutSeconds, Evidence: toFileEvidence(d.Evidence)}
	for _, f := range d.Fields {
		ff := fileField{Variable: f.Variable, Label: f.Label, Kind: f.Kind, CredentialKind: f.CredentialKind, Default: yamlValue(f.Default),
			Help: f.Help, Required: f.Required}
		for _, c := range f.Choices {
			ff.Choices = append(ff.Choices, yamlValue(c))
		}
		ft.Fields = append(ft.Fields, ff)
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(ft); err != nil {
		return nil, fmt.Errorf("write task file: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("write task file: %w", err)
	}
	return buf.Bytes(), nil
}
