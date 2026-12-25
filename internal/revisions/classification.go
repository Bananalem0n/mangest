package revisions

import (
	"path"
	"strings"
)

func segments(p string) []string { return strings.Split(p, "/") }

// reachOf says how the task's playbook reaches p, in either revision: the
// playbook itself, a file it names (traced), one Ansible reads by its place
// (implicit), or none found.
func reachOf(p string, in CompareInput, ct, bt *tracer, inventories map[string]bool) string {
	switch {
	case p == in.Playbook || p == in.BasePlaybook:
		return ReachPlaybook
	case ct.reaches(p) || bt.reaches(p):
		return ReachTraced
	case p == "ansible.cfg" || inventories[p]:
		return ReachImplicit
	}
	segs := segments(p)
	for i, s := range segs {
		if s != "group_vars" && s != "host_vars" {
			continue
		}
		parent := strings.Join(segs[:i], "/")
		if parent == "" || ct.playbookDirs[parent] || bt.playbookDirs[parent] {
			return ReachImplicit
		}
		for inv := range inventories {
			if path.Dir(inv) == parent {
				return ReachImplicit
			}
		}
	}
	return ReachNotTraced
}

var (
	docExts   = map[string]bool{".md": true, ".markdown": true, ".rst": true, ".txt": true, ".adoc": true}
	docNames  = []string{"README", "LICENSE", "LICENCE", "CHANGELOG", "NOTICE", "AUTHORS", "CONTRIBUTING", "COPYING"}
	codeExts  = map[string]bool{".yml": true, ".yaml": true, ".j2": true, ".py": true, ".sh": true, ".json": true, ".ps1": true, ".cfg": true, ".ini": true, ".conf": true, ".tmpl": true}
	codeParts = map[string]bool{"roles": true, "library": true, "module_utils": true, "filter_plugins": true, "lookup_plugins": true, "callback_plugins": true,
		"action_plugins": true, "plugins": true, "collections": true, "templates": true, "files": true, "tasks": true, "handlers": true}
)

// classify guesses what kind of file p is. A file the playbook reaches is
// never documentation, whatever its name.
func classify(p, reach string, inventories map[string]bool, ct, bt *tracer) string {
	segs := segments(p)
	base := segs[len(segs)-1]
	switch {
	case segs[0] == ".mangest":
		return ClassTaskFile
	case inventories[p]:
		return ClassInventory
	case base == "ansible.cfg":
		return ClassConfig
	case ct.varsFiles[p] || bt.varsFiles[p]:
		return ClassVariables
	}
	for i, s := range segs[:len(segs)-1] {
		if s == "group_vars" || s == "host_vars" {
			return ClassVariables
		}
		// roles/<name>/defaults/… and roles/<name>/vars/…
		if s == "roles" && i+2 < len(segs)-1 && (segs[i+2] == "defaults" || segs[i+2] == "vars") {
			return ClassVariables
		}
	}
	code := codeExts[strings.ToLower(path.Ext(base))]
	for _, s := range segs[:len(segs)-1] {
		code = code || codeParts[s]
	}
	if reach == ReachNotTraced && !anyCodePart(segs) && docLike(segs, base) {
		return ClassDocumentation
	}
	if code || reach != ReachNotTraced {
		return ClassCode
	}
	return ClassOther
}

func anyCodePart(segs []string) bool {
	for _, s := range segs[:len(segs)-1] {
		if codeParts[s] {
			return true
		}
	}
	return false
}

func docLike(segs []string, base string) bool {
	if docExts[strings.ToLower(path.Ext(base))] || segs[0] == "docs" || segs[0] == "doc" {
		return true
	}
	upper := strings.ToUpper(base)
	for _, n := range docNames {
		if strings.HasPrefix(upper, n) {
			return true
		}
	}
	return false
}
