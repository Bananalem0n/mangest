package revisions

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
)

// Compare compares in.Base with in.Candidate.
func Compare(in CompareInput) (Impact, error) {
	out := Impact{Files: []FileChange{}, Labels: []string{}, Unknown: []Unknown{}}
	cand, err := fingerprints(in.Candidate)
	if errors.Is(err, errTooMany) {
		out.Unknown = append(out.Unknown, Unknown{What: "the files of this revision", Why: whyTooMany})
		out.Dependencies = Dependencies{Files: []string{}, Notes: []string{}}
		return out, nil
	}
	if err != nil {
		return Impact{}, err
	}
	ct := trace(in.Candidate, in.Playbook, cand)
	for _, p := range sortedKeys(cand) {
		if cand[p].kind == 'l' && leavesRoot(p, cand[p].target) {
			out.Unknown = append(out.Unknown, Unknown{What: p, Why: whyOutsideLink})
		}
	}
	out.Dependencies = ct.dependencies()
	if in.Base == "" {
		return out, nil
	}
	base, err := fingerprints(in.Base)
	if errors.Is(err, errTooMany) {
		out.Unknown = append(out.Unknown, Unknown{What: "the files of the approved revision", Why: whyTooMany})
		return out, nil
	}
	if err != nil {
		return Impact{}, err
	}
	out.Compared = true
	bt := trace(in.Base, in.BasePlaybook, base)
	inventories := map[string]bool{}
	for _, p := range in.Inventories {
		inventories[p] = true
	}
	paths := map[string]bool{}
	for p := range cand {
		paths[p] = true
	}
	for p := range base {
		paths[p] = true
	}
	for _, p := range sortedKeys(paths) {
		b, inBase := base[p]
		c, inCand := cand[p]
		var change string
		switch {
		case !inBase:
			change = ChangeAdded
		case !inCand:
			change = ChangeRemoved
		case b != c:
			change = ChangeModified
		default:
			continue
		}
		reach := reachOf(p, in, ct, bt, inventories)
		f := FileChange{Path: p, Change: change, Reach: reach, Class: classify(p, reach, inventories, ct, bt),
			Link: (inBase && b.kind == 'l') || (inCand && c.kind == 'l')}
		if !f.Link {
			switch f.Class {
			case ClassVariables, ClassConfig, ClassInventory:
				keys, enc, err := keyChanges(f.Class, filepath.Join(in.Base, filepath.FromSlash(p)), filepath.Join(in.Candidate, filepath.FromSlash(p)),
					inBase, inCand, in.VisibleHosts)
				switch {
				case enc:
					f.Encrypted = true
					out.Unknown = append(out.Unknown, Unknown{What: p, Why: whyEncrypted})
				case err != nil:
					out.Unknown = append(out.Unknown, Unknown{What: p, Why: whyUnreadable})
				default:
					f.Keys = keys
				}
			}
		}
		out.Files = append(out.Files, f)
	}
	out.Labels = labels(out.Files, in.Playbook)
	return out, nil
}

// CompareInventoryFile compares one followed inventory file at rel between
// two snapshot folders of another repository: its hosts, by name, only
// those in visible. It returns nil when the file is the same in both.
func CompareInventoryFile(baseDir, candDir, rel string, visible map[string]bool) (*FileChange, *Unknown) {
	full := func(dir string) (string, bool) {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		info, err := os.Lstat(p)
		return p, err == nil && info.Mode().IsRegular()
	}
	bp, inBase := full(baseDir)
	cp, inCand := full(candDir)
	f := &FileChange{Path: rel, Class: ClassInventory, Reach: ReachImplicit}
	switch {
	case !inBase && !inCand:
		return nil, nil
	case !inBase:
		f.Change = ChangeAdded
	case !inCand:
		f.Change = ChangeRemoved
	default:
		b, errB := os.ReadFile(bp)
		c, errC := os.ReadFile(cp)
		if errB != nil || errC != nil {
			return nil, &Unknown{What: rel, Why: whyUnreadable}
		}
		if bytes.Equal(b, c) {
			return nil, nil
		}
		f.Change = ChangeModified
	}
	keys, enc, err := keyChanges(ClassInventory, bp, cp, inBase, inCand, visible)
	switch {
	case enc:
		f.Encrypted = true
		return f, &Unknown{What: rel, Why: whyEncrypted}
	case err != nil:
		return f, &Unknown{What: rel, Why: whyUnreadable}
	}
	f.Keys = keys
	return f, nil
}

// labels are the guesses shown beside a comparison.
func labels(files []FileChange, playbook string) []string {
	if len(files) == 0 {
		return []string{LabelNoFileChanges}
	}
	all := func(class string) bool {
		for _, f := range files {
			if f.Class != class {
				return false
			}
		}
		return true
	}
	out := []string{}
	switch {
	case all(ClassDocumentation):
		out = append(out, LabelDocumentationOnly)
	case all(ClassVariables):
		out = append(out, LabelVariablesOnly)
	}
	for _, f := range files {
		if f.Path == playbook {
			out = append(out, LabelPlaybookChanged)
			break
		}
	}
	for _, f := range files {
		if f.Class == ClassConfig {
			out = append(out, LabelConfigChanged)
			break
		}
	}
	return out
}
