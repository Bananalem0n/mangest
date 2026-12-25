package revisions

import (
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// roleRoot is the role folder cur is in, "" for none: the longest one, so
// the answer never depends on a map's order.
func (t *tracer) roleRoot(cur string) string {
	best := ""
	for pre := range t.prefixes {
		if strings.HasPrefix(cur, pre) && len(pre) > len(best) {
			best = pre
		}
	}
	return strings.TrimSuffix(best, "/")
}

// candidates are where Ansible may find ref named from cur, inside the tree,
// always in the same order.
func (t *tracer) candidates(cur, ref string, extra ...string) []string {
	ref = filepath.ToSlash(ref)
	bases := []string{path.Dir(cur)}
	bases = append(bases, sortedKeys(t.playbookDirs)...)
	if r := t.roleRoot(cur); r != "" {
		bases = append(bases, r, path.Join(r, "tasks"), path.Join(r, "vars"))
	}
	bases = append(bases, extra...)
	bases = append(bases, "")
	var out []string
	for _, b := range bases {
		j := path.Clean(path.Join(b, ref))
		if j == ".." || strings.HasPrefix(j, "../") || path.IsAbs(j) {
			continue
		}
		if !slices.Contains(out, j) {
			out = append(out, j)
		}
	}
	return out
}

// follow marks the file or folder ref names from cur.
func (t *tracer) follow(cur, ref string, vars, playbook bool) {
	if ref == "" {
		return
	}
	if dynamic(ref) {
		t.note(fmt.Sprintf("%s names a file through a variable (%s); mangest cannot tell which file Ansible reads.", cur, ref))
		return
	}
	if path.IsAbs(ref) {
		t.note(fmt.Sprintf("%s names %s, outside the repository; it is not part of the revision.", cur, ref))
		return
	}
	found := false
	for _, c := range t.candidates(cur, ref) {
		if _, ok := t.files[c]; ok {
			found = true
			t.traced[c] = true
			if vars {
				t.varsFiles[c] = true
			}
			if playbook {
				t.playbookDirs[path.Dir(c)] = true
			}
			t.queue = append(t.queue, c)
			continue
		}
		pre := c + "/"
		for p := range t.files {
			if strings.HasPrefix(p, pre) {
				found = true
				t.prefixes[pre] = true
				if vars {
					t.varsFiles[p] = true
				}
			}
		}
	}
	if !found {
		t.note(fmt.Sprintf("%s names %s, which mangest did not find in the repository at this revision.", cur, ref))
	}
}

// role marks the folder of role name.
func (t *tracer) role(cur, name string) {
	if dynamic(name) {
		t.note(fmt.Sprintf("%s names a role through a variable (%s); mangest cannot tell which.", cur, name))
		return
	}
	homes := slices.Clone(t.roleHomes)
	if r := t.roleRoot(cur); r != "" {
		homes = append(homes, path.Dir(r))
	}
	var dirs []string
	if strings.Contains(name, "/") {
		dirs = t.candidates(cur, name)
	} else {
		for _, h := range homes {
			dirs = append(dirs, path.Join(h, name))
		}
	}
	for _, d := range dirs {
		pre := d + "/"
		if t.prefixes[pre] {
			return
		}
		found := false
		for _, p := range sortedKeys(t.files) {
			if strings.HasPrefix(p, pre) {
				found = true
				rest := strings.TrimPrefix(p, pre)
				if strings.HasPrefix(rest, "tasks/") || strings.HasPrefix(rest, "handlers/") || rest == "meta/main.yml" || rest == "meta/main.yaml" {
					t.queue = append(t.queue, p)
				}
			}
		}
		if found {
			t.prefixes[pre] = true
			return
		}
	}
	if strings.Count(name, ".") >= 2 {
		t.note(fmt.Sprintf("%s uses the role %s from a collection installed on this machine; it is not part of the revision.", cur, name))
		return
	}
	t.note(fmt.Sprintf("%s uses the role %s, which mangest did not find in the repository; Ansible may find it on this machine.", cur, name))
}

// source marks a file a task names with src, where Ansible looks for it.
// One not found is not noted: src may name a file on the server.
func (t *tracer) source(cur, ref string) {
	if ref == "" || dynamic(ref) || path.IsAbs(ref) {
		return
	}
	var extra []string
	for _, d := range sortedKeys(t.playbookDirs) {
		extra = append(extra, path.Join(d, "templates"), path.Join(d, "files"))
	}
	if r := t.roleRoot(cur); r != "" {
		extra = append(extra, path.Join(r, "templates"), path.Join(r, "files"))
	}
	for _, c := range t.candidates(cur, ref, extra...) {
		if _, ok := t.files[c]; ok {
			t.traced[c] = true
		}
	}
}
