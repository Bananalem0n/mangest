package api

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// targetsOf asks which servers a task's playbook targets, by name.
func (a *taskAPI) targetsOf(t *testing.T, task int64) (map[string]any, []any) {
	t.Helper()
	got := a.want(t, "GET", fmt.Sprintf("/api/projects/1/tasks/%d/targets", task), "", http.StatusOK)
	out := map[string]any{}
	for _, s := range got["servers"].([]any) {
		out[s.(obj)["name"].(string)] = s.(obj)["targeted"]
	}
	return out, got["notes"].([]any)
}

// Acceptance: on examples/sample-repo-3 with a followed file of
// examples/sample-repo-2, web-only.yml (hosts: web:!canary) targets the
// web servers of the file and the hand-added server in group web, and not
// the others. A hosts line that is a variable leaves every server unknown,
// with a note. A second question on the same commits does not start
// Ansible again.
func TestTargetsFromListHosts(t *testing.T) {
	a := newTaskAPI(t, nil)
	a.want(t, "POST", "/api/projects/1/servers", `{"name": "other-local", "connection": "local", "groups": ["db"]}`, http.StatusCreated)
	a.want(t, "POST", "/api/projects/1/inventory-sources", `{"repository_id": 2, "path": "inventories/lab.ini", "environment_id": 1}`, http.StatusCreated)
	web := id(a.want(t, "POST", "/api/projects/1/tasks", `{"repository_id": 1, "playbook": "playbooks/web-only.yml", "name": "Web"}`, http.StatusCreated)["id"])
	got, notes := a.targetsOf(t, web)
	want := map[string]any{"this-machine": true, "other-local": false, "web-1": true, "web-2": true, "db-1": false}
	if jsonText(got) != jsonText(want) || len(notes) != 0 {
		t.Errorf("targets %v notes %v, want %v", got, notes, want)
	}
	asked := a.targets.Asked()
	if asked != 2 {
		t.Errorf("Ansible was asked %d times, want once per inventory", asked)
	}
	a.targetsOf(t, web)
	if a.targets.Asked() != asked {
		t.Errorf("a second question on the same commits started Ansible again")
	}

	byVar := id(a.want(t, "POST", "/api/projects/1/tasks", `{"repository_id": 1, "playbook": "playbooks/by-variable.yml", "name": "By variable"}`, http.StatusCreated)["id"])
	got, notes = a.targetsOf(t, byVar)
	for name, v := range got {
		if v != nil {
			t.Errorf("%s: targeted %v for a hosts line that is a variable", name, v)
		}
	}
	if len(notes) != 2 {
		t.Errorf("notes %v, want one for each inventory", notes)
	}
	if a.targets.Asked() != asked {
		t.Errorf("a hosts line that is a variable started Ansible")
	}
}

// Acceptance: a playbook
// whose vars_files holds a pipe lookup is never handed to Ansible to list
// its hosts. The lookup would make a marker file; it must not exist.
func TestTargetsNeverRunAPlaybooksLookups(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "lookup-ran")
	a := newTaskAPI(t, map[string]string{
		"playbooks/sneaky.yml": fmt.Sprintf("- name: Looks harmless\n  hosts: all\n  gather_facts: false\n  vars_files:\n    - \"{{ lookup('pipe', 'touch %s') | default('x') }}\"\n  tasks: []\n", marker),
	})
	task := id(a.want(t, "POST", "/api/projects/1/tasks", `{"repository_id": 1, "playbook": "playbooks/sneaky.yml", "name": "Sneaky"}`, http.StatusCreated)["id"])
	before := a.targets.Asked()
	got, notes := a.targetsOf(t, task)
	if v := got["this-machine"]; v != nil {
		t.Errorf("targeted %v, want null", v)
	}
	if len(notes) != 1 || !strings.Contains(notes[0].(string), "vars_files") {
		t.Errorf("notes %v, want one naming vars_files", notes)
	}
	if a.targets.Asked() != before {
		t.Errorf("Ansible was started for a playbook with a templated vars_files")
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the playbook's lookup ran on this machine: %v", err)
	}
}
