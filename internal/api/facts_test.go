package api

import (
	"bytes"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"mangest/internal/ansible/ansibletest"
)

const apiFactsSecret = "s3cr3t-api-facts-env-55d1"

// setupAnswerFor is the JSON callback's answer to a setup call on host,
// holding the secret in the environment and in a mount's options.
func setupAnswerFor(host string) string {
	return fmt.Sprintf(`{"plays": [{"tasks": [{"hosts": {%q: {"changed": false, "ansible_facts": {
		"ansible_distribution": "Ubuntu", "ansible_distribution_version": "22.04", "ansible_os_family": "Debian",
		"ansible_processor_vcpus": 4, "ansible_memtotal_mb": 7951,
		"ansible_mounts": [{"mount": "/", "options": "rw,token=%s", "size_total": 100, "size_available": 15}],
		"ansible_env": {"API_TOKEN": %q}}}}}]}]}`, host, apiFactsSecret, apiFactsSecret)
}

var factsKeys = []string{"architecture", "collected_at", "cpus", "family", "kernel", "memory_mb", "package_manager",
	"python_version", "root_disk", "system", "system_version", "time_zone", "up_since", "utc_offset", "virtualization"}

// POST …/servers/{id}/facts: who may call it, and what it answers.
func TestFactsCall(t *testing.T) {
	x := newApprovalAPI(t)
	local := fmt.Sprintf("/api/projects/1/servers/%d", x.server)

	x.actAs(t, "viewer")
	if got := x.want(t, "GET", local, "", http.StatusOK); got["facts"] != nil || !hasKey(got, "facts") {
		t.Errorf("a server never read has facts %v", got["facts"])
	}
	e := x.refused(t, "POST", local+"/facts", "", http.StatusForbidden, "forbidden")
	if d, _ := e["details"].(obj); d["needs"] != "operator" {
		t.Errorf("details %v, want needs operator", e["details"])
	}
	// The local server is in a protected environment.
	x.actAs(t, "operator")
	x.refused(t, "POST", local+"/facts", "", http.StatusForbidden, "environment_forbidden")
	x.actAs(t, "protected")
	x.refused(t, "POST", "/api/projects/1/servers/999/facts", "", http.StatusNotFound, "server_not_found")
	x.refused(t, "POST", local+"/facts", `{"x": 1}`, http.StatusUnprocessableEntity, "validation_error")

	// This machine, through real Ansible.
	got := x.want(t, "POST", local+"/facts", "{}", http.StatusOK)
	facts, _ := got["facts"].(obj)
	if facts == nil || facts["system"] == "" || facts["collected_at"] == nil {
		t.Fatalf("facts of this machine %v", got["facts"])
	}
	keys := make([]string, 0, len(facts))
	for k := range facts {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if !slices.Equal(keys, factsKeys) {
		t.Errorf("facts keys %v, want %v", keys, factsKeys)
	}
	if again := x.want(t, "GET", local, "", http.StatusOK); jsonText(again["facts"]) != jsonText(facts) {
		t.Errorf("stored facts %v, answered %v", again["facts"], facts)
	}

	// A running run makes the server busy.
	res, err := x.db.DB().Exec(`INSERT INTO runs (project_id, repository_id, playbook, arguments_json, dry_run,
		tags_json, skip_tags_json, timeout_seconds, status, reason, message, notes_json, commit_hash,
		used_last_commit, ansible_version, started_by, started_at, finished_at, exit_code)
		VALUES (1, 1, 'playbooks/ping.yml', '{}', 0, '[]', '[]', 1800, 'running', NULL, '', '[]', 'abc', 0, '2.21.0',
		'admin', '2026-12-06T00:00:00Z', NULL, NULL)`)
	if err != nil {
		t.Fatal(err)
	}
	run, _ := res.LastInsertId()
	if _, err := x.db.DB().Exec(`INSERT INTO run_servers (run_id, position, server_id, server_name) VALUES (?, 0, ?, 'this-machine')`, run, x.server); err != nil {
		t.Fatal(err)
	}
	e = x.refused(t, "POST", local+"/facts", "", http.StatusConflict, "server_busy")
	if d, _ := e["details"].(obj); jsonText(d["servers"]) != fmt.Sprintf(`[{"id":%d,"name":"this-machine","run_id":%d}]`, x.server, run) {
		t.Errorf("busy details %v", e["details"])
	}
	if e["message"] != fmt.Sprintf("this-machine is in run %d, so mangest did not read its facts now. Try again when the run has finished.", run) {
		t.Errorf("busy message %q", e["message"])
	}
	if _, err := x.db.DB().Exec(`UPDATE runs SET status = 'failed', finished_at = '2026-12-06T00:01:00Z' WHERE id = ?`, run); err != nil {
		t.Fatal(err)
	}

	// An ssh server whose host key is not confirmed.
	b64, fp := madeUpHostKey("facts")
	standInKeyscan(t, "x ssh-ed25519 "+b64)
	x.actAs(t, "owner")
	ssh := x.sshServer(t, "web-1", "192.0.2.10", 22, 0)
	x.actAs(t, "protected")
	e = x.refused(t, "POST", fmt.Sprintf("/api/projects/1/servers/%d/facts", ssh), "", http.StatusConflict, "host_key_untrusted")
	wantUntrusted(t, e, ssh, "web-1")
	if !strings.Contains(e["message"].(string), "did not read its facts") {
		t.Errorf("untrusted message %q", e["message"])
	}

	// Confirmed, then read with a setup that sends a secret, then with one
	// that cannot reach the server.
	x.actAs(t, "owner")
	x.confirm(t, ssh, fp)
	x.actAs(t, "protected")
	ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), ansibletest.Reply{Stdout: setupAnswerFor("web-1")})
	r := call(t, x.ts, "POST", fmt.Sprintf("/api/projects/1/servers/%d/facts", ssh), "")
	if r.status != http.StatusOK || bytes.Contains(r.body, []byte(apiFactsSecret)) || bytes.Contains(r.body, []byte("API_TOKEN")) {
		t.Fatalf("facts with a secret in the environment: %d %s", r.status, r.body)
	}
	if !bytes.Contains(r.body, []byte(`"root_disk":{"size_bytes":100,"used_bytes":85,"used_percent":85}`)) {
		t.Errorf("root disk in %s", r.body)
	}
	for _, path := range []string{"/api/projects/1/servers", fmt.Sprintf("/api/projects/1/servers/%d", ssh), "/api/projects/1/events"} {
		if r := call(t, x.ts, "GET", path, ""); bytes.Contains(r.body, []byte(apiFactsSecret)) {
			t.Errorf("GET %s holds the secret: %s", path, r.body)
		}
	}
	err = filepath.WalkDir(x.data, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err == nil && bytes.Contains(b, []byte(apiFactsSecret)) {
			t.Errorf("the secret is in %s", path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), ansibletest.Recorded(t, "ping-refused"))
	e = x.refused(t, "POST", fmt.Sprintf("/api/projects/1/servers/%d/facts", ssh), "", http.StatusBadGateway, "facts_failed")
	if msg, _ := e["message"].(string); !strings.HasPrefix(msg, "mangest could not connect to 192.0.2.10 on port 22.") {
		t.Errorf("failed message %q", msg)
	}
	if got := x.want(t, "GET", fmt.Sprintf("/api/projects/1/servers/%d", ssh), "", http.StatusOK); got["facts"].(obj)["system"] != "Ubuntu" {
		t.Errorf("a failed read changed the facts: %v", got["facts"])
	}

	// An address change loses them.
	x.actAs(t, "owner")
	moved := x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/servers/%d", ssh), `{"address": "192.0.2.11"}`, http.StatusOK)
	if moved["facts"] != nil {
		t.Errorf("after an address change %v", moved["facts"])
	}
}

func hasKey(o obj, k string) bool {
	_, ok := o[k]
	return ok
}
