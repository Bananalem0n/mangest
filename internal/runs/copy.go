package runs

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// fileInside reports whether name, relative to dir, is a regular file once
// every link is followed, without any link leading out of dir.
func fileInside(dir, name string) bool {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer root.Close()
	// os.Root follows links, but refuses one that leads out of dir.
	info, err := root.Stat(name)
	return err == nil && info.Mode().IsRegular()
}

// inventoryCopy is the folder in a run's copy that holds the copy of
// another repository, whose followed file the run's servers come from.
const inventoryCopy = ".mangest-inventory"

// copyPrefix starts the name of a folder CopyRepository makes in the runs
// folder. No run's folder, named by its id, starts so.
const copyPrefix = ".inventory-"

// CopyRepository copies repository id's files at commit for a run whose
// servers come from a followed file of that repository. It is called
// before the run's own repository is pinned, so no two runs ever wait for
// each other's repositories. The copy is given to Request.File.Copy and
// dropped with DropCopy, whether the run starts or not.
func (s *Service) CopyRepository(ctx context.Context, id int64, commit string) (string, error) {
	dir, err := os.MkdirTemp(s.runsDir, copyPrefix)
	if err != nil {
		return "", fmt.Errorf("runs: copy repository %d: %w", id, err)
	}
	if err := s.source.Export(ctx, id, commit, filepath.Join(dir, "files")); err != nil {
		return "", errors.Join(fmt.Errorf("runs: copy repository %d: %w", id, err), removeTree(dir))
	}
	return dir, nil
}

// CopyRepositoryFrom is CopyRepository with the files from src, such as an
// approved snapshot, instead of the Service's Source.
func (s *Service) CopyRepositoryFrom(ctx context.Context, src Source, id int64, commit string) (string, error) {
	dir, err := os.MkdirTemp(s.runsDir, copyPrefix)
	if err != nil {
		return "", fmt.Errorf("runs: copy repository %d: %w", id, err)
	}
	if err := src.Export(ctx, id, commit, filepath.Join(dir, "files")); err != nil {
		return "", errors.Join(fmt.Errorf("runs: copy repository %d: %w", id, err), removeTree(dir))
	}
	return dir, nil
}

// DropCopy deletes what CopyRepository made and the run did not take.
func (s *Service) DropCopy(dir string) error {
	if dir == "" || filepath.Dir(dir) != s.runsDir || !strings.HasPrefix(filepath.Base(dir), copyPrefix) {
		return nil
	}
	return removeTree(dir)
}

// removeTree deletes path and everything in it. A playbook may have left a
// folder it cannot be deleted from, so on failure every folder in it is
// made writable and the delete tried again. Links are not followed.
func removeTree(path string) error {
	err := os.RemoveAll(path)
	if err == nil {
		return nil
	}
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, werr error) error {
		if werr == nil && d.IsDir() {
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
	return os.RemoveAll(path)
}
