package repos

import (
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// localPaths returns the folders git may read for a url that names a
// repository on this machine, or nil for any other url. git tries the
// path as written and with ".git" added (and both with "/.git" inside
// them, which is inside the same folder).
func localPaths(u string) []string {
	var bases []string
	switch {
	case filepath.IsAbs(u):
		bases = []string{u}
	case len(u) > len("file://") && strings.EqualFold(u[:len("file://")], "file://"):
		rest := u[len("file://"):]
		if i := strings.IndexByte(rest, '/'); i > 0 {
			// file://host/path: whatever git makes of the host, the
			// path is the same.
			rest = rest[i:]
		}
		bases = []string{rest}
		if decoded, err := url.PathUnescape(rest); err == nil && decoded != rest {
			bases = append(bases, decoded)
		}
	default:
		return nil
	}
	var out []string
	for _, b := range bases {
		out = append(out, b, strings.TrimRight(b, `/`+string(filepath.Separator))+".git")
	}
	return out
}

// physical returns p with every link in it followed, as the system does
// when it opens p, so ".." after a link leaves the folder the link points
// to. The part of p from the first folder that does not exist on is kept as
// written.
func physical(p string) string {
	cur, rest := p, ""
	for {
		if r, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(r, rest)
		}
		i := strings.LastIndexAny(cur, `/`+string(filepath.Separator))
		if i < 0 || len(cur) <= 1 {
			return filepath.Clean(p)
		}
		rest = filepath.Join(cur[i+1:], rest)
		if i == 0 {
			i = 1 // keep the root
		}
		cur = cur[:i]
	}
}

// overlaps reports whether folder p is the folder held by info, inside it,
// or holds it. It compares the folders themselves rather than their names,
// so a link, a different case on a case-blind disk, or ".." cannot hide
// one inside the other.
func overlaps(p string, info fs.FileInfo, infoPath string) bool {
	p = physical(p)
	if within(p, info) {
		return true
	}
	pInfo, err := os.Stat(p)
	if err != nil {
		return false
	}
	return within(infoPath, pInfo)
}

// within reports whether path or one of the folders above it is the
// folder held by info.
func within(path string, info fs.FileInfo) bool {
	for {
		if fi, err := os.Stat(path); err == nil && os.SameFile(fi, info) {
			return true
		}
		parent := filepath.Dir(path)
		if parent == path {
			return false
		}
		path = parent
	}
}

// removeTree removes path and everything in it. A folder in mangest's own
// copies may have lost its write permission, for example to a command run
// in a checkout; mangest owns the folder, so it gives the permission back
// and tries again, instead of leaving a copy it cannot remove.
func removeTree(path string) error {
	err := os.RemoveAll(path)
	if err == nil {
		return nil
	}
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, werr error) error {
		// d.IsDir is false for a link, so nothing outside path changes.
		if werr == nil && d.IsDir() {
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
	return os.RemoveAll(path)
}
