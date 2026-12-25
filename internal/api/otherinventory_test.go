package api

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Acceptance: a playbook of repository 1 runs on servers from a
// followed file of repository 2 of the same project; the servers get the
// group_vars beside that file; the run records repository 2 and its
// commit. A run on servers from the playbook's own repository records that
// repository and the run's commit. No copy is left behind.
func TestRunWithInventoryFromAnotherRepository(t *testing.T) {
	a := newTaskAPI(t, nil)
	a.want(t, "POST", "/api/projects/1/inventory-sources", `{"repository_id": 2, "path": "inventories/lab.ini", "environment_id": 1}`, http.StatusCreated)
	srvs := map[string]int64{}
	for _, s := range a.want(t, "GET", "/api/projects/1/servers?origin=inventory", "", http.StatusOK)["servers"].([]any) {
		srvs[s.(obj)["name"].(string)] = id(s.(obj)["id"])
	}
	body := fmt.Sprintf(`{"repository_id": 1, "playbook": "playbooks/show-greeting.yml", "server_ids": [%d, %d]}`, srvs["web-1"], srvs["db-1"])
	run := a.waitRun(t, id(a.want(t, "POST", "/api/projects/1/runs", body, http.StatusAccepted)["id"]))
	if run["status"] != "succeeded" || run["inventory_repository_id"] != 2.0 || run["inventory_commit"] != head(t, a.inv) ||
		run["inventory_path"] != "inventories/lab.ini" || run["commit"] != head(t, a.pack) {
		t.Fatalf("run %v\n%s", run, call(t, a.ts, "GET", fmt.Sprintf("/api/projects/1/runs/%v/output?format=text", run["id"]), "").body)
	}
	rid := id(run["id"])
	if got := a.artifact(t, rid, "web-1.txt"); got != "from-the-repo-group-vars\n" {
		t.Errorf("web-1 got %q, want the group_vars beside the other repository's file", got)
	}
	if got := a.artifact(t, rid, "db-1.txt"); got != "none\n" {
		t.Errorf("db-1 got %q", got)
	}

	own := fmt.Sprintf(`{"repository_id": 2, "playbook": "playbooks/show-greeting.yml", "server_ids": [%d]}`, srvs["web-1"])
	run = a.waitRun(t, id(a.want(t, "POST", "/api/projects/1/runs", own, http.StatusAccepted)["id"]))
	if run["status"] != "succeeded" || run["inventory_repository_id"] != 2.0 || run["inventory_commit"] != run["commit"] {
		t.Errorf("run on the playbook's own file %v", run)
	}
	hand := a.waitRun(t, id(a.want(t, "POST", "/api/projects/1/runs", `{"repository_id": 1, "playbook": "playbooks/show-greeting.yml", "server_ids": [1]}`, http.StatusAccepted)["id"]))
	if hand["inventory_repository_id"] != nil || hand["inventory_commit"] != "" {
		t.Errorf("run on a server added by hand %v", hand)
	}
	entries, err := os.ReadDir(filepath.Join(a.data, "runs"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			t.Errorf("left in the runs folder: %s", e.Name())
		}
		if _, err := os.Stat(filepath.Join(a.data, "runs", e.Name(), "src")); err == nil {
			t.Errorf("run %s kept its copy", e.Name())
		}
	}
}
