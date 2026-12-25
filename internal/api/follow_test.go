package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"mangest/internal/ansible/ansibletest"
	"mangest/internal/repos/repotest"
)

// sourceJSON is the contract's inventory source object, decoded strictly
// so a missing or extra field shows.
type sourceJSON struct {
	ID           int64  `json:"id"`
	ProjectID    int64  `json:"project_id"`
	RepositoryID int64  `json:"repository_id"`
	Path         string `json:"path"`
	Environment  struct {
		ID        int64  `json:"id"`
		Name      string `json:"name"`
		Protected bool   `json:"protected"`
	} `json:"environment"`
	SSHUser     string  `json:"ssh_user"`
	SSHKeyPath  string  `json:"ssh_key_path"`
	UsesSudo    bool    `json:"uses_sudo"`
	Status      string  `json:"status"`
	Error       string  `json:"error"`
	ReadCommit  string  `json:"read_commit"`
	ReadAt      *string `json:"read_at"`
	ServerCount int     `json:"server_count"`
	Skipped     []struct {
		Name   string `json:"name"`
		Reason string `json:"reason"`
	} `json:"skipped"`
	CreatedAt          string `json:"created_at"`
	SSHCredentialID    *int64 `json:"ssh_credential_id"`
	BecomeCredentialID *int64 `json:"become_credential_id"`
}

func decodeSource(t *testing.T, r response, status int) sourceJSON {
	t.Helper()
	var s sourceJSON
	decodeStrict(t, r, status, &s)
	if !bytes.Contains(r.body, []byte(`"skipped":[`)) {
		t.Errorf("skipped is not a list: %s", r.body)
	}
	return s
}

// changeJSON is an entry of a sync's inventory_changes.
type changeJSON struct {
	SourceID int64    `json:"source_id"`
	Path     string   `json:"path"`
	Status   string   `json:"status"`
	Added    []string `json:"added"`
	Updated  []string `json:"updated"`
	Removed  []string `json:"removed"`
}

func inventoryChanges(t *testing.T, r response) []changeJSON {
	t.Helper()
	repo := decodeRepo(t, r, http.StatusOK)
	if repo.InventoryChanges == nil {
		t.Fatalf("no inventory_changes: %s", r.body)
	}
	var out []changeJSON
	dec := json.NewDecoder(bytes.NewReader(*repo.InventoryChanges))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil || out == nil {
		t.Fatalf("inventory_changes %s: %v", *repo.InventoryChanges, err)
	}
	return out
}

const labINI = `[web]
web-1
web-2

[db]
db-1

[lab:children]
web
db

[all:vars]
ansible_connection=local
`

// The calls on followed files, the sync's inventory_changes, and the
// refusals that protect a file's servers and its repository.
func TestFollowedFileCalls(t *testing.T) {
	ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), ansibletest.Reply{})
	a := newInventoryAPI(t, map[string]string{"inventories/lab.ini": labINI, "inventories/broken.ini": "[web\nweb-1\n"})
	const base = "/api/projects/1/inventory-sources"
	follow := func(body string) response { return call(t, a.ts, "POST", base, body) }

	// Refusals leave nothing behind.
	wantError(t, follow(`{"repository_id": 1, "path": "inventories/none.ini", "environment_id": 1}`),
		http.StatusUnprocessableEntity, "inventory_not_found")
	e := wantError(t, follow(`{"repository_id": 1, "path": "inventories/broken.ini", "environment_id": 1}`),
		http.StatusUnprocessableEntity, "inventory_unreadable")
	if _, ok := e.Error.Details["output"].(string); !ok {
		t.Errorf("details %v lack output", e.Error.Details)
	}
	wantError(t, follow(`{"repository_id": 1, "path": "inventories/lab.ini"}`), http.StatusUnprocessableEntity, "validation_error")
	wantError(t, follow(`{"repository_id": 1, "path": "inventories/lab.ini", "environment_id": 1, "x": 1}`),
		http.StatusUnprocessableEntity, "validation_error")
	wantError(t, follow(`{"repository_id": 99, "path": "inventories/lab.ini", "environment_id": 1}`),
		http.StatusNotFound, "repository_not_found")
	wantError(t, follow(`{"repository_id": 1, "path": "inventories/lab.ini", "environment_id": 99}`),
		http.StatusNotFound, "environment_not_found")
	wantError(t, follow(`{"repository_id": 1, "path": "inventories/lab.ini", "environment_id": 1, "ssh_key_path": "relative/key"}`),
		http.StatusUnprocessableEntity, "validation_error")
	var list struct {
		InventorySources []sourceJSON `json:"inventory_sources"`
	}
	decodeStrict(t, call(t, a.ts, "GET", base, ""), http.StatusOK, &list)
	if len(list.InventorySources) != 0 {
		t.Fatalf("a refused follow left %+v", list)
	}

	src := decodeSource(t, follow(`{"repository_id": 1, "path": "inventories/lab.ini", "environment_id": 1}`), http.StatusCreated)
	if src.Status != "read" || src.ServerCount != 3 || src.Error != "" || src.ProjectID != 1 || src.RepositoryID != 1 ||
		src.Environment.Name != "default" || src.ReadAt == nil || len(src.ReadCommit) != 40 || src.UsesSudo {
		t.Errorf("followed file %+v", src)
	}
	wantError(t, follow(`{"repository_id": 1, "path": "inventories/lab.ini", "environment_id": 1}`), http.StatusConflict, "inventory_followed")
	decodeStrict(t, call(t, a.ts, "GET", base, ""), http.StatusOK, &list)
	if len(list.InventorySources) != 1 || list.InventorySources[0].ID != src.ID {
		t.Errorf("list %+v", list)
	}
	one := fmt.Sprintf("%s/%d", base, src.ID)
	if got := decodeSource(t, call(t, a.ts, "GET", one, ""), http.StatusOK); got.ID != src.ID {
		t.Errorf("get %+v", got)
	}
	wantError(t, call(t, a.ts, "GET", base+"/99", ""), http.StatusNotFound, "inventory_source_not_found")
	wantError(t, call(t, a.ts, "GET", base+"/x", ""), http.StatusNotFound, "inventory_source_not_found")

	// The file's servers cannot be changed or deleted by hand, nor can
	// the repository go.
	var servers struct {
		Servers []serverJSON `json:"servers"`
	}
	decodeStrict(t, call(t, a.ts, "GET", "/api/projects/1/servers?origin=inventory", ""), http.StatusOK, &servers)
	if len(servers.Servers) != 3 {
		t.Fatalf("servers %+v", servers)
	}
	web := fmt.Sprintf("/api/projects/1/servers/%d", servers.Servers[0].ID)
	wantError(t, call(t, a.ts, "PATCH", web, `{"environment_id": 1}`), http.StatusConflict, "server_from_inventory")
	wantError(t, call(t, a.ts, "DELETE", web, ""), http.StatusConflict, "server_from_inventory")
	wantError(t, call(t, a.ts, "DELETE", "/api/projects/1/repositories/1", ""), http.StatusConflict, "repository_in_use")

	// Changing the settings.
	got := decodeSource(t, call(t, a.ts, "PATCH", one, `{"ssh_user": "deploy", "uses_sudo": true}`), http.StatusOK)
	if got.SSHUser != "deploy" || !got.UsesSudo || got.ServerCount != 3 {
		t.Errorf("after the change %+v", got)
	}
	wantError(t, call(t, a.ts, "PATCH", one, `{"ssh_user": "-oProxyCommand=x"}`), http.StatusUnprocessableEntity, "validation_error")
	wantError(t, call(t, a.ts, "PATCH", one, `{"path": "inventories/other.ini"}`), http.StatusUnprocessableEntity, "validation_error")
	wantError(t, call(t, a.ts, "PATCH", one, `{"environment_id": 99}`), http.StatusNotFound, "environment_not_found")

	// Reading again takes no body, and does not sync.
	for _, body := range []string{"", "{}"} {
		decodeSource(t, call(t, a.ts, "POST", one+"/read", body), http.StatusOK)
	}
	wantError(t, call(t, a.ts, "POST", one+"/read", `{"x": 1}`), http.StatusUnprocessableEntity, "validation_error")

	// A sync reads the file again and says what changed.
	lab := filepath.Join(a.src, "inventories", "lab.ini")
	if err := os.WriteFile(lab, []byte(strings.Replace(labINI, "web-2\n", "web-3\n", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"commit", "--quiet", "-am", "web-3 in"}} {
		if _, err := repotest.Run(a.src, args...); err != nil {
			t.Fatal(err)
		}
	}
	changes := inventoryChanges(t, call(t, a.ts, "POST", "/api/projects/1/repositories/1/sync", ""))
	want := []changeJSON{{SourceID: src.ID, Path: "inventories/lab.ini", Status: "read", Added: []string{"web-3"},
		Updated: []string{}, Removed: []string{"web-2"}}}
	if fmt.Sprint(changes) != fmt.Sprint(want) {
		t.Errorf("inventory_changes %+v, want %+v", changes, want)
	}
	decodeStrict(t, call(t, a.ts, "GET", "/api/projects/1/servers?in_inventory=false", ""), http.StatusOK, &servers)
	if len(servers.Servers) != 1 || servers.Servers[0].Name != "web-2" {
		t.Errorf("out of the file: %+v", servers)
	}
	// A server out of the file can be deleted.
	if r := call(t, a.ts, "DELETE", fmt.Sprintf("/api/projects/1/servers/%d", servers.Servers[0].ID), ""); r.status != http.StatusNoContent {
		t.Errorf("delete web-2: %d %s", r.status, r.body)
	}

	// Stop following: its servers go, and the repository can go.
	if r := call(t, a.ts, "DELETE", one, ""); r.status != http.StatusNoContent {
		t.Fatalf("unfollow: %d %s", r.status, r.body)
	}
	wantError(t, call(t, a.ts, "GET", one, ""), http.StatusNotFound, "inventory_source_not_found")
	decodeStrict(t, call(t, a.ts, "GET", "/api/projects/1/servers", ""), http.StatusOK, &servers)
	if len(servers.Servers) != 0 {
		t.Errorf("servers left: %+v", servers)
	}
	if changes := inventoryChanges(t, call(t, a.ts, "POST", "/api/projects/1/repositories/1/sync", "")); len(changes) != 0 {
		t.Errorf("inventory_changes %+v with no followed file", changes)
	}

	var actions []string
	for _, e := range events(t, a.ts, 1) {
		switch e.SubjectType {
		case "inventory_source":
			if e.Actor != "admin" || e.ActorUserID == nil {
				t.Errorf("event %+v not by the person", e)
			}
			actions = append(actions, e.Action)
		case "server":
			if e.Action != "server.removed" && (e.Actor != "mangest" || e.ActorUserID != nil) {
				t.Errorf("event %+v not by mangest", e)
			}
		}
	}
	slices.Reverse(actions)
	if !slices.Equal(actions, []string{"inventory_source.followed", "inventory_source.updated", "inventory_source.unfollowed"}) {
		t.Errorf("inventory_source events %v", actions)
	}
	if r := call(t, a.ts, "DELETE", "/api/projects/1/repositories/1", ""); r.status != http.StatusNoContent {
		t.Errorf("delete the repository: %d %s", r.status, r.body)
	}
}

// A sync that fails is kept on the repository, and its followed files are
// not read again.
func TestFailedSyncKeepsFollowedFile(t *testing.T) {
	ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), ansibletest.Reply{})
	a := newInventoryAPI(t, map[string]string{"inventories/lab.ini": labINI})
	src := decodeSource(t, call(t, a.ts, "POST", "/api/projects/1/inventory-sources",
		`{"repository_id": 1, "path": "inventories/lab.ini", "environment_id": 1}`), http.StatusCreated)
	moved := a.src + "-moved"
	if err := os.Rename(a.src, moved); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Rename(moved, a.src) })
	wantError(t, call(t, a.ts, "POST", "/api/projects/1/repositories/1/sync", ""), http.StatusBadGateway, "sync_failed")
	repo := decodeRepo(t, call(t, a.ts, "GET", "/api/projects/1/repositories/1", ""), http.StatusOK)
	if repo.SyncStatus != "sync_failed" || repo.SyncError == "" || repo.SyncFailedAt == nil {
		t.Errorf("repository %+v", repo)
	}
	got := decodeSource(t, call(t, a.ts, "GET", fmt.Sprintf("/api/projects/1/inventory-sources/%d", src.ID), ""), http.StatusOK)
	if got.Status != "read" || got.ReadCommit != src.ReadCommit || got.ServerCount != 3 {
		t.Errorf("followed file %+v after a failed sync", got)
	}
}
