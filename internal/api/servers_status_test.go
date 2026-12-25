package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"mangest/internal/ansible/ansibletest"
)

// recordedFor is a recording answering for a server named name instead of
// the recordings' own host.
func recordedFor(t *testing.T, recording, name string) ansibletest.Reply {
	t.Helper()
	r := ansibletest.Recorded(t, recording)
	r.Stdout = strings.ReplaceAll(r.Stdout, `"`+ansibletest.RecordedHost+`": {`, `"`+name+`": {`)
	return r
}

func serverNames(t *testing.T, r response) []string {
	t.Helper()
	var list struct {
		Servers []serverJSON `json:"servers"`
	}
	decodeStrict(t, r, http.StatusOK, &list)
	names := []string{}
	for _, s := range list.Servers {
		checkServerShape(t, nil, s)
		names = append(names, s.Name)
	}
	return names
}

// Acceptance, through the API: a server's status and reason, the list
// filters, and moving a server between environments with PATCH.
func TestServerStatusEnvironmentAndFilters(t *testing.T) {
	ts := newServersAPI(t, 0)
	var staging environmentJSON
	decodeStrict(t, call(t, ts, "POST", "/api/projects/1/environments", `{"name": "staging"}`), http.StatusCreated, &staging)
	two := decodeProject(t, call(t, ts, "POST", "/api/projects", `{"name": "Two"}`), http.StatusCreated)
	var twoEnvs struct {
		Environments []environmentJSON `json:"environments"`
	}
	decodeStrict(t, call(t, ts, "GET", fmt.Sprintf("/api/projects/%d/environments", two.ID), ""), http.StatusOK, &twoEnvs)
	if len(twoEnvs.Environments) != 1 {
		t.Fatalf("project two's environments %+v", twoEnvs)
	}
	otherEnv := twoEnvs.Environments[0].ID

	add := func(name, ping, extra string) serverJSON {
		t.Helper()
		ansibletest.FakeAnsible(t, recordedFor(t, ping, name), ansibletest.Reply{Exit: 99})
		body := fmt.Sprintf(`{"name": %q, "connection": "ssh", "address": "192.0.2.10", "ssh_user": "deploy",
			"ssh_key_path": "/home/me/.ssh/id_ed25519"%s}`, name, extra)
		return addSSHTested(t, ts, "/api/projects/1/servers", body)
	}
	web1 := add("web-1", "ping-ok", `, "groups": ["web"]`)
	web2 := add("web-2", "ping-refused", `, "groups": ["web"]`)
	db1 := add("db-1", "ping-ok", fmt.Sprintf(`, "groups": ["db"], "environment_id": %d`, staging.ID))
	for _, c := range []struct {
		s           serverJSON
		status, env string
	}{{web1, "ready", "default"}, {web2, "unreachable", "default"}, {db1, "ready", "staging"}} {
		if c.s.Status != c.status || c.s.Environment.Name != c.env || c.s.ProjectID != 1 {
			t.Errorf("%s: status %q, environment %+v, project %d", c.s.Name, c.s.Status, c.s.Environment, c.s.ProjectID)
		}
	}
	if !strings.Contains(web2.StatusReason, "could not connect") {
		t.Errorf("web-2 status_reason %q", web2.StatusReason)
	}

	for _, c := range []struct {
		query string
		want  []string
	}{
		{"", []string{"web-1", "web-2", "db-1"}},
		{"?status=ready&group=web", []string{"web-1"}},
		{"?status=unreachable", []string{"web-2"}},
		{"?group=db&status=unreachable", []string{}},
		{fmt.Sprintf("?environment_id=%d", staging.ID), []string{"db-1"}},
		{fmt.Sprintf("?environment_id=%d", otherEnv), []string{}},
		{"?origin=manual&in_inventory=true", []string{"web-1", "web-2", "db-1"}},
		{"?origin=inventory", []string{}},
		{"?in_inventory=false", []string{}},
	} {
		if got := serverNames(t, call(t, ts, "GET", "/api/projects/1/servers"+c.query, "")); !slices.Equal(got, c.want) {
			t.Errorf("GET servers%s: %q, want %q", c.query, got, c.want)
		}
	}
	if got := serverNames(t, call(t, ts, "GET", "/api/servers?status=ready&group=web", "")); !slices.Equal(got, []string{"web-1"}) {
		t.Errorf("slice-1 path: %q", got)
	}
	for _, c := range []struct{ query, field string }{
		{"?status=bogus", "status"},
		{"?status=", "status"},
		{"?status=passed", "status"},
		{"?group=", "group"},
		{"?environment_id=staging", "environment_id"},
		{"?environment_id=0", "environment_id"},
		{"?origin=hand", "origin"},
		{"?in_inventory=yes", "in_inventory"},
	} {
		e := wantError(t, call(t, ts, "GET", "/api/projects/1/servers"+c.query, ""), http.StatusUnprocessableEntity, "validation_error")
		if e.Error.Details["field"] != c.field {
			t.Errorf("%s: field %v, want %s", c.query, e.Error.Details["field"], c.field)
		}
	}

	// PATCH moves a server within its project only.
	web1Path := fmt.Sprintf("/api/projects/1/servers/%d", web1.ID)
	wantError(t, call(t, ts, "PATCH", web1Path, fmt.Sprintf(`{"environment_id": %d}`, otherEnv)),
		http.StatusNotFound, "environment_not_found")
	wantError(t, call(t, ts, "PATCH", web1Path, `{"environment_id": 999}`), http.StatusNotFound, "environment_not_found")
	moved := decodeServer(t, call(t, ts, "PATCH", web1Path, fmt.Sprintf(`{"environment_id": %d}`, staging.ID)), http.StatusOK)
	if moved.Environment.ID != staging.ID || moved.Environment.Name != "staging" || moved.Status != "ready" || moved.Test.TestedAt != web1.Test.TestedAt {
		t.Errorf("moved %+v", moved)
	}
	if got := decodeServer(t, call(t, ts, "GET", web1Path, ""), http.StatusOK); got.Environment.ID != staging.ID {
		t.Errorf("read back environment %+v", got.Environment)
	}
	if got := decodeServer(t, call(t, ts, "PATCH", web1Path, `{}`), http.StatusOK); got.Environment.ID != staging.ID {
		t.Errorf("empty PATCH: environment %+v", got.Environment)
	}
	for _, c := range []struct{ body, field string }{
		{`{"environment_id": null}`, "environment_id"},
		{`{"environment_id": "staging"}`, "environment_id"},
		{`{"environment_id": 0}`, "environment_id"},
		// docs/api-slice-4.md: name became editable; connection never is.
		{`{"connection": "local"}`, "connection"},
	} {
		e := wantError(t, call(t, ts, "PATCH", web1Path, c.body), http.StatusUnprocessableEntity, "validation_error")
		if e.Error.Details["field"] != c.field {
			t.Errorf("%s: field %v, want %s", c.body, e.Error.Details["field"], c.field)
		}
	}
	wantError(t, call(t, ts, "PATCH", fmt.Sprintf("/api/projects/%d/servers/%d", two.ID, web1.ID), fmt.Sprintf(`{"environment_id": %d}`, otherEnv)),
		http.StatusNotFound, "server_not_found")
	wantError(t, call(t, ts, "PATCH", "/api/projects/1/servers/999", `{"environment_id": 1}`), http.StatusNotFound, "server_not_found")

	// A new server in another project's environment is not found either, and
	// no test runs for it.
	fake := ansibletest.FakeAnsible(t, recordedFor(t, "ping-ok", "web-9"), ansibletest.Reply{Exit: 99})
	wantError(t, call(t, ts, "POST", "/api/projects/1/servers",
		fmt.Sprintf(`{"name": "web-9", "connection": "local", "environment_id": %d}`, otherEnv)), http.StatusNotFound, "environment_not_found")
	if calls := fake.Calls(t); len(calls) != 0 {
		t.Errorf("ansible ran for a refused server: %q", calls)
	}

	var events struct {
		Events []struct {
			Action  string         `json:"action"`
			Changes map[string]any `json:"changes"`
		} `json:"events"`
	}
	r := call(t, ts, "GET", "/api/projects/1/events", "")
	if r.status != http.StatusOK {
		t.Fatalf("events: %d %s", r.status, r.body)
	}
	if err := json.Unmarshal(r.body, &events); err != nil {
		t.Fatal(err)
	}
	updated := 0
	for _, e := range events.Events {
		if e.Action == "server.updated" {
			updated++
			if _, ok := e.Changes["environment_id"]; !ok {
				t.Errorf("server.updated without environment_id: %+v", e)
			}
		}
	}
	if updated != 1 {
		t.Errorf("%d server.updated events, want 1: %s", updated, r.body)
	}
}
