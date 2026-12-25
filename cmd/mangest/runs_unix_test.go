//go:build unix

package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"mangest/internal/ansible/ansibletest"
	"mangest/internal/repos/repotest"
)

// sleepPlaybook runs one task that notes its shell's pid in the marks
// folder, then sleeps far longer than any test waits.
const sleepPlaybook = `- name: Sleep
  hosts: all
  gather_facts: false
  tasks:
    - name: Note the sleeper, then sleep
      ansible.builtin.shell: echo $$ > "{{ marks }}/sleeper"; exec sleep 300
`

const pingPlaybook = `- name: Ping
  hosts: all
  gather_facts: false
  tasks:
    - name: Ping
      ansible.builtin.ping:
`

// call sends a request to the program's API and decodes the JSON answer,
// failing the test unless the status is want.
func call(t *testing.T, addr, method, path string, body any, want int) map[string]any {
	t.Helper()
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, "http://"+addr+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != want {
		t.Fatalf("%s %s: status %d, want %d: %s", method, path, resp.StatusCode, want, raw)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%s %s: %v: %s", method, path, err, raw)
	}
	return out
}

// setup connects a repository holding the sleep and ping playbooks and a
// local server, and returns their ids.
func setup(t *testing.T, addr string) (repoID, serverID any) {
	t.Helper()
	src := repotest.NewSource(t, "main")
	src.Write(t, "sleep.yml", sleepPlaybook)
	src.Write(t, "ping.yml", pingPlaybook)
	src.Git(t, "add", "--", "sleep.yml", "ping.yml")
	src.Git(t, "commit", "--quiet", "--message", "playbooks")
	server := call(t, addr, "POST", "/api/servers", map[string]any{"name": "this-machine", "connection": "local"}, http.StatusCreated)
	repo := call(t, addr, "POST", "/api/repositories", map[string]any{"name": "sample", "url": src.Dir}, http.StatusCreated)
	return repo["id"], server["id"]
}

// startSleepingRun starts a run of the sleep playbook on the program p,
// and waits until its task sleeps. It returns the run's id, the processes
// of its Ansible, which hold the sleeper, and what lists every process
// seen under p from the start of the run.
//
// Those processes are found by process and parent ids alone, starting
// from p's, so no other program's arguments are read.
func startSleepingRun(t *testing.T, p *process, addr string, repoID, serverID any) (any, []ansibletest.Proc, func() []ansibletest.Proc) {
	t.Helper()
	// p is this process's child, so its id goes to no other process
	// before the test has ended.
	mangest, ok := ansibletest.Find(ansibletest.Processes(t), p.cmd.Process.Pid)
	if !ok {
		t.Fatalf("mangest, process %d, is not running", p.cmd.Process.Pid)
	}
	following := ansibletest.Follow(t, mangest)
	seen := func() []ansibletest.Proc { return slices.DeleteFunc(following(), mangest.Is) }
	t.Cleanup(func() {
		// Nothing is left running, whatever the test found. startProcess
		// stops mangest itself.
		ansibletest.Kill(t, seen())
	})
	marks := t.TempDir()
	run := call(t, addr, "POST", "/api/runs", map[string]any{
		"repository_id": repoID, "playbook": "sleep.yml", "server_ids": []any{serverID},
		"arguments": map[string]any{"marks": marks},
	}, http.StatusAccepted)
	deadline := time.Now().Add(time.Minute)
	for {
		b, _ := os.ReadFile(filepath.Join(marks, "sleeper"))
		sleeper, err := strconv.Atoi(strings.TrimSpace(string(b)))
		// The sleeper is found as mangest's, so seen covers it.
		if err == nil && slices.ContainsFunc(seen(), func(p ansibletest.Proc) bool { return p.PID == sleeper }) {
			table := ansibletest.Processes(t)
			// The child of mangest the sleeper descends from is Ansible.
			if ansible, ok := ansibletest.Ancestor(table, sleeper, mangest.PID); ok {
				return run["id"], ansibletest.Tree(table, ansible), seen
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the sleeper did not start: %v", call(t, addr, "GET", fmt.Sprintf("/api/runs/%v", run["id"]), nil, http.StatusOK))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func wantRestarted(t *testing.T, run map[string]any) {
	t.Helper()
	if run["status"] != "failed" || run["reason"] != "restarted" || run["message"] != "mangest restarted" ||
		run["finished_at"] == nil {
		t.Errorf("run %v, want it failed with reason restarted and message \"mangest restarted\"", run)
	}
}

// Acceptance: after the program is killed mid-run and started again, the
// new start stops what the run's Ansible left running, then the run is
// failed with "mangest restarted" and its server accepts a new run. The
// test does not touch Ansible's processes itself.
func TestProcessKilledMidRunEndsTheRunOnRestart(t *testing.T) {
	data := t.TempDir()
	p := startProcess(t, os.Environ(), "--listen", "127.0.0.1:0", "--data", data)
	addr := p.listening(t)
	repoID, serverID := setup(t, addr)
	runID, tree, seen := startSleepingRun(t, p, addr, repoID, serverID)

	if err := p.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	p.wait(t)
	// Ansible runs in a session of its own, so it outlives a killed
	// mangest.
	if left := ansibletest.Running(t, tree, 0); len(left) != len(tree) {
		t.Fatalf("of Ansible's processes %v only %v are still running after mangest was killed", tree, left)
	}

	p2 := startProcess(t, os.Environ(), "--listen", "127.0.0.1:0", "--data", data)
	addr = p2.listening(t)
	// The start stops them before it serves.
	if left := ansibletest.Running(t, slices.Concat(tree, seen()), 5*time.Second); len(left) != 0 {
		t.Errorf("Ansible's processes %v are still running after mangest started again", left)
	}
	ended := call(t, addr, "GET", fmt.Sprintf("/api/runs/%v", runID), nil, http.StatusOK)
	wantRestarted(t, ended)
	if ended["exit_code"] != nil {
		t.Errorf("exit_code %v, want null: nothing saw Ansible exit", ended["exit_code"])
	}
	if !strings.Contains(p2.stderr.String(), "marked failed") {
		t.Errorf("the start did not say it ended a run left running:\n%s", p2.stderr.String())
	}
	if _, err := os.Lstat(filepath.Join(data, "runs", fmt.Sprint(runID), "ansible.json")); !os.IsNotExist(err) {
		t.Errorf("the run's ansible.json is still there: %v", err)
	}
	health := call(t, addr, "GET", "/api/health", nil, http.StatusOK)
	if stuck, ok := health["stuck_runs"].([]any); !ok || len(stuck) != 0 {
		t.Errorf("health %v, want no stuck run", health)
	}
	call(t, addr, "POST", fmt.Sprintf("/api/runs/%v/cancel", runID), nil, http.StatusConflict)

	next := call(t, addr, "POST", "/api/runs", map[string]any{
		"repository_id": repoID, "playbook": "ping.yml", "server_ids": []any{serverID},
	}, http.StatusAccepted)
	deadline := time.Now().Add(time.Minute)
	for next["status"] == "running" && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		next = call(t, addr, "GET", fmt.Sprintf("/api/runs/%v", next["id"]), nil, http.StatusOK)
	}
	if next["status"] != "succeeded" {
		t.Errorf("the next run on the server is %v, want it succeeded", next)
	}
	if err := p2.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if code := p2.wait(t); code != 0 {
		t.Errorf("exit status %d after SIGTERM: %s", code, p2.stderr.String())
	}
}

// On SIGINT or SIGTERM the program stops each running run's Ansible and
// what it started, records the run as failed with reason restarted, and
// exits 0.
func TestProcessSignalStopsRunningRuns(t *testing.T) {
	for name, sig := range map[string]os.Signal{"SIGINT": os.Interrupt, "SIGTERM": syscall.SIGTERM} {
		t.Run(name, func(t *testing.T) {
			data := t.TempDir()
			p := startProcess(t, os.Environ(), "--listen", "127.0.0.1:0", "--data", data)
			addr := p.listening(t)
			repoID, serverID := setup(t, addr)
			runID, tree, seen := startSleepingRun(t, p, addr, repoID, serverID)

			if err := p.cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			if code := p.wait(t); code != 0 {
				t.Errorf("exit status %d, want 0: %s", code, p.stderr.String())
			}
			if left := ansibletest.Running(t, slices.Concat(tree, seen()), 5*time.Second); len(left) != 0 {
				t.Errorf("Ansible's processes %v are still running after mangest exited", left)
			}

			p2 := startProcess(t, os.Environ(), "--listen", "127.0.0.1:0", "--data", data)
			addr = p2.listening(t)
			wantRestarted(t, call(t, addr, "GET", fmt.Sprintf("/api/runs/%v", runID), nil, http.StatusOK))
			if strings.Contains(p2.stderr.String(), "marked failed") {
				t.Errorf("the run was left running for the next start to end:\n%s", p2.stderr.String())
			}
			p2.cmd.Process.Signal(syscall.SIGTERM)
			p2.wait(t)
		})
	}
}

// A second mangest started on the same data folder, here also on the
// address the first one uses, exits without touching the first one's
// runs: its run is still running, with its Ansible, until it is cancelled.
func TestProcessSecondStartLeavesTheRunningRunAlone(t *testing.T) {
	data := t.TempDir()
	p := startProcess(t, os.Environ(), "--listen", "127.0.0.1:0", "--data", data)
	addr := p.listening(t)
	repoID, serverID := setup(t, addr)
	runID, tree, seen := startSleepingRun(t, p, addr, repoID, serverID)

	p2 := startProcess(t, os.Environ(), "--listen", addr, "--data", data)
	if code := p2.wait(t); code != 1 {
		t.Errorf("the second start exited %d, want 1", code)
	}
	if !strings.Contains(p2.stderr.String(), "another mangest is already using this data folder") {
		t.Errorf("the second start does not say why it stopped:\n%s", p2.stderr.String())
	}
	if run := call(t, addr, "GET", fmt.Sprintf("/api/runs/%v", runID), nil, http.StatusOK); run["status"] != "running" {
		t.Errorf("the first mangest's run is %v, want it still running", run)
	}
	if left := ansibletest.Running(t, tree, 0); len(left) != len(tree) {
		t.Errorf("of Ansible's processes %v only %v are still running", tree, left)
	}
	// The same server is still busy with the run.
	busy := call(t, addr, "POST", "/api/runs", map[string]any{
		"repository_id": repoID, "playbook": "ping.yml", "server_ids": []any{serverID},
	}, http.StatusConflict)
	if errBody, _ := busy["error"].(map[string]any); errBody["code"] != "server_busy" {
		t.Errorf("a second run on the server answered %v, want server_busy", busy)
	}

	call(t, addr, "POST", fmt.Sprintf("/api/runs/%v/cancel", runID), nil, http.StatusAccepted)
	deadline := time.Now().Add(15 * time.Second)
	run := call(t, addr, "GET", fmt.Sprintf("/api/runs/%v", runID), nil, http.StatusOK)
	for run["status"] == "running" && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		run = call(t, addr, "GET", fmt.Sprintf("/api/runs/%v", runID), nil, http.StatusOK)
	}
	if run["status"] != "cancelled" {
		t.Errorf("run %v, want it cancelled", run)
	}
	if left := ansibletest.Running(t, seen(), 5*time.Second); len(left) != 0 {
		t.Errorf("Ansible's processes %v are still running after the cancel", left)
	}
	if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if code := p.wait(t); code != 0 {
		t.Errorf("exit status %d after SIGTERM: %s", code, p.stderr.String())
	}
}

// A start that cannot listen, after Recover left a run stuck, stops trying
// the run again before it closes the database, and leaves the run as it
// was for the next start.
func TestStartThatCannotListenStopsTryingStuckRuns(t *testing.T) {
	data := t.TempDir()
	addr, _, stop := startRun(t, []string{"--listen", "127.0.0.1:0", "--data", data})
	repoID, serverID := setup(t, addr)
	if code := stop(); code != 0 {
		t.Fatalf("exit status %d", code)
	}
	db, err := sql.Open("sqlite", filepath.Join(data, "mangest.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	res, err := db.Exec(`INSERT INTO runs (repository_id, playbook, arguments_json, dry_run,
		tags_json, skip_tags_json, timeout_seconds, status, reason, message, notes_json, commit_hash,
		used_last_commit, ansible_version, started_by, started_at, finished_at, exit_code)
		VALUES (?, 'sleep.yml', '{}', 0, '[]', '[]', 1800, 'running', NULL, '', '[]', 'abc', 0, '2.21.0',
		'admin', '2026-12-06T00:00:00Z', NULL, NULL)`, repoID)
	if err != nil {
		t.Fatal(err)
	}
	runID, _ := res.LastInsertId()
	if _, err := db.Exec(`INSERT INTO run_servers (run_id, position, server_id, server_name)
		VALUES (?, 0, ?, 'this-machine')`, runID, serverID); err != nil {
		t.Fatal(err)
	}
	// A file that cannot be read: its Ansible may run, so the run is stuck.
	dir := filepath.Join(data, "runs", strconv.FormatInt(runID, 10))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ansible.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}

	var stderr syncBuffer
	refuse := func(string, string) (net.Listener, error) { return nil, errors.New("address in use") }
	if code := run(context.Background(), []string{"--listen", "127.0.0.1:0", "--data", data}, io.Discard, &stderr, refuse); code != 1 {
		t.Errorf("exit status %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "could not stop what these runs left running") {
		t.Errorf("the start did not report the stuck run:\n%s", stderr.String())
	}
	var stacks bytes.Buffer
	if err := pprof.Lookup("goroutine").WriteTo(&stacks, 1); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stacks.String(), "retryStuck") {
		t.Errorf("the start returned while still trying stuck runs again:\n%s", stacks.String())
	}
	var status string
	if err := db.QueryRow(`SELECT status FROM runs WHERE id = ?`, runID).Scan(&status); err != nil || status != "running" {
		t.Errorf("the run is %q (%v), want it still running", status, err)
	}
}
