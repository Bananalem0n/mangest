package revisions

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// tracer follows what a playbook names, literally, through the files of
// one revision: imported playbooks, task files, variables files, roles and
// the templates and files a task names. It never runs anything and never
// follows a link out of the tree. What it cannot follow it notes.
type tracer struct {
	root         string
	files        map[string]fingerprint
	traced       map[string]bool
	prefixes     map[string]bool
	varsFiles    map[string]bool
	playbookDirs map[string]bool
	parsed       map[string]bool
	queue        []string
	notes        []string
	complete     bool
	roleHomes    []string
}

func trace(root, playbook string, files map[string]fingerprint) *tracer {
	t := &tracer{root: root, files: files, traced: map[string]bool{}, prefixes: map[string]bool{}, varsFiles: map[string]bool{},
		playbookDirs: map[string]bool{}, parsed: map[string]bool{}, complete: true}
	if playbook == "" {
		return t
	}
	if _, ok := files[playbook]; !ok {
		t.note(fmt.Sprintf("The playbook %s is not in this revision.", playbook))
		return t
	}
	t.roleHomes = t.findRoleHomes(playbook)
	t.traced[playbook] = true
	t.playbookDirs[path.Dir(playbook)] = true
	t.queue = append(t.queue, playbook)
	for len(t.queue) > 0 {
		p := t.queue[0]
		t.queue = t.queue[1:]
		if t.parsed[p] {
			continue
		}
		t.parsed[p] = true
		if len(t.parsed) > maxParsedFiles {
			t.note("The playbook reaches more files than mangest reads to trace it.")
			break
		}
		t.read(p)
	}
	return t
}

func (t *tracer) note(n string) {
	t.complete = false
	if !slices.Contains(t.notes, n) {
		t.notes = append(t.notes, n)
	}
}

func (t *tracer) reaches(p string) bool {
	if t == nil {
		return false
	}
	if t.traced[p] {
		return true
	}
	for pre := range t.prefixes {
		if strings.HasPrefix(p, pre) {
			return true
		}
	}
	return false
}

func (t *tracer) dependencies() Dependencies {
	// Sorted, so the same files always give the same answer: a review's
	// fingerprint covers it.
	notes := append([]string{}, t.notes...)
	slices.Sort(notes)
	d := Dependencies{Complete: t.complete, Files: []string{}, Notes: notes}
	for _, p := range sortedKeys(t.files) {
		if t.reaches(p) {
			if len(d.Files) < maxDependencies {
				d.Files = append(d.Files, p)
			} else {
				d.More++
			}
		}
	}
	return d
}

// findRoleHomes are the folders roles are looked for in: roles beside the
// playbook and at the top, each roles_path of the top ansible.cfg, and any
// other folder named roles.
func (t *tracer) findRoleHomes(playbook string) []string {
	homes := []string{path.Join(path.Dir(playbook), "roles"), "roles"}
	if data, err := t.readFile("ansible.cfg"); err == nil {
		for k, v := range iniSettings(data) {
			if k == "defaults.roles_path" {
				for _, p := range strings.Split(v, ":") {
					if p = strings.TrimSpace(p); p != "" && !path.IsAbs(p) {
						homes = append(homes, path.Clean(p))
					}
				}
			}
		}
	}
	dirs := map[string]bool{}
	for p := range t.files {
		segs := segments(p)
		for i, s := range segs[:len(segs)-1] {
			if s == "roles" {
				dirs[strings.Join(segs[:i+1], "/")] = true
			}
		}
	}
	homes = append(homes, sortedKeys(dirs)...)
	return slices.Compact(homes)
}

func (t *tracer) readFile(rel string) ([]byte, error) {
	if _, ok := t.files[rel]; !ok {
		return nil, fs.ErrNotExist
	}
	full := filepath.Join(t.root, filepath.FromSlash(rel))
	info, err := os.Lstat(full)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a plain file")
	}
	if info.Size() > maxParsedSize {
		return nil, fmt.Errorf("too large")
	}
	return os.ReadFile(full)
}
