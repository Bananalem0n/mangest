// Package tasks keeps tasks: a playbook with a name, a description, a form
// and a rule for who may run it (docs/api-slice-3.md). Each save of a
// task's definition is kept as a version.
package tasks

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"mangest/internal/credentials"
)

// Limits from docs/api-slice-3.md, "Task object" and "Form fields".
const (
	MaxName        = 80
	MaxSummary     = 200
	MaxGuidance    = 2000
	MaxNote        = 200
	MaxFields      = 50
	MaxVariable    = 64
	MaxLabel       = 80
	MaxHelp        = 500
	MaxChoices     = 100
	DefaultTimeout = 1800
	MaxTimeout     = 86400
)

// Kinds of form field.
const (
	KindText       = "text"
	KindNumber     = "number"
	KindYesNo      = "yes_no"
	KindChoice     = "choice"
	KindCredential = "credential"
)

var kinds = []string{KindText, KindNumber, KindYesNo, KindChoice, KindCredential}

var (
	slugPattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	variablePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// Field is one field of a task's form. Default and each choice are nil, a
// string, a json.Number or a bool.
type Field struct {
	Variable       string `json:"variable"`
	Label          string `json:"label"`
	Kind           string `json:"kind"`
	Default        any    `json:"default"`
	Choices        []any  `json:"choices"`
	Help           string `json:"help"`
	Required       bool   `json:"required"`
	CredentialKind string `json:"credential_kind,omitempty"`
	CredentialID   *int64 `json:"credential_id,omitempty"`
}

// Definition is what a version holds: the task's text and form. Who may
// run the task is not part of it.
type Definition struct {
	Playbook       string   `json:"playbook"`
	Name           string   `json:"name"`
	Summary        string   `json:"summary"`
	Guidance       string   `json:"guidance"`
	ChangesServers bool     `json:"changes_servers"`
	TimeoutSeconds int      `json:"timeout_seconds"`
	Fields         []Field  `json:"fields"`
	Evidence       *Catalog `json:"evidence,omitempty"`
}

// definitionKeys are Definition's JSON names, in the order a version's
// changes are worked out.
var definitionKeys = []string{"playbook", "name", "summary", "guidance", "changes_servers", "timeout_seconds", "fields", "evidence"}

// FieldError is a field that is missing or breaks its rule. Field is the
// contract's name for it, such as "fields.1.variable".
type FieldError struct {
	Field   string
	Message string
}

func (e *FieldError) Error() string { return e.Field + ": " + e.Message }

func fieldError(field, format string, args ...any) *FieldError {
	return &FieldError{Field: field, Message: fmt.Sprintf(format, args...)}
}

// encode is the definition as stored in task_versions.definition_json.
func (d Definition) encode() (string, error) {
	if d.Fields == nil {
		d.Fields = []Field{}
	}
	for i := range d.Fields {
		if d.Fields[i].Choices == nil {
			d.Fields[i].Choices = []any{}
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(d); err != nil {
		return "", fmt.Errorf("encode task definition: %w", err)
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

// decodeDefinition reads definition_json, numbers kept as written.
func decodeDefinition(text string) (Definition, error) {
	var d Definition
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	if err := dec.Decode(&d); err != nil {
		return Definition{}, fmt.Errorf("read task definition: %w", err)
	}
	if d.Fields == nil {
		d.Fields = []Field{}
	}
	for i := range d.Fields {
		if d.Fields[i].Choices == nil {
			d.Fields[i].Choices = []any{}
		}
	}
	return d, nil
}

// changesBetween maps each definition key whose value differs between a
// and b to [a's, b's], as JSON.
func changesBetween(a, b Definition) (map[string][2]json.RawMessage, error) {
	ea, err := a.encode()
	if err != nil {
		return nil, err
	}
	eb, err := b.encode()
	if err != nil {
		return nil, err
	}
	var ma, mb map[string]json.RawMessage
	if err := json.Unmarshal([]byte(ea), &ma); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(eb), &mb); err != nil {
		return nil, err
	}
	out := map[string][2]json.RawMessage{}
	for _, k := range definitionKeys {
		if !bytes.Equal(ma[k], mb[k]) {
			out[k] = [2]json.RawMessage{ma[k], mb[k]}
		}
	}
	return out, nil
}

// cleanText checks a one-line text: trimmed of spaces, at most limit
// characters, no control characters. required refuses "".
func cleanText(field, text string, limit int, required bool) (string, *FieldError) {
	text = strings.Trim(text, " ")
	n := utf8.RuneCountInString(text)
	switch {
	case !utf8.ValidString(text):
		return "", fieldError(field, "%s must be valid UTF-8 text.", field)
	case n == 0 && required:
		return "", fieldError(field, "%s is required.", field)
	case n > limit:
		return "", fieldError(field, "%s is %d characters long; it may be at most %d.", field, n, limit)
	}
	if strings.IndexFunc(text, unicode.IsControl) >= 0 {
		return "", fieldError(field, "%s may not hold a control character such as a tab or a line break.", field)
	}
	return text, nil
}

// cleanLongText checks a text of several lines: at most limit characters,
// no control characters other than line breaks and tabs.
func cleanLongText(field, text string, limit int) (string, *FieldError) {
	text = strings.TrimSpace(text)
	n := utf8.RuneCountInString(text)
	switch {
	case !utf8.ValidString(text):
		return "", fieldError(field, "%s must be valid UTF-8 text.", field)
	case n > limit:
		return "", fieldError(field, "%s is %d characters long; it may be at most %d.", field, n, limit)
	}
	if strings.IndexFunc(text, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' }) >= 0 {
		return "", fieldError(field, "%s may not hold a control character other than a line break or a tab.", field)
	}
	return text, nil
}

// CheckPlaybookPath reports whether p is a path inside a repository: not
// empty, relative, with "/" and no ".." part.
func CheckPlaybookPath(p string) bool {
	if p == "" || strings.ContainsAny(p, "\\\x00") || strings.HasPrefix(p, "/") {
		return false
	}
	return path.Clean(p) == p && p != "." && !strings.HasPrefix(p, "../") && p != ".."
}

// Check validates d by the contract's rules and returns it cleaned: texts
// trimmed, empty lists made [].
func (d Definition) Check() (Definition, *FieldError) {
	var ferr *FieldError
	if !CheckPlaybookPath(d.Playbook) {
		return d, fieldError("playbook", "playbook must be the path of a playbook in the repository, such as playbooks/ping.yml.")
	}
	if d.Name, ferr = cleanText("name", d.Name, MaxName, true); ferr != nil {
		return d, ferr
	}
	if d.Summary, ferr = cleanText("summary", d.Summary, MaxSummary, false); ferr != nil {
		return d, ferr
	}
	if d.Guidance, ferr = cleanLongText("guidance", d.Guidance, MaxGuidance); ferr != nil {
		return d, ferr
	}
	if d.TimeoutSeconds < 1 || d.TimeoutSeconds > MaxTimeout {
		return d, fieldError("timeout_seconds", "timeout_seconds must be a whole number from 1 to %d.", MaxTimeout)
	}
	if d.Fields == nil {
		d.Fields = []Field{}
	}
	if len(d.Fields) > MaxFields {
		return d, fieldError("fields", "A form may have at most %d fields; this one has %d.", MaxFields, len(d.Fields))
	}
	seen := map[string]bool{}
	out := make([]Field, len(d.Fields))
	for i, f := range d.Fields {
		cf, ferr := checkField(i, f)
		if ferr != nil {
			return d, ferr
		}
		if seen[cf.Variable] {
			return d, fieldError(fmt.Sprintf("fields.%d.variable", i), "The form already has a field for %s. Each variable may have one field.", cf.Variable)
		}
		seen[cf.Variable] = true
		out[i] = cf
	}
	d.Fields = out
	if d.Evidence != nil {
		if d.Evidence, ferr = d.Evidence.Validate(); ferr != nil {
			return d, ferr
		}
	}
	return d, nil
}

func checkField(i int, f Field) (Field, *FieldError) {
	name := func(n string) string { return fmt.Sprintf("fields.%d.%s", i, n) }
	switch {
	case f.Variable == "":
		return f, fieldError(name("variable"), "%s is required: the name of the variable the playbook receives.", name("variable"))
	case len(f.Variable) > MaxVariable || !variablePattern.MatchString(f.Variable):
		return f, fieldError(name("variable"), "%s must be a variable name of letters, digits and _, at most %d long, not starting with a digit.", name("variable"), MaxVariable)
	case strings.HasPrefix(f.Variable, "ansible_") || strings.HasPrefix(f.Variable, "mangest_"):
		return f, fieldError(name("variable"), "mangest and Ansible keep variable names that start with ansible_ or mangest_ for themselves. Rename %s.", f.Variable)
	}
	var ferr *FieldError
	if f.Label, ferr = cleanText(name("label"), f.Label, MaxLabel, true); ferr != nil {
		return f, ferr
	}
	if f.Help, ferr = cleanLongText(name("help"), f.Help, MaxHelp); ferr != nil {
		return f, ferr
	}
	found := false
	for _, k := range kinds {
		found = found || f.Kind == k
	}
	if !found {
		return f, fieldError(name("kind"), "%s must be one of %s.", name("kind"), strings.Join(kinds, ", "))
	}
	if f.Choices == nil {
		f.Choices = []any{}
	}
	if f.Kind == KindChoice {
		if len(f.Choices) == 0 {
			return f, fieldError(name("choices"), "A choice field needs at least one choice.")
		}
		if len(f.Choices) > MaxChoices {
			return f, fieldError(name("choices"), "A choice field may have at most %d choices.", MaxChoices)
		}
		for j, c := range f.Choices {
			switch c.(type) {
			case string, json.Number:
			default:
				return f, fieldError(name("choices"), "Choice %d must be a text or a number.", j+1)
			}
			for _, earlier := range f.Choices[:j] {
				if sameValue(earlier, c) {
					return f, fieldError(name("choices"), "The choice %v is listed twice.", c)
				}
			}
		}
	} else if len(f.Choices) > 0 {
		return f, fieldError(name("choices"), "Only a choice field has choices. Remove them, or make the field's kind choice.")
	}
	if f.Kind == KindCredential {
		if f.CredentialKind == "" {
			f.CredentialKind = credentials.KindSecret
		}
		if !credentials.ValidKind(f.CredentialKind) {
			return f, fieldError(name("credential_kind"), "%s must be a supported credential kind.", name("credential_kind"))
		}
		if f.Default != nil {
			return f, fieldError(name("default"), "A credential field cannot hold a plain default value.")
		}
		if f.CredentialID != nil && *f.CredentialID < 1 {
			return f, fieldError(name("credential_id"), "%s must be a positive credential id.", name("credential_id"))
		}
	} else {
		if f.CredentialKind != "" {
			return f, fieldError(name("credential_kind"), "Only a credential field has credential_kind.")
		}
		if f.CredentialID != nil {
			return f, fieldError(name("credential_id"), "Only a credential field has credential_id.")
		}
	}
	if f.Default != nil {
		if msg := checkValue(f, f.Default); msg != "" {
			return f, fieldError(name("default"), "The default %s", msg)
		}
	}
	return f, nil
}

// checkValue returns "" when v fits field f, and the end of a sentence
// saying why it does not otherwise.
func checkValue(f Field, v any) string {
	switch f.Kind {
	case KindText:
		if _, ok := v.(string); !ok {
			return "must be a text."
		}
	case KindNumber:
		n, ok := v.(json.Number)
		if !ok {
			return "must be a number."
		}
		x, err := strconv.ParseFloat(string(n), 64)
		if err != nil || math.IsInf(x, 0) {
			return "must be a number a 64-bit float holds."
		}
	case KindYesNo:
		if _, ok := v.(bool); !ok {
			return "must be true or false."
		}
	case KindChoice:
		for _, c := range f.Choices {
			if sameValue(c, v) {
				return ""
			}
		}
		return "must be one of the field's choices."
	}
	return ""
}

// sameValue compares two values of a form: equal JSON, and numbers by
// value.
func sameValue(a, b any) bool {
	na, aok := a.(json.Number)
	nb, bok := b.(json.Number)
	if aok && bok {
		x, err1 := strconv.ParseFloat(string(na), 64)
		y, err2 := strconv.ParseFloat(string(nb), 64)
		if err1 == nil && err2 == nil {
			return x == y
		}
		return na == nb
	}
	return a == b
}

// Arguments checks values against the form (docs/api-slice-3.md, "Run a
// task", step 4) and returns the arguments to give Ansible: the values,
// with each field not sent at its default, and fields left without a
// value left out. values must be decoded with json.Decoder.UseNumber.
func (d Definition) Arguments(values map[string]any) (map[string]any, *FieldError) {
	known := map[string]bool{}
	for _, f := range d.Fields {
		known[f.Variable] = true
	}
	var unknown []string
	for k := range values {
		if !known[k] {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		first := unknown[0]
		for _, u := range unknown {
			first = min(first, u)
		}
		return nil, fieldError("values."+first, "The task's form has no field %s. Send only the form's fields.", first)
	}
	out := map[string]any{}
	for _, f := range d.Fields {
		if f.Kind == KindCredential {
			continue
		}
		v, sent := values[f.Variable]
		if !sent {
			v = f.Default
		}
		field := "values." + f.Variable
		if v == nil {
			if f.Required {
				return nil, fieldError(field, "%s is required. Fill in %q.", f.Variable, f.Label)
			}
			continue
		}
		if msg := checkValue(f, v); msg != "" {
			return nil, fieldError(field, "%s %s", f.Variable, msg)
		}
		if s, ok := v.(string); ok && f.Required && s == "" {
			return nil, fieldError(field, "%s is required. Fill in %q.", f.Variable, f.Label)
		}
		out[f.Variable] = v
	}
	return out, nil
}
