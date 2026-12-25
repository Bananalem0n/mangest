//go:build darwin

package api

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"testing"

	"mangest/internal/repos/repotest"
)

// Review: once the record is removed the repository is deleted, so a
// DELETE whose old checkout cannot be removed afterwards still answers
// 204 and records repository.deleted; the copy waits for the next start.
// A file the owner marked unchangeable (macOS's uchg flag) is one that
// cannot be removed.
func TestRepositoryDeleteWithAnUnremovableCopy(t *testing.T) {
	ts, dir := newReposAPI(t)
	src := repotest.NewSource(t, "main")
	repo := decodeRepo(t, call(t, ts, "POST", "/api/repositories", connectBody("ops", src.Dir)), http.StatusCreated)
	reposDir := filepath.Join(dir, "repos")
	if err := syscall.Chflags(filepath.Join(reposDir, strconv.FormatInt(repo.ID, 10), "first.txt"), 0x2); err != nil { // UF_IMMUTABLE
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Wherever the file is now, so the test's folder can be removed.
		matches, _ := filepath.Glob(filepath.Join(reposDir, "*", "first.txt"))
		for _, m := range matches {
			_ = syscall.Chflags(m, 0)
		}
	})

	path := fmt.Sprintf("/api/repositories/%d", repo.ID)
	if r := call(t, ts, "DELETE", path, ""); r.status != http.StatusNoContent {
		t.Fatalf("delete: %d %s", r.status, r.body)
	}
	wantError(t, call(t, ts, "GET", path, ""), http.StatusNotFound, "repository_not_found")
	if got := actions(events(t, ts, 1)); !slices.Equal(got, []string{"repository.deleted", "repository.connected"}) {
		t.Errorf("events %v after delete", got)
	}
	if _, err := os.Lstat(filepath.Join(reposDir, strconv.FormatInt(repo.ID, 10))); !os.IsNotExist(err) {
		t.Errorf("checkout still in place: %v", err)
	}
}
