package tasks

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v4"
)

// Draft is a task form extracted statically from a playbook and any referenced
// roles' meta/argument_specs.yml files. Nothing is evaluated or saved.
type Draft struct {
	Playbook string   `json:"playbook"`
	Commit   string   `json:"commit"`
	Name     string   `json:"name"`
	Fields   []Field  `json:"fields"`
	Notes    []string `json:"notes"`
}

// DraftFromPlaybook inspects playbook content statically and extracts form
// fields from vars_prompt and referenced roles' meta/argument_specs.yml.
func DraftFromPlaybook(playbookPath, commit string, content []byte, readRoleSpec func(roleName string) ([]byte, bool)) (Draft, error) {
	out := Draft{
		Playbook: playbookPath,
		Commit:   commit,
		Fields:   []Field{},
		Notes:    []string{},
	}
	dec := yaml.NewDecoder(bytes.NewReader(content))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		return out, fmt.Errorf("parse playbook YAML: %w", err)
	}
	if len(doc.Content) == 0 {
		return out, nil
	}
	top := unwrapNode(doc.Content[0])
	if top == nil || top.Kind != yaml.SequenceNode {
		return out, nil
	}

	seenVars := map[string]bool{}
	seenNotes := map[string]bool{}
	addNote := func(msg string) {
		if msg != "" && !seenNotes[msg] {
			seenNotes[msg] = true
			out.Notes = append(out.Notes, msg)
		}
	}
	addField := func(f Field) {
		if seenVars[f.Variable] {
			return
		}
		checked, ferr := checkField(len(out.Fields), f)
		if ferr != nil {
			return
		}
		seenVars[f.Variable] = true
		out.Fields = append(out.Fields, checked)
	}

	var roles []string
	seenRoles := map[string]bool{}
	addRole := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" || strings.Contains(name, "/") || strings.Contains(name, "..") || seenRoles[name] {
			return
		}
		seenRoles[name] = true
		roles = append(roles, name)
	}

	for _, playNode := range top.Content {
		play := unwrapNode(playNode)
		if play == nil || play.Kind != yaml.MappingNode {
			continue
		}
		if out.Name == "" {
			if n := mapGet(play, "name"); n != nil && n.Kind == yaml.ScalarNode && n.Tag == "!!str" && !hasTemplate(n.Value) {
				if clean, ferr := cleanText("name", n.Value, MaxName, false); ferr == nil {
					out.Name = clean
				}
			}
		}
		extractVarsPrompt(mapGet(play, "vars_prompt"), addField, addNote)
		collectRoles(play, addRole)
	}

	if readRoleSpec != nil {
		for _, roleName := range roles {
			specBytes, ok := readRoleSpec(roleName)
			if !ok {
				continue
			}
			extractRoleArgumentSpecs(roleName, specBytes, addField, addNote)
		}
	}
	return out, nil
}

func extractVarsPrompt(node *yaml.Node, addField func(Field), addNote func(string)) {
	node = unwrapNode(node)
	if node == nil || node.Kind != yaml.SequenceNode {
		return
	}
	for _, item := range node.Content {
		item = unwrapNode(item)
		if item == nil {
			continue
		}
		if item.Kind == yaml.ScalarNode && item.Tag == "!!str" {
			v := strings.TrimSpace(item.Value)
			if !validDraftVariable(v, addNote) {
				continue
			}
			addField(Field{
				Variable: v,
				Label:    cleanDraftLabel(v),
				Kind:     KindText,
				Choices:  []any{},
			})
			continue
		}
		if item.Kind != yaml.MappingNode {
			continue
		}
		varName := scalarString(mapGet(item, "name"))
		if !validDraftVariable(varName, addNote) {
			continue
		}
		if scalarBool(mapGet(item, "private")) || scalarString(mapGet(item, "encrypt")) != "" {
			addNote(fmt.Sprintf("Prompt %q is private/encrypted and was omitted. Add a Credential field if you want mangest to supply it securely.", varName))
			continue
		}
		label := scalarString(mapGet(item, "prompt"))
		if label == "" || hasTemplate(label) {
			label = varName
		}
		f := Field{
			Variable: varName,
			Label:    cleanDraftLabel(label),
			Kind:     KindText,
			Choices:  []any{},
		}
		if defNode := mapGet(item, "default"); defNode != nil {
			defNode = unwrapNode(defNode)
			if defNode.Kind == yaml.ScalarNode && defNode.Tag != "!!null" {
				if defNode.Tag == "!!str" && hasTemplate(defNode.Value) {
					addNote(fmt.Sprintf("Prompt %q has a templated default, so its default was left blank.", varName))
				} else {
					switch defNode.Tag {
					case "!!bool":
						if b, err := strconv.ParseBool(strings.ToLower(defNode.Value)); err == nil {
							f.Kind = KindYesNo
							f.Default = b
						}
					case "!!int", "!!float":
						if num, ok := draftNumber(defNode); ok {
							f.Kind = KindNumber
							f.Default = num
						}
					default:
						f.Kind = KindText
						f.Default = defNode.Value
					}
				}
			}
		}
		addField(f)
	}
}

func collectRoles(play *yaml.Node, addRole func(string)) {
	if rolesNode := unwrapNode(mapGet(play, "roles")); rolesNode != nil && rolesNode.Kind == yaml.SequenceNode {
		for _, r := range rolesNode.Content {
			r = unwrapNode(r)
			if r == nil {
				continue
			}
			if r.Kind == yaml.ScalarNode && r.Tag == "!!str" {
				addRole(r.Value)
			} else if r.Kind == yaml.MappingNode {
				if name := scalarString(mapGet(r, "role")); name != "" {
					addRole(name)
				} else if name := scalarString(mapGet(r, "name")); name != "" {
					addRole(name)
				}
			}
		}
	}
	for _, section := range []string{"pre_tasks", "tasks", "post_tasks"} {
		seq := unwrapNode(mapGet(play, section))
		if seq == nil || seq.Kind != yaml.SequenceNode {
			continue
		}
		for _, t := range seq.Content {
			t = unwrapNode(t)
			if t == nil || t.Kind != yaml.MappingNode {
				continue
			}
			for _, modKey := range []string{"include_role", "ansible.builtin.include_role", "import_role", "ansible.builtin.import_role"} {
				mod := unwrapNode(mapGet(t, modKey))
				if mod != nil && mod.Kind == yaml.MappingNode {
					if name := scalarString(mapGet(mod, "name")); name != "" {
						addRole(name)
					}
				}
			}
		}
	}
}

func extractRoleArgumentSpecs(roleName string, specBytes []byte, addField func(Field), addNote func(string)) {
	dec := yaml.NewDecoder(bytes.NewReader(specBytes))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil || len(doc.Content) == 0 {
		return
	}
	top := unwrapNode(doc.Content[0])
	if top == nil || top.Kind != yaml.MappingNode {
		return
	}
	specs := unwrapNode(mapGet(top, "argument_specs"))
	if specs == nil || specs.Kind != yaml.MappingNode {
		return
	}
	entry := unwrapNode(mapGet(specs, "main"))
	if entry == nil {
		for i := 0; i+1 < len(specs.Content); i += 2 {
			if m := unwrapNode(specs.Content[i+1]); m != nil && m.Kind == yaml.MappingNode {
				entry = m
				break
			}
		}
	}
	if entry == nil || entry.Kind != yaml.MappingNode {
		return
	}
	options := unwrapNode(mapGet(entry, "options"))
	if options == nil || options.Kind != yaml.MappingNode {
		return
	}

	for i := 0; i+1 < len(options.Content); i += 2 {
		keyNode := unwrapNode(options.Content[i])
		optNode := unwrapNode(options.Content[i+1])
		if keyNode == nil || keyNode.Kind != yaml.ScalarNode || optNode == nil || optNode.Kind != yaml.MappingNode {
			continue
		}
		varName := strings.TrimSpace(keyNode.Value)
		if !validDraftVariable(varName, addNote) {
			continue
		}
		if scalarBool(mapGet(optNode, "no_log")) {
			addNote(fmt.Sprintf("Role %s option %q has no_log: true and was omitted. Add a Credential field if needed.", roleName, varName))
			continue
		}

		optType := strings.ToLower(scalarString(mapGet(optNode, "type")))
		switch optType {
		case "list", "dict", "raw", "jsonarg", "bytes", "bits":
			addNote(fmt.Sprintf("Skipped option %q from role %s: Ansible type %q cannot be represented as a scalar field.", varName, roleName, optType))
			continue
		}

		f := Field{
			Variable: varName,
			Label:    cleanDraftLabel(varName),
			Kind:     KindText,
			Choices:  []any{},
			Help:     cleanDraftHelp(descriptionText(mapGet(optNode, "description"))),
			Required: scalarBool(mapGet(optNode, "required")),
		}

		if choicesNode := unwrapNode(mapGet(optNode, "choices")); choicesNode != nil && choicesNode.Kind == yaml.SequenceNode && len(choicesNode.Content) > 0 {
			var parsedChoices []any
			validChoices := true
			for _, cn := range choicesNode.Content {
				cn = unwrapNode(cn)
				if cn == nil || cn.Kind != yaml.ScalarNode || cn.Tag == "!!null" {
					validChoices = false
					break
				}
				switch cn.Tag {
				case "!!int", "!!float":
					num, ok := draftNumber(cn)
					if !ok {
						validChoices = false
					} else {
						parsedChoices = append(parsedChoices, num)
					}
				case "!!str":
					parsedChoices = append(parsedChoices, cn.Value)
				default:
					parsedChoices = append(parsedChoices, cn.Value)
				}
			}
			if validChoices && len(parsedChoices) > 0 && len(parsedChoices) <= MaxChoices {
				f.Kind = KindChoice
				f.Choices = parsedChoices
			}
		}

		if f.Kind != KindChoice {
			switch optType {
			case "", "str", "path":
				f.Kind = KindText
			case "int", "float":
				f.Kind = KindNumber
			case "bool":
				f.Kind = KindYesNo
			default:
				addNote(fmt.Sprintf("Skipped option %q from role %s: unsupported type %q.", varName, roleName, optType))
				continue
			}
		}

		if defNode := mapGet(optNode, "default"); defNode != nil {
			defNode = unwrapNode(defNode)
			if defNode.Kind == yaml.ScalarNode && defNode.Tag != "!!null" {
				if defNode.Tag == "!!str" && hasTemplate(defNode.Value) {
					addNote(fmt.Sprintf("Option %q from role %s has a templated default, so its default was left blank.", varName, roleName))
				} else {
					var candidate any
					switch f.Kind {
					case KindBoolAlias(), KindYesNo:
						if b, err := strconv.ParseBool(strings.ToLower(defNode.Value)); err == nil {
							candidate = b
						}
					case KindNumber:
						if num, ok := draftNumber(defNode); ok {
							candidate = num
						}
					case KindChoice:
						if defNode.Tag == "!!int" || defNode.Tag == "!!float" {
							if num, ok := draftNumber(defNode); ok {
								candidate = num
							}
						} else {
							candidate = defNode.Value
						}
					default:
						candidate = defNode.Value
					}
					if candidate != nil && checkValue(f, candidate) == "" {
						f.Default = candidate
					}
				}
			}
		}
		addField(f)
	}
}

// KindBoolAlias keeps switch case formatting tidy while avoiding duplicate constants.
func KindBoolAlias() string { return "" }

func validDraftVariable(v string, addNote func(string)) bool {
	if v == "" || len(v) > MaxVariable || !variablePattern.MatchString(v) {
		return false
	}
	if strings.HasPrefix(v, "ansible_") || strings.HasPrefix(v, "mangest_") {
		addNote(fmt.Sprintf("Skipped %q because variable names starting with ansible_ or mangest_ are reserved.", v))
		return false
	}
	return true
}

func unwrapNode(n *yaml.Node) *yaml.Node {
	for i := 0; i < 4 && n != nil && n.Kind == yaml.AliasNode; i++ {
		n = n.Alias
	}
	return n
}

func mapGet(m *yaml.Node, key string) *yaml.Node {
	m = unwrapNode(m)
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if k := unwrapNode(m.Content[i]); k != nil && k.Kind == yaml.ScalarNode && k.Value == key {
			return unwrapNode(m.Content[i+1])
		}
	}
	return nil
}

func scalarString(n *yaml.Node) string {
	n = unwrapNode(n)
	if n == nil || n.Kind != yaml.ScalarNode || n.Tag == "!!null" {
		return ""
	}
	return n.Value
}

func scalarBool(n *yaml.Node) bool {
	n = unwrapNode(n)
	if n == nil || n.Kind != yaml.ScalarNode || n.Tag != "!!bool" {
		return false
	}
	b, _ := strconv.ParseBool(strings.ToLower(n.Value))
	return b
}

func descriptionText(n *yaml.Node) string {
	n = unwrapNode(n)
	if n == nil {
		return ""
	}
	if n.Kind == yaml.ScalarNode && n.Tag != "!!null" {
		return n.Value
	}
	if n.Kind == yaml.SequenceNode {
		var parts []string
		for _, item := range n.Content {
			if s := scalarString(item); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, " ")
	}
	return ""
}

func draftNumber(n *yaml.Node) (json.Number, bool) {
	raw := strings.ReplaceAll(strings.TrimSpace(n.Value), "_", "")
	if raw == "" {
		return "", false
	}
	if _, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return json.Number(raw), true
	}
	f, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
		return "", false
	}
	return json.Number(strconv.FormatFloat(f, 'g', -1, 64)), true
}

func hasTemplate(s string) bool {
	return strings.Contains(s, "{{") || strings.Contains(s, "{%") || strings.Contains(s, "{#")
}

func cleanDraftLabel(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.TrimSpace(s))
	if s == "" {
		return "Value"
	}
	return truncateRunes(s, MaxLabel)
}

func cleanDraftHelp(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return ' '
		}
		return r
	}, strings.TrimSpace(s))
	return truncateRunes(s, MaxHelp)
}

func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	var b strings.Builder
	count := 0
	for _, r := range s {
		if count >= max {
			break
		}
		b.WriteRune(r)
		count++
	}
	return strings.TrimSpace(b.String())
}

// Keep slices import available if needed for sorting/checking.
var _ = slices.Contains[[]string, string]
