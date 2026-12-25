//go:build unix

package api

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"mangest/internal/repos/repotest"
)

// Acceptance: a change that fails leaves no event. A repository DELETE
// that cannot move the checkout out of the way, because the repos folder
// lost its write permission, answers internal_error and leaves the
// repository, its checkout and the trail as they were. Once the folder is
// writable again the same call answers 204, removes the checkout and
// records repository.deleted.
func TestFailedRepositoryDeleteLeavesNoEvent(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes to a folder without write permission")
	}
	ts, dir := newReposAPI(t)
	src := repotest.NewSource(t, "main")
	repo := decodeRepo(t, call(t, ts, "POST", "/api/repositories", connectBody("ops", src.Dir)), http.StatusCreated)
	reposDir := filepath.Join(dir, "repos")
	checkout := filepath.Join(reposDir, strconv.FormatInt(repo.ID, 10))
	path := fmt.Sprintf("/api/projects/1/repositories/%d", repo.ID)
	if err := os.Chmod(reposDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(reposDir, 0o700) })

	wantError(t, call(t, ts, "DELETE", path, ""), http.StatusInternalServerError, "internal_error")
	if got := decodeRepo(t, call(t, ts, "GET", path, ""), http.StatusOK); got != repo {
		t.Errorf("repository after the failed delete: %+v, want %+v", got, repo)
	}
	if _, err := os.Stat(filepath.Join(checkout, "first.txt")); err != nil {
		t.Errorf("checkout after the failed delete: %v", err)
	}
	if got := actions(events(t, ts, 1)); !slices.Equal(got, []string{"repository.connected"}) {
		t.Errorf("events %v after the failed delete", got)
	}

	if err := os.Chmod(reposDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if r := call(t, ts, "DELETE", path, ""); r.status != http.StatusNoContent {
		t.Fatalf("delete: %d %s", r.status, r.body)
	}
	wantError(t, call(t, ts, "GET", path, ""), http.StatusNotFound, "repository_not_found")
	if entries, err := os.ReadDir(reposDir); err != nil || len(entries) != 0 {
		t.Errorf("repos folder holds %v, %v after delete", entries, err)
	}
	if _, err := os.Lstat(checkout); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("checkout after delete: %v", err)
	}
	if got := actions(events(t, ts, 1)); !slices.Equal(got, []string{"repository.deleted", "repository.connected"}) {
		t.Errorf("events %v after delete", got)
	}
}
