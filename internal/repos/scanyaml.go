package repos

import (
	"bytes"
	"errors"
	"io"

	"go.yaml.in/yaml/v4"
)

// The scan works on yaml.Node trees rather than decoding into Go values:
// an alias is then one pointer, not a copy, so a file of nested aliases
// cannot make the scan expand it.
type yamlNode = yaml.Node

const (
	yamlSequence = yaml.SequenceNode
	yamlMapping  = yaml.MappingNode
)

// parseYAML returns every document in data. A file with only comments
// has none.
func parseYAML(data []byte) ([]*yamlNode, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var docs []*yamlNode
	for {
		var doc yamlNode
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return docs, nil
		}
		if err != nil {
			return nil, err
		}
		docs = append(docs, &doc)
	}
}

// top returns a document's top-level node.
func top(doc *yamlNode) *yamlNode {
	if doc == nil || doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return nil
	}
	return resolve(doc.Content[0])
}

// resolve returns the node an alias stands for. Anchors cannot name an
// alias, so one step is enough.
func resolve(n *yamlNode) *yamlNode {
	if n != nil && n.Kind == yaml.AliasNode {
		return n.Alias
	}
	return n
}

// value returns the value under key in mapping m, or nil if m is not a
// mapping or lacks key. A key with no value gives a null node, not nil.
func value(m *yamlNode, key string) *yamlNode {
	m = resolve(m)
	if m == nil || m.Kind != yamlMapping {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if k := m.Content[i]; k.Kind == yaml.ScalarNode && k.Value == key {
			return resolve(m.Content[i+1])
		}
	}
	return nil
}

// text returns a scalar's text, or "" for null or anything else.
func text(n *yamlNode) string {
	n = resolve(n)
	if n == nil || n.Kind != yaml.ScalarNode || n.Tag == "!!null" {
		return ""
	}
	return n.Value
}

// hostsText is a play's hosts as text: a list is joined with ",".
func hostsText(n *yamlNode) string {
	if n == nil || n.Kind != yamlSequence {
		return text(n)
	}
	var b bytes.Buffer
	for i, item := range n.Content {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(text(item))
	}
	return b.String()
}

// importOf returns an import_playbook item's path node, or nil. Ansible
// takes the keyword under its full name too.
func importOf(item *yamlNode) *yamlNode {
	if n := value(item, "import_playbook"); n != nil {
		return n
	}
	return value(item, "ansible.builtin.import_playbook")
}

// playItems returns a document's plays if it is a playbook: a non-empty
// list in which every item is a mapping with hosts or import_playbook.
func playItems(doc *yamlNode) ([]*yamlNode, bool) {
	t := top(doc)
	if t == nil || t.Kind != yamlSequence || len(t.Content) == 0 {
		return nil, false
	}
	items := make([]*yamlNode, 0, len(t.Content))
	for _, item := range t.Content {
		item = resolve(item)
		if item == nil || item.Kind != yamlMapping || value(item, "hosts") == nil && importOf(item) == nil {
			return nil, false
		}
		items = append(items, item)
	}
	return items, true
}

// runsLocally reports whether a task list has a task that runs on the
// control machine, looking into blocks. seen holds the lists already
// looked at, so aliases that refer to themselves end.
func runsLocally(list *yamlNode, seen map[*yamlNode]bool) bool {
	list = resolve(list)
	if list == nil || list.Kind != yamlSequence || seen[list] {
		return false
	}
	seen[list] = true
	for _, task := range list.Content {
		task = resolve(task)
		if task == nil || task.Kind != yamlMapping {
			continue
		}
		if value(task, "local_action") != nil {
			return true
		}
		if d := text(value(task, "delegate_to")); d == "localhost" || d == "127.0.0.1" {
			return true
		}
		for _, section := range []string{"block", "rescue", "always"} {
			if runsLocally(value(task, section), seen) {
				return true
			}
		}
	}
	return false
}

// anyNode reports whether f holds for a node in docs. It visits each node
// once and does not follow aliases, whose targets it visits where they
// are defined.
func anyNode(docs []*yamlNode, f func(*yamlNode) bool) bool {
	seen := map[*yamlNode]bool{}
	var walk func(n *yamlNode) bool
	walk = func(n *yamlNode) bool {
		if n == nil || seen[n] {
			return false
		}
		seen[n] = true
		if f(n) {
			return true
		}
		for _, c := range n.Content {
			if walk(c) {
				return true
			}
		}
		return false
	}
	for _, doc := range docs {
		if walk(doc) {
			return true
		}
	}
	return false
}

func isVaultValue(n *yamlNode) bool { return n.Tag == "!vault" }

func isMapping(n *yamlNode) bool { return n != nil && n.Kind == yamlMapping }

// varsFileNames returns the names in a play's vars_files: one name, a
// list of names, or a list whose items are lists of names that Ansible
// tries in turn.
func varsFileNames(n *yamlNode) []string {
	n = resolve(n)
	if n == nil {
		return nil
	}
	if n.Kind != yamlSequence {
		return []string{text(n)}
	}
	var names []string
	for _, item := range n.Content {
		item = resolve(item)
		if item == nil {
			continue
		}
		if item.Kind != yamlSequence {
			names = append(names, text(item))
			continue
		}
		for _, choice := range item.Content {
			names = append(names, text(choice))
		}
	}
	return names
}

// setsKeyFile reports whether n is a mapping with a key-file variable.
func setsKeyFile(n *yamlNode) bool {
	if n.Kind != yamlMapping {
		return false
	}
	for i := 0; i < len(n.Content); i += 2 {
		if k := n.Content[i]; k.Kind == yaml.ScalarNode && keyFileVars[k.Value] {
			return true
		}
	}
	return false
}
