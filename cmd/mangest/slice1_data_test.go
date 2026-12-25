//go:build unix

package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"mangest/internal/repos/repotest"
)

// slice1Folder makes a new data folder holding the database the slice-1
// program wrote in testdata/slice1/make.sh. The file is copied, because
// opening it changes it.
func slice1Folder(t *testing.T) string {
	t.Helper()
	data := t.TempDir()
	db, err := os.ReadFile(filepath.Join("testdata", "slice1", "mangest.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "mangest.db"), db, 0o600); err != nil {
		t.Fatal(err)
	}
	return data
}

// asSlice2Answers turns an answer of the slice-1 program into what this
// program answers for the same record. Four things differ, all from the
// slice-2 contract and the data model: a server's groups are a set, kept
// one row each in server_groups, and so answered sorted; a server carries
// the fields of docs/api-slice-2.md, Servers, which for a server slice 1
// added put it in project 1's default environment, by hand, with the
// status its test gives; a run carries show_diff and ran_for_real
// (docs/api-slice-2.md, Dry runs), which for a run slice 1 made are false
// and [], and the fields of Runs, Run object; and a repository carries
// project_id and the sync_ fields (docs/api-slice-2.md, Repositories),
// which for a repository slice 1 synced are project 1 and a good sync.
func asSlice2Answers(v any) {
	switch v := v.(type) {
	case map[string]any:
		if groups, ok := v["groups"].([]any); ok {
			slices.SortFunc(groups, func(a, b any) int { return strings.Compare(a.(string), b.(string)) })
		}
		if _, ok := v["writable"]; ok {
			v["project_id"] = float64(1)
			v["sync_status"] = "synced"
			v["sync_error"] = ""
			v["sync_detail"] = ""
			v["sync_failed_at"] = nil
			// docs/api-slice-3.md, Task files: off for every repository.
			v["task_files"] = false
			v["auto_tasks"] = true
			// docs/api-slice-5.md, Credentials: no stored credential yet.
			v["auth_credential_id"] = nil
			// docs/api-slice-7.md, "The repository's git host": a folder
			// on this machine is not reached by ssh.
			v["ssh_host"] = ""
			v["ssh_port"] = float64(0)
			v["host_key_state"] = "none"
			v["host_key_type"] = ""
			v["host_key_fingerprint"] = ""
			// Ruling D14: nothing confirmed, nothing changed.
			v["host_key_confirmed_at"] = nil
			v["host_key_confirmed_by"] = ""
			v["host_key_changed_fingerprint"] = ""
			v["host_key_changed_type"] = ""
			v["host_key_changed_at"] = nil
		}
		if _, ok := v["ssh_key_path"]; ok {
			v["project_id"] = float64(1)
			v["environment"] = map[string]any{"id": float64(1), "name": "default", "protected": false}
			v["origin"] = "manual"
			v["inventory_source_id"] = nil
			v["in_inventory"] = true
			v["left_inventory_at"] = nil
			// Every server in the slice-1 folder passed its test.
			if v["test"].(map[string]any)["status"] != "passed" {
				panic("asSlice2Answers: a slice-1 server whose test did not pass needs its status worked out here")
			}
			v["status"] = "ready"
			v["status_reason"] = ""
			// docs/api-slice-5.md, Credentials and host keys: none yet.
			v["ssh_credential_id"] = nil
			v["become_credential_id"] = nil
			v["host_key_trusted"] = false
			v["host_key_fingerprint"] = ""
			// docs/api-slice-7.md, Host keys: the upgrade finds no line
			// for them in a slice-1 folder, so none is confirmed.
			v["host_key_type"] = ""
			v["host_key_state"] = "none"
			// Ruling D14: nothing confirmed, nothing changed.
			v["host_key_confirmed_at"] = nil
			v["host_key_confirmed_by"] = ""
			v["host_key_changed_fingerprint"] = ""
			v["host_key_changed_type"] = ""
			v["host_key_changed_at"] = nil
			// docs/api-slice-8.md, "Server facts": never read.
			v["facts"] = nil
		}
		if _, ok := v["playbook"]; ok {
			v["show_diff"] = false
			v["ran_for_real"] = []any{}
			// docs/api-slice-2.md, Runs, Run object: a slice-1 run is project
			// 1's, started by the admin account migration 0006 made, on
			// servers added by hand, with no confirmation.
			v["project_id"] = float64(1)
			v["started_by_user_id"] = float64(1)
			v["inventory_path"] = ""
			v["confirmed_protected"] = false
			// docs/api-slice-3.md, Run a task: a run of a playbook names no
			// task.
			v["task_id"] = nil
			v["task_name"] = ""
			v["task_version"] = nil
			// docs/api-slice-3.md, Inventory from another repository: servers
			// added by hand name no inventory repository.
			v["inventory_repository_id"] = nil
			v["inventory_commit"] = ""
			// docs/api-workspace.md, Run results: the local owner sees
			// what every run produced.
			v["may_see_results"] = true
		}
		if _, ok := v["counts"]; ok {
			// Slice 1 kept no server's environment or address in a run.
			v["environment"] = ""
			v["address"] = ""
		}
		for _, x := range v {
			asSlice2Answers(x)
		}
	case []any:
		for _, x := range v {
			asSlice2Answers(x)
		}
	}
}

// Acceptance: a data folder made by the slice-1 program opens, and its
// servers, repositories and runs read back the same through the API. Slice
// 1 deleted its newest server, 3, and its newest repository, 2, so only the
// id counters remember them: the ids handed out next are 4 and 3, and no id
// slice 1 gave out is given out again.
func TestSlice1DataFolderReadsBackTheSame(t *testing.T) {
	data := slice1Folder(t)
	addr, stderr, stop := startRun(t, []string{"--listen", "127.0.0.1:0", "--data", data})

	files, err := filepath.Glob(filepath.Join("testdata", "slice1", "answers", "*.json"))
	if err != nil || len(files) != 8 {
		t.Fatalf("answers: %q, %v", files, err)
	}
	for _, file := range files {
		path := "/api/" + strings.ReplaceAll(strings.TrimSuffix(filepath.Base(file), ".json"), "-", "/")
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var want any
		if err := json.Unmarshal(b, &want); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		asSlice2Answers(want)
		got := call(t, addr, "GET", path, nil, http.StatusOK)
		if !reflect.DeepEqual(any(got), want) {
			gotJSON, _ := json.Marshal(got)
			wantJSON, _ := json.Marshal(want)
			t.Errorf("GET %s:\n got %s\nwant %s", path, gotJSON, wantJSON)
		}
	}

	server := call(t, addr, "POST", "/api/servers", map[string]any{"name": "gone", "connection": "local", "groups": []string{"web"}},
		http.StatusCreated)
	if server["id"] != float64(4) {
		t.Errorf("new server id %v, want 4: slice 1 gave out 1 to 3", server["id"])
	}
	if g := server["groups"]; !reflect.DeepEqual(g, []any{"web"}) {
		t.Errorf("new server groups %v, want [web]", g)
	}
	src := repotest.NewSource(t, "main")
	src.Write(t, "ping.yml", pingPlaybook)
	src.Git(t, "add", "--", "ping.yml")
	src.Git(t, "commit", "--quiet", "--message", "playbooks")
	repo := call(t, addr, "POST", "/api/repositories", map[string]any{"name": "gone-repo", "url": src.Dir}, http.StatusCreated)
	if repo["id"] != float64(3) {
		t.Errorf("new repository id %v, want 3: slice 1 gave out 1 and 2", repo["id"])
	}

	if code := stop(); code != 0 {
		t.Fatalf("exit status %d: %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), `migrations="[5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20 21 22 23 24 25 26 27 28 29 30 31 32 33 34 35 36 37 38 39 40 41 42]"`) {
		t.Errorf("the program did not apply 0005 to 0042 to slice 1's folder: %s", stderr.String())
	}
	db, err := sql.Open("sqlite", filepath.Join(data, "mangest.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() {
		t.Error("PRAGMA foreign_key_check is not empty after the migrations")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

// Server statuses on a data folder from slice 1. Migration 0010 could sort a slice-1
// test only by the check that failed, so it wrote every failed login as
// unreachable. The program sorts each by what SSH printed before it
// answers, so status, status_reason and the status filter follow the
// contract's table without a new test. The refused connection is the
// control, which 0010 already had right.
func TestSlice1FailedLoginsAreSortedByTheirText(t *testing.T) {
	data := slice1Folder(t)
	const via = "Task failed: Failed to connect to the host via ssh: "
	failures := []struct{ name, message, detail, want string }{
		{"refused", "mangest could not connect to 192.0.2.10 on port 22. Check the address and port, and that the server is on and accepts SSH connections.",
			via + "ssh: connect to host 192.0.2.10 port 22: Connection refused", "unreachable"},
		{"denied", "The server refused the login as deploy. Check the SSH user and the key file, and that the server accepts that key.",
			via + "deploy@192.0.2.10: Permission denied (publickey).", "login_failed"},
		{"reset", "mangest could not connect to 192.0.2.10 on port 22. Check the address and port, and that the server is on and accepts SSH connections.",
			via + "kex_exchange_identification: read: Connection reset by peer\nConnection reset by 192.0.2.10 port 22", "failed"},
		{"hostkey", "The server's SSH key changed since mangest first connected, so mangest did not log in. Ask whoever runs the server whether it was rebuilt before you trust it again.",
			via + "@    WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED!     @\nHost key verification failed.", "failed"},
	}
	db, err := sql.Open("sqlite", filepath.Join(data, "mangest.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range failures {
		test, err := json.Marshal(map[string]any{"status": "failed", "tested_at": "2026-12-06T21:20:00Z", "checks": []map[string]string{
			{"name": "login", "status": "failed", "message": f.message, "detail": f.detail},
			{"name": "python", "status": "skipped", "message": "Skipped because an earlier check failed.", "detail": ""},
		}})
		if err != nil {
			t.Fatal(err)
		}
		// The slice-1 table, as slice 1 wrote a server whose login failed.
		if _, err := db.Exec(`INSERT INTO servers (name, connection, address, ssh_user, ssh_port, ssh_key_path, created_at, test_json)
			VALUES (?, 'ssh', '192.0.2.10', 'deploy', 22, '/home/me/.ssh/id_ed25519', '2026-12-06T21:20:00Z', ?)`,
			f.name, string(test)); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	addr, stderr, stop := startRun(t, []string{"--listen", "127.0.0.1:0", "--data", data})
	names := func(path string) []string {
		t.Helper()
		out := []string{}
		for _, s := range call(t, addr, "GET", path, nil, http.StatusOK)["servers"].([]any) {
			out = append(out, s.(map[string]any)["name"].(string))
		}
		return out
	}
	for status, want := range map[string][]string{
		"unreachable":  {"refused"},
		"login_failed": {"denied"},
		"failed":       {"reset", "hostkey"},
		"ready":        {"this-machine", "spare"},
		"not_tested":   {},
	} {
		for _, prefix := range []string{"/api", "/api/projects/1"} {
			if got := names(prefix + "/servers?status=" + status); !slices.Equal(got, want) {
				t.Errorf("%s/servers?status=%s: %q, want %q", prefix, status, got, want)
			}
		}
	}
	for _, s := range call(t, addr, "GET", "/api/projects/1/servers", nil, http.StatusOK)["servers"].([]any) {
		srv := s.(map[string]any)
		for _, f := range failures {
			if srv["name"] == f.name && (srv["status"] != f.want || srv["status_reason"] != f.message) {
				t.Errorf("%s: status %v, reason %v; want %q, %q", f.name, srv["status"], srv["status_reason"], f.want, f.message)
			}
		}
		one := call(t, addr, "GET", "/api/projects/1/servers/"+strconv.Itoa(int(srv["id"].(float64))), nil, http.StatusOK)
		if one["status"] != srv["status"] || one["status_reason"] != srv["status_reason"] {
			t.Errorf("%s reads %v, %v alone and %v, %v in the list", srv["name"], one["status"], one["status_reason"], srv["status"], srv["status_reason"])
		}
	}
	if code := stop(); code != 0 {
		t.Fatalf("exit status %d: %s", code, stderr.String())
	}
}
