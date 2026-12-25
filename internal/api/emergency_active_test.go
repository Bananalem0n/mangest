package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestEmergencyStopCrossProject(t *testing.T) {
	x := newApprovalAPI(t)
	x.actAs(t, "owner")
	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"protected": false, "require_approval": false}`, http.StatusOK)
	x.pushPlaybook(t, `- name: Sleep
  hosts: all
  gather_facts: false
  tasks:
    - name: Sleep
      ansible.builtin.shell: sleep 300
`)
	project := x.want(t, "POST", "/api/projects", `{"name":"Second project"}`, http.StatusCreated)
	projectID := id(project["id"])
	repo := x.want(t, "POST", fmt.Sprintf("/api/projects/%d/repositories", projectID), connectBody("second-pack", x.pack), http.StatusCreated)
	server := id(x.want(t, "POST", fmt.Sprintf("/api/projects/%d/servers", projectID), `{"name":"second","connection":"local"}`, http.StatusCreated)["id"])
	start := func(projectID, repositoryID, serverID int64) int64 {
		out := x.want(t, "POST", fmt.Sprintf("/api/projects/%d/runs", projectID), fmt.Sprintf(`{"repository_id":%d,"playbook":"playbooks/show-values.yml","server_ids":[%d],"arguments":{}}`, repositoryID, serverID), http.StatusAccepted)
		return id(out["id"])
	}
	first := start(1, 1, x.server)
	other := start(projectID, id(repo["id"]), server)
	waitRunning := func(runID int64) {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) && x.count(t, `SELECT count(*) FROM runs WHERE id = ? AND status = 'running'`, runID) != 1 {
			time.Sleep(10 * time.Millisecond)
		}
		if x.count(t, `SELECT count(*) FROM runs WHERE id = ? AND status = 'running'`, runID) != 1 {
			t.Fatalf("run %d did not become active", runID)
		}
	}
	waitRunning(first)
	waitRunning(other)

	x.actAs(t, "operator")
	x.refused(t, "POST", "/api/projects/999/emergency-stop", `{"reason":"invalid"}`, http.StatusNotFound, "project_not_found")
	out := x.engage(t, "operator", `{"reason":"active run unsafe"}`)
	if got := jsonText(out["runs_asked_to_stop"]); got != fmt.Sprintf("[%d]", first) {
		t.Fatalf("runs_asked_to_stop = %s, want [%d]", got, first)
	}
	finished := x.waitRun(t, first)
	if finished["status"] != "cancelled" || !strings.Contains(jsonText(finished["notes"]), "Stopped by the project's emergency stop.") {
		t.Fatalf("project 1 emergency result = %v", finished)
	}
	if still := x.count(t, `SELECT count(*) FROM runs WHERE id = ? AND status = 'running'`, other); still != 1 {
		t.Fatalf("project 2 run count = %d, want 1", still)
	}

	x.actAs(t, "admin")
	x.want(t, "POST", "/api/projects/1/emergency-stop/release", `{"reason":"safe","revision":1}`, http.StatusOK)
	x.actAs(t, "owner")
	newRun := start(1, 1, x.server)
	if got := x.count(t, `SELECT count(*) FROM runs WHERE id = ? AND status = 'running'`, newRun); got != 1 {
		t.Fatalf("post-release run count = %d, want 1", got)
	}
	// Ordinary cancellation must not attach the earlier emergency's note.
	x.want(t, "POST", fmt.Sprintf("/api/projects/1/runs/%d/cancel", newRun), `{}`, http.StatusAccepted)
	finishedNew := x.waitRun(t, newRun)
	x.want(t, "POST", fmt.Sprintf("/api/projects/%d/runs/%d/cancel", projectID, other), `{}`, http.StatusAccepted)
	if strings.Contains(jsonText(finishedNew["notes"]), "Stopped by the project's emergency stop.") {
		t.Fatalf("post-release run inherited emergency-stop note: %v", finishedNew)
	}
	x.waitAll(t)
}

func TestEmergencyStopInterruptsOnlyActiveProjectRuns(t *testing.T) {
	x := newApprovalAPI(t)
	x.actAs(t, "owner")
	x.want(t, "PATCH", "/api/projects/1/environments/1", `{"protected": false, "require_approval": false}`, http.StatusOK)
	x.pushPlaybook(t, `- name: Sleep
  hosts: all
  gather_facts: false
  tasks:
    - name: Sleep
      ansible.builtin.shell: sleep 300
`)
	started := x.want(t, "POST", "/api/projects/1/runs", fmt.Sprintf(`{"repository_id":1,"playbook":"playbooks/show-values.yml","server_ids":[%d],"arguments":{}}`, x.server), http.StatusAccepted)
	runID := id(started["id"])
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if x.count(t, `SELECT count(*) FROM runs WHERE id = ? AND status = 'running'`, runID) == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if x.count(t, `SELECT count(*) FROM runs WHERE id = ? AND status = 'running'`, runID) != 1 {
		t.Fatal("run did not become active")
	}

	x.actAs(t, "operator")
	out := x.engage(t, "operator", `{"reason":"active run unsafe"}`)
	if got := jsonText(out["runs_asked_to_stop"]); got != fmt.Sprintf("[%d]", runID) {
		t.Fatalf("runs_asked_to_stop = %s, want [%d]", got, runID)
	}
	finished := x.waitRun(t, runID)
	if finished["status"] != "cancelled" {
		t.Fatalf("run after emergency stop = %v", finished)
	}
	if !strings.Contains(jsonText(finished["notes"]), "Stopped by the project's emergency stop.") {
		t.Fatalf("run notes = %v, missing emergency stop note", finished["notes"])
	}
	x.waitAll(t)

	x.actAs(t, "admin")
	x.want(t, "POST", "/api/projects/1/emergency-stop/release", `{"reason":"safe","revision":1}`, http.StatusOK)
	x.actAs(t, "owner")
	second := x.want(t, "POST", "/api/projects/1/runs", fmt.Sprintf(`{"repository_id":1,"playbook":"playbooks/show-values.yml","server_ids":[%d],"arguments":{}}`, x.server), http.StatusAccepted)
	x.want(t, "POST", "/api/projects/1/emergency-stop", `{"reason":"stop again"}`, http.StatusOK)
	x.waitRun(t, id(second["id"]))
}
