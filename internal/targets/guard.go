package targets

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	yaml "go.yaml.in/yaml/v4"
)

// TemplatedError says why mangest did not ask Ansible: a play keyword it
// would evaluate while listing hosts holds a template, so a lookup in it
// would run on this machine.
type TemplatedError struct {
	// Keyword is the play keyword, "import_playbook", or "" when the
	// playbook could not be read.
	Keyword string
	// Playbook is the file it is in, relative to the repository.
	Playbook string
}

func (e *TemplatedError) Error() string {
	if e.Keyword == "" {
		return fmt.Sprintf("targets: %s cannot be read as a playbook", e.Playbook)
	}
	return fmt.Sprintf("targets: a play's %s in %s is a template", e.Keyword, e.Playbook)
}

// inert are the play keywords Ansible does not evaluate while it lists a
// playbook's hosts. Every other one is
// treated as evaluated, the ones not measured included.
var inert = []string{"tasks", "pre_tasks", "post_tasks", "handlers", "roles", "vars"}

// imports are the keys that bring in another playbook.
var imports = []string{"import_playbook", "ansible.builtin.import_playbook", "ansible.legacy.import_playbook"}

// maxImports bounds how deep imports are followed; a deeper chain is
// treated as unreadable.
const maxImports = 20

// guard returns a *TemplatedError when asking Ansible to list the hosts of
// playbook, relative to dir, could evaluate a template.
func guard(dir, playbook string) error {
	return guardFile(dir, filepath.ToSlash(playbook), 0, map[string]bool{})
}

func guardFile(dir, rel string, depth int, seen map[string]bool) error {
	unreadable := &TemplatedError{Playbook: rel}
	if depth > maxImports || !filepath.IsLocal(filepath.FromSlash(rel)) || !fileInside(dir, filepath.FromSlash(rel)) {
		return unreadable
	}
	if seen[rel] {
		return nil
	}
	seen[rel] = true
	text, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil {
		return unreadable
	}
	var plays []map[string]any
	if err := yaml.Unmarshal(text, &plays); err != nil {
		return unreadable
	}
	for _, play := range plays {
		for key, value := range play {
			if slices.Contains(imports, key) {
				path, ok := value.(string)
				if !ok || hasTemplate(path) {
					return &TemplatedError{Keyword: "import_playbook", Playbook: rel}
				}
				// Ansible reads an import relative to the importing playbook.
				next := filepath.ToSlash(filepath.Join(filepath.Dir(filepath.FromSlash(rel)), filepath.FromSlash(path)))
				if err := guardFile(dir, next, depth+1, seen); err != nil {
					return err
				}
				continue
			}
			if slices.Contains(inert, key) {
				continue
			}
			if hasTemplate(key) || holdsTemplate(value) {
				return &TemplatedError{Keyword: key, Playbook: rel}
			}
		}
	}
	return nil
}

func hasTemplate(s string) bool {
	return strings.Contains(s, "{{") || strings.Contains(s, "{%") || strings.Contains(s, "{#")
}

// holdsTemplate reports whether a template marker is anywhere in v: in a
// string, a key or a value of a map, or an item of a list.
func holdsTemplate(v any) bool {
	switch x := v.(type) {
	case string:
		return hasTemplate(x)
	case []any:
		return slices.ContainsFunc(x, holdsTemplate)
	case map[string]any:
		for k, item := range x {
			if hasTemplate(k) || holdsTemplate(item) {
				return true
			}
		}
	case map[any]any:
		for k, item := range x {
			if holdsTemplate(k) || holdsTemplate(item) {
				return true
			}
		}
	}
	return false
}
