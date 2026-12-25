//go:build unix

package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"mangest/internal/repos/repotest"
)

// The documented recovery path, end to end: a repository with a
// task, backed up while mangest runs and restored into a new folder.
// The backup holds no copy of the repository; the first sync fetches it
// again, at the commit it has now, and the task runs.
func TestRestoredRepositorySyncsAndItsTaskRuns(t *testing.T) {
	ctx := context.Background()
	data := filepath.Join(t.TempDir(), "data")
	addr, _, stop := startRun(t, []string{"--listen", "127.0.0.1:0", "--data", data})
	src := repotest.NewSource(t, "main")
	src.Write(t, "ping.yml", pingPlaybook)
	src.Git(t, "add", "--", "ping.yml")
	src.Git(t, "commit", "--quiet", "--message", "playbooks")
	server := call(t, addr, "POST", "/api/servers", map[string]any{"name": "this-machine", "connection": "local"}, http.StatusCreated)
	repo := call(t, addr, "POST", "/api/repositories", map[string]any{"name": "sample", "url": src.Dir, "auto_tasks": false}, http.StatusCreated)
	const project = "/api/projects/1"
	task := call(t, addr, "POST", project+"/tasks", map[string]any{"repository_id": repo["id"], "playbook": "ping.yml", "name": "Ping"}, http.StatusCreated)

	backupFile := filepath.Join(t.TempDir(), "b.tar")
	var stdout, stderr bytes.Buffer
	if code := run(ctx, []string{"backup", "--data", data, "--out", backupFile}, &stdout, &stderr, noListen(t)); code != 0 {
		t.Fatalf("backup exit %d: %s", code, stderr.String())
	}
	if code := stop(); code != 0 {
		t.Errorf("exit %d after stop", code)
	}
	restored := filepath.Join(t.TempDir(), "restored")
	if code := run(ctx, []string{"restore", backupFile, "--data", restored, "--key-file", filepath.Join(data, "master.key")},
		&stdout, &stderr, noListen(t)); code != 0 {
		t.Fatalf("restore exit %d: %s", code, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(restored, "repos")); !os.IsNotExist(err) {
		t.Fatalf("the restored folder has repository copies: %v", err)
	}
	now := src.Commit(t, "after the backup")

	addr, _, stop = startRun(t, []string{"--listen", "127.0.0.1:0", "--data", restored})
	repoPath := fmt.Sprintf("%s/repositories/%v", project, repo["id"])
	synced := call(t, addr, "POST", repoPath+"/sync", nil, http.StatusOK)
	if synced["commit"] != now || synced["sync_status"] != "synced" {
		t.Errorf("synced %v, want commit %s", synced, now)
	}
	scan := call(t, addr, "GET", repoPath+"/scan", nil, http.StatusOK)
	if books, _ := scan["playbooks"].([]any); scan["commit"] != now || len(books) != 1 {
		t.Errorf("scan %v, want ping.yml at %s", scan, now)
	}
	taskPath := fmt.Sprintf("%s/tasks/%v", project, task["id"])
	if got := call(t, addr, "GET", taskPath, nil, http.StatusOK); got["playbook_status"] != "present" {
		t.Errorf("task %v, want its playbook present", got)
	}
	started := call(t, addr, "POST", taskPath+"/runs", map[string]any{"server_ids": []any{server["id"]}}, http.StatusAccepted)
	deadline := time.Now().Add(time.Minute)
	for {
		got := call(t, addr, "GET", fmt.Sprintf("%s/runs/%v", project, started["id"]), nil, http.StatusOK)
		if got["status"] != "running" {
			if got["status"] != "succeeded" || got["commit"] != now {
				t.Errorf("run %v, want it succeeded at %s", got, now)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the run did not end: %v", got)
		}
		time.Sleep(50 * time.Millisecond)
	}
	entries, err := os.ReadDir(filepath.Join(restored, "repos"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{fmt.Sprint(repo["id"])}) {
		t.Errorf("repos folder holds %v", names)
	}
	if code := stop(); code != 0 {
		t.Errorf("exit %d after stop", code)
	}
}
