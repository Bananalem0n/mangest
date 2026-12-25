package revisions

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"

	"go.yaml.in/yaml/v4"
)

var (
	fileKeys = map[string]bool{"import_playbook": true, "include_tasks": true, "import_tasks": true, "include": true, "include_vars": true}
	roleKeys = map[string]bool{"include_role": true, "import_role": true}
)

func plainKey(k string) string {
	return strings.TrimPrefix(strings.TrimPrefix(k, "ansible.builtin."), "ansible.legacy.")
}

// read parses the YAML file p and follows what it names.
func (t *tracer) read(p string) {
	if ext := strings.ToLower(path.Ext(p)); ext != ".yml" && ext != ".yaml" && ext != "" {
		return
	}
	data, err := t.readFile(p)
	if err != nil {
		t.note(fmt.Sprintf("mangest could not read %s to trace it.", p))
		return
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	seen := map[*yaml.Node]bool{}
	for {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			t.note(fmt.Sprintf("mangest could not read %s as YAML to trace it.", p))
			return
		}
		t.walk(p, &doc, seen)
	}
}

// walk visits each node once, aliases resolved but never expanded.
func (t *tracer) walk(cur string, n *yaml.Node, seen map[*yaml.Node]bool) {
	if n == nil || seen[n] {
		return
	}
	seen[n] = true
	if n.Kind == yaml.AliasNode {
		t.walk(cur, n.Alias, seen)
		return
	}
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if v.Kind == yaml.AliasNode {
				v = v.Alias
			}
			key := plainKey(k.Value)
			switch {
			case fileKeys[key]:
				refs := []string{}
				if v.Kind == yaml.ScalarNode {
					refs = append(refs, v.Value)
				} else {
					for _, name := range []string{"file", "dir"} {
						if s := scalarAt(v, name); s != "" {
							refs = append(refs, s)
						}
					}
				}
				for _, r := range refs {
					t.follow(cur, r, key == "include_vars", key == "import_playbook")
				}
			case key == "vars_files":
				for _, r := range namesIn(v) {
					t.follow(cur, r, true, false)
				}
			case key == "roles" && v.Kind == yaml.SequenceNode:
				for _, item := range v.Content {
					if item.Kind == yaml.ScalarNode {
						t.role(cur, item.Value)
					} else if s := scalarAt(item, "role"); s != "" {
						t.role(cur, s)
					} else if s := scalarAt(item, "name"); s != "" {
						t.role(cur, s)
					}
				}
			case roleKeys[key]:
				if s := scalarAt(v, "name"); s != "" {
					t.role(cur, s)
				}
			case key == "src" && v.Kind == yaml.ScalarNode:
				t.source(cur, v.Value)
			}
		}
	}
	for _, c := range n.Content {
		t.walk(cur, c, seen)
	}
}

func scalarAt(m *yaml.Node, key string) string {
	if m == nil || m.Kind != yaml.MappingNode {
		return ""
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			v := m.Content[i+1]
			if v.Kind == yaml.AliasNode {
				v = v.Alias
			}
			if v.Kind == yaml.ScalarNode {
				return v.Value
			}
		}
	}
	return ""
}

// namesIn reads vars_files: a name, a list of names, or a list whose items
// are lists of names Ansible tries in turn.
func namesIn(n *yaml.Node) []string {
	if n.Kind == yaml.ScalarNode {
		return []string{n.Value}
	}
	var out []string
	for _, item := range n.Content {
		if item.Kind == yaml.ScalarNode {
			out = append(out, item.Value)
		} else {
			out = append(out, namesIn(item)...)
		}
	}
	return out
}

func dynamic(ref string) bool { return strings.Contains(ref, "{{") || strings.Contains(ref, "{%") }
