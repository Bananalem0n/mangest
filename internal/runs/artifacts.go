package runs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Artifact is a file in a run's artifacts folder.
type Artifact struct {
	// Path is relative to the artifacts folder and uses "/".
	Path       string    `json:"path"`
	Size       int64     `json:"size"`
	ModifiedAt time.Time `json:"modified_at"`
}

// Errors of OpenArtifact and OpenOutput.
var (
	// ErrInvalidPath means the path would leave the run's artifacts
	// folder: through "..", as an absolute path, or through a symbolic
	// link.
	ErrInvalidPath = errors.New("the path leaves the run's artifacts folder")
	// ErrArtifactNotFound means the path stays inside the artifacts folder
	// but names no file.
	ErrArtifactNotFound = errors.New("no such artifact")
	// ErrOutputUnreadable means the run's output.log, or its folder, is a
	// link or something other than what mangest made, so it is not read.
	ErrOutputUnreadable = errors.New("the run's output log is not the file mangest wrote")
)

// maxLinks bounds the symbolic links followed for one path, as os.Root
// does.
const maxLinks = 40

// A playbook runs as the same user as mangest and can write anywhere in
// its run's folder, so nothing under the folder is trusted: the run's
// folder, its artifacts folder or its output.log may have been replaced by
// a link, a pipe or a socket. Everything below is opened through os.Root
// handles that begin at the runs folder, which mangest made and no run is
// told about. No path from the runs folder down is followed through a
// link, and nothing is opened that could block.
var (
	errLeaves  = errors.New("a link leads out of the folder, or stands where a file or folder belongs")
	errMissing = errors.New("missing")
	errNotKind = errors.New("not the kind of file wanted")
)

// openNoFollow opens name in root for reading, as a folder when dir is
// set and as a regular file otherwise. It refuses a link at name, even one
// that stays inside, with errLeaves, and anything of the wrong kind with
// errNotKind. The open does not block: a pipe that takes the file's place
// between the check and the open is opened without waiting and then
// refused, as the file it opened is not the one checked.
func openNoFollow(root *os.Root, name string, dir bool) (*os.File, fs.FileInfo, error) {
	before, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil, nil, errMissing
	}
	if err != nil {
		return nil, nil, err
	}
	if before.Mode()&fs.ModeSymlink != 0 {
		return nil, nil, errLeaves
	}
	if dir && !before.IsDir() || !dir && !before.Mode().IsRegular() {
		return nil, nil, errNotKind
	}
	flag := os.O_RDONLY | syscall.O_NONBLOCK
	if dir {
		flag |= syscall.O_DIRECTORY
	}
	f, err := root.OpenFile(name, flag, 0)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil, nil, errMissing
	}
	if err != nil {
		return nil, nil, err
	}
	after, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if !os.SameFile(before, after) {
		// Replaced since the check, perhaps by a link that os.Root
		// followed.
		f.Close()
		return nil, nil, errLeaves
	}
	return f, after, nil
}

// openRootNoFollow opens the folder name in parent as an os.Root, with the
// rules of openNoFollow.
func openRootNoFollow(parent *os.Root, name string) (*os.Root, error) {
	f, before, err := openNoFollow(parent, name, true)
	if err != nil {
		return nil, err
	}
	f.Close()
	root, err := parent.OpenRoot(name)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil, errMissing
	}
	if err != nil {
		return nil, err
	}
	after, err := root.Stat(".")
	if err != nil {
		root.Close()
		return nil, err
	}
	if !os.SameFile(before, after) {
		root.Close()
		return nil, errLeaves
	}
	return root, nil
}

// openRunDir opens run id's folder, which must be a folder in the runs
// folder and not a link. The caller checks the run is recorded.
func (s *Service) openRunDir(id int64) (*os.Root, error) {
	runsDir, err := os.OpenRoot(s.runsDir)
	if err != nil {
		return nil, fmt.Errorf("runs folder: %w", err)
	}
	defer runsDir.Close()
	return openRootNoFollow(runsDir, strconv.FormatInt(id, 10))
}

// openArtifacts opens the run's artifacts folder as an os.Root. It
// returns errMissing when there is none, as for a run that never started,
// errLeaves when the folder or the run's folder is a link, and errNotKind
// when either is not a folder.
func (s *Service) openArtifacts(ctx context.Context, id int64) (*os.Root, error) {
	if _, err := s.Get(ctx, id); err != nil {
		return nil, err
	}
	dir, err := s.openRunDir(id)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return openRootNoFollow(dir, "artifacts")
}

// Artifacts lists the files in a run's artifacts folder, sorted by path.
// A symbolic link is listed when it leads to a file inside the folder; a
// link to a folder is not walked into, so a file is listed under one path
// only. Errors: ErrNotFound.
func (s *Service) Artifacts(ctx context.Context, id int64) ([]Artifact, error) {
	root, err := s.openArtifacts(ctx, id)
	if errors.Is(err, errMissing) || errors.Is(err, errNotKind) || errors.Is(err, errLeaves) {
		// No folder, or something else where it belongs: nothing inside
		// to list.
		return []Artifact{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("artifacts of run %d: %w", id, err)
	}
	defer root.Close()
	list := []Artifact{}
	listFolder(root, ".", &list)
	sort.Slice(list, func(i, j int) bool { return list[i].Path < list[j].Path })
	return list, nil
}

// listFolder adds the files in dir, and in its folders, to list. A folder
// that cannot be read, a run having made it so, is left out.
func listFolder(root *os.Root, dir string, list *[]Artifact) {
	f, _, err := openNoFollow(root, dir, true)
	if err != nil {
		return
	}
	entries, err := f.ReadDir(-1)
	f.Close()
	if err != nil {
		return
	}
	for _, e := range entries {
		p := path.Join(dir, e.Name())
		if e.IsDir() {
			listFolder(root, p, list)
			continue
		}
		// Stat follows a link only while it stays inside root, and opens
		// nothing, so a pipe cannot block it.
		info, err := root.Stat(filepath.FromSlash(p))
		if err != nil || !info.Mode().IsRegular() {
			// A link out of the folder, a dangling one, a link to a
			// folder, or no file.
			continue
		}
		*list = append(*list, Artifact{Path: p, Size: info.Size(), ModifiedAt: info.ModTime().UTC().Truncate(time.Second)})
	}
}

// OpenArtifact opens the file at rel, a path relative to the run's
// artifacts folder that uses "/". The caller closes the file. Errors:
// ErrNotFound, ErrInvalidPath, ErrArtifactNotFound.
func (s *Service) OpenArtifact(ctx context.Context, id int64, rel string) (*os.File, fs.FileInfo, error) {
	// Refused before the run is looked up: such a path is wrong for every
	// run.
	if err := checkArtifactPath(rel); err != nil {
		return nil, nil, err
	}
	root, err := s.openArtifacts(ctx, id)
	switch {
	case errors.Is(err, errMissing) || errors.Is(err, errNotKind):
		return nil, nil, ErrArtifactNotFound
	case errors.Is(err, errLeaves):
		// The artifacts folder is a link: every path in it leads out.
		return nil, nil, ErrInvalidPath
	case err != nil:
		return nil, nil, err
	}
	defer root.Close()
	// The path is resolved first, link by link inside root, and the file
	// it ends at is then opened with no link followed.
	resolved, err := resolveInside(root, rel)
	if err != nil {
		return nil, nil, artifactError(id, rel, err)
	}
	f, info, err := openNoFollow(root, filepath.FromSlash(resolved), false)
	if err != nil {
		return nil, nil, artifactError(id, rel, err)
	}
	return f, info, nil
}

func artifactError(id int64, rel string, err error) error {
	switch {
	case errors.Is(err, errLeaves):
		return ErrInvalidPath
	case errors.Is(err, errMissing) || errors.Is(err, errNotKind):
		return ErrArtifactNotFound
	}
	return fmt.Errorf("artifact %s of run %d: %w", rel, id, err)
}

// LeavesArtifacts reports whether rel, a path in a run's artifacts folder
// as a download names it, leaves the folder by its text alone: absolute,
// or through "..". OpenArtifact refuses such a path with ErrInvalidPath
// for every run.
func LeavesArtifacts(rel string) bool {
	return errors.Is(checkArtifactPath(rel), ErrInvalidPath)
}

// checkArtifactPath refuses a path that leaves the folder by its text
// alone: absolute, or with "..".
func checkArtifactPath(rel string) error {
	if strings.HasPrefix(rel, "/") || strings.ContainsRune(rel, 0) || filepath.IsAbs(rel) {
		return ErrInvalidPath
	}
	if rel == "" {
		return ErrArtifactNotFound
	}
	for _, part := range strings.Split(rel, "/") {
		if part == ".." {
			// docs/api.md refuses a path through "..". One that would come
			// back inside is refused too: no listed path has one, and the
			// rule is plainer to state.
			return ErrInvalidPath
		}
	}
	if !filepath.IsLocal(filepath.FromSlash(rel)) {
		return ErrInvalidPath
	}
	return nil
}

// resolveInside follows rel inside root one part at a time, links too,
// and returns the path, with no link in it, that rel leads to. It returns
// errLeaves when a link is absolute or climbs above root, and errMissing
// when a part of the path does not exist or is not a folder. Every look
// goes through root, so none can reach outside it.
func resolveInside(root *os.Root, rel string) (string, error) {
	pending := strings.Split(rel, "/")
	var at []string
	links := 0
	for len(pending) > 0 {
		part := pending[0]
		pending = pending[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			if len(at) == 0 {
				return "", errLeaves
			}
			at = at[:len(at)-1]
			continue
		}
		p := filepath.FromSlash(path.Join(append(at, part)...))
		info, err := root.Lstat(p)
		if err != nil {
			return "", errMissing
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			if len(pending) > 0 && !info.IsDir() {
				return "", errMissing
			}
			at = append(at, part)
			continue
		}
		links++
		if links > maxLinks {
			// A loop of links names no file.
			return "", errMissing
		}
		target, err := root.Readlink(p)
		if err != nil {
			return "", errMissing
		}
		if path.IsAbs(target) || filepath.IsAbs(target) {
			return "", errLeaves
		}
		pending = append(strings.Split(filepath.ToSlash(target), "/"), pending...)
	}
	return path.Join(append([]string{"."}, at...)...), nil
}

// OpenOutput opens the run's output so far: what output.log holds now,
// as the log grows while the run goes on. It returns nil when the run has
// no log, as a run that never started Ansible. The caller closes what it
// returns. Errors: ErrNotFound, ErrOutputUnreadable.
func (s *Service) OpenOutput(ctx context.Context, id int64) (io.ReadCloser, error) {
	if _, err := s.Get(ctx, id); err != nil {
		return nil, err
	}
	dir, err := s.openRunDir(id)
	if errors.Is(err, errMissing) {
		return nil, nil
	}
	if errors.Is(err, errLeaves) || errors.Is(err, errNotKind) {
		return nil, ErrOutputUnreadable
	}
	if err != nil {
		return nil, fmt.Errorf("output of run %d: %w", id, err)
	}
	defer dir.Close()
	f, info, err := openNoFollow(dir, "output.log", false)
	if errors.Is(err, errMissing) {
		return nil, nil
	}
	if errors.Is(err, errLeaves) || errors.Is(err, errNotKind) {
		return nil, ErrOutputUnreadable
	}
	if err != nil {
		return nil, fmt.Errorf("output of run %d: %w", id, err)
	}
	return struct {
		io.Reader
		io.Closer
	}{io.LimitReader(f, info.Size()), f}, nil
}

// Output writes the run's output so far to w. Errors: those of
// OpenOutput.
func (s *Service) Output(ctx context.Context, id int64, w io.Writer) error {
	r, err := s.OpenOutput(ctx, id)
	if err != nil || r == nil {
		return err
	}
	defer r.Close()
	if _, err := io.Copy(w, r); err != nil {
		return fmt.Errorf("output of run %d: %w", id, err)
	}
	return nil
}
