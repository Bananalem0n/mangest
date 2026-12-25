package revisions

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// fingerprint is a file's or a link's identity in a snapshot: internal,
// never returned.
type fingerprint struct {
	kind   byte // 'f' or 'l'
	exec   bool
	sum    [32]byte
	target string
}

var errTooMany = errors.New("revisions: too many files to compare")

// fingerprints reads every file and link of dir, links never followed.
func fingerprints(dir string) (map[string]fingerprint, error) {
	out := map[string]fingerprint{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == dir || d.IsDir() {
			return nil
		}
		if len(out) >= maxCompareEntries {
			return errTooMany
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.Type()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			out[rel] = fingerprint{kind: 'l', target: target}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		h := sha256.New()
		_, err = io.Copy(h, f)
		f.Close()
		if err != nil {
			return err
		}
		fp := fingerprint{kind: 'f', exec: info.Mode().Perm()&0o111 != 0}
		copy(fp.sum[:], h.Sum(nil))
		out[rel] = fp
		return nil
	})
	if err != nil {
		if errors.Is(err, errTooMany) {
			return nil, errTooMany
		}
		return nil, fmt.Errorf("revisions: compare: %w", err)
	}
	return out, nil
}

// leavesRoot reports whether a link at rel with target leads outside the
// tree it is in.
func leavesRoot(rel, target string) bool {
	if path.IsAbs(target) || filepath.IsAbs(target) {
		return true
	}
	j := path.Clean(path.Join(path.Dir(rel), filepath.ToSlash(target)))
	return j == ".." || strings.HasPrefix(j, "../")
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
