package api

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// These tests remove a checkout, as a restored backup leaves its
// repository, and ask what reads it. Every refusal says to sync, and a sync
// is enough.

func loseCopy(t *testing.T, dir string) {
	t.Helper()
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
}

func wantSyncAdvice(t *testing.T, e obj) {
	t.Helper()
	if m, _ := e["message"].(string); !strings.Contains(m, "Sync th") || strings.Contains(m, "onnect") {
		t.Errorf("message %q, want it to say to sync", m)
	}
}

// A run fetches its repository by itself. When that fails there is no last
// commit to run, so none is offered, or used.
func TestRunWithoutARepositoryCopy(t *testing.T) {
	a := newRunsAPI(t)
	loseCopy(t, a.repos.CheckoutDir(1))
	away := a.source + "-away"
	if err := os.Rename(a.source, away); err != nil {
		t.Fatal(err)
	}
	ping := `"repository_id": 1, "playbook": "playbooks/ping.yml", "server_ids": [1]`
	for _, body := range []string{`{` + ping + `}`, `{` + ping + `, "use_last_commit": true}`} {
		e := wantError(t, a.start(t, body), http.StatusBadGateway, "sync_failed")
		if strings.Contains(e.Error.Message, "last commit") {
			t.Errorf("%s: message %q offers a commit mangest does not have", body, e.Error.Message)
		}
	}
	if err := os.Rename(away, a.source); err != nil {
		t.Fatal(err)
	}
	if ended := a.wait(t, started(t, a.start(t, `{`+ping+`}`)).ID); ended.Status != "succeeded" || ended.UsedLastCommit {
		t.Errorf("run once the source is back: %+v", ended)
	}
}

func TestTaskCallsWithoutARepositoryCopy(t *testing.T) {
	a := newTaskAPI(t, nil)
	a.want(t, "POST", "/api/projects/1/inventory-sources", `{"repository_id": 2, "path": "inventories/lab.ini", "environment_id": 1}`, http.StatusCreated)
	var web int64
	for _, s := range a.want(t, "GET", "/api/projects/1/servers?origin=inventory", "", http.StatusOK)["servers"].([]any) {
		if s.(obj)["name"] == "web-1" {
			web = id(s.(obj)["id"])
		}
	}
	task := id(a.want(t, "POST", "/api/projects/1/tasks", `{"repository_id": 1, "playbook": "playbooks/web-only.yml", "name": "Web"}`, http.StatusCreated)["id"])

	// The repository the servers come from: a run syncs only its own.
	loseCopy(t, filepath.Join(a.data, "repos", "2"))
	run := fmt.Sprintf(`{"repository_id": 1, "playbook": "playbooks/show-greeting.yml", "server_ids": [%d]}`, web)
	e := a.refused(t, "POST", "/api/projects/1/runs", run, http.StatusInternalServerError, "internal_error")
	wantSyncAdvice(t, e)
	if !strings.Contains(e["message"].(string), "inventories/lab.ini") {
		t.Errorf("message %q does not say which repository", e["message"])
	}
	if _, notes := a.targetsOf(t, task); len(notes) != 1 || !strings.Contains(notes[0].(string), "sync that repository") {
		t.Errorf("notes %v, want one that says to sync", notes)
	}
	a.want(t, "POST", "/api/projects/1/repositories/2/sync", `{}`, http.StatusOK)
	if got := a.waitRun(t, id(a.want(t, "POST", "/api/projects/1/runs", run, http.StatusAccepted)["id"])); got["status"] != "succeeded" {
		t.Errorf("run after the sync %v", got)
	}

	loseCopy(t, filepath.Join(a.data, "repos", "1"))
	wantSyncAdvice(t, a.refused(t, "POST", "/api/projects/1/tasks", `{"repository_id": 1, "playbook": "playbooks/web-only.yml", "name": "Web 2"}`,
		http.StatusInternalServerError, "internal_error"))
	wantSyncAdvice(t, a.refused(t, "GET", fmt.Sprintf("/api/projects/1/tasks/%d/targets", task), "", http.StatusInternalServerError, "internal_error"))
	wantSyncAdvice(t, a.refused(t, "GET", "/api/projects/1/repositories/1/scan", "", http.StatusInternalServerError, "internal_error"))
	a.want(t, "GET", "/api/projects/1/tasks", "", http.StatusOK)
	a.want(t, "POST", "/api/projects/1/repositories/1/sync", `{}`, http.StatusOK)
	a.targetsOf(t, task)
}

// A run that needs approval keeps its files when it is asked for, before
// any sync: "ask again" alone would go round for ever.
func TestAskWithoutARepositoryCopy(t *testing.T) {
	x := newApprovalAPI(t)
	loseCopy(t, x.srv.repos.CheckoutDir(1))
	x.actAs(t, "requester")
	wantSyncAdvice(t, x.refused(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/runs", x.task),
		fmt.Sprintf(`{"values": {"message": "m"}, "server_ids": [%d], "confirm_protected": true}`, x.server), http.StatusConflict, "revision_unavailable"))
	if n := x.count(t, `SELECT count(*) FROM run_approvals`); n != 0 {
		t.Errorf("%d requests recorded without their files", n)
	}
	x.actAs(t, "owner")
	x.want(t, "POST", "/api/projects/1/repositories/1/sync", `{}`, http.StatusOK)
	x.ask(t, "after the sync")
}
