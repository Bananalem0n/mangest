package api

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"mangest/internal/ansible/ansibletest"
)

// Ruling D14 (docs/api-slice-7.md, "A changed key").

// changeKey confirms key "old" for server, then makes the stand-in send
// key "new" and scans, so the server is changed. It returns both
// fingerprints.
func (a *taskAPI) changeKey(t *testing.T, change func(lines ...string), server int64, seed string) (oldFP, newFP string) {
	t.Helper()
	oldB64, oldFP := madeUpHostKey(seed + " old")
	newB64, newFP := madeUpHostKey(seed + " new")
	change("x ssh-ed25519 " + oldB64)
	a.confirm(t, server, oldFP)
	change("x ssh-ed25519 " + newB64)
	a.want(t, "POST", fmt.Sprintf("/api/projects/1/servers/%d/host-key-probe", server), "", http.StatusOK)
	return oldFP, newFP
}

func wantChanged(t *testing.T, e obj, server int64, name string) {
	t.Helper()
	wantUntrusted(t, e, server, name)
	if msg, _ := e["message"].(string); !strings.Contains(msg, "changed") {
		t.Errorf("message %q, want it to say the key changed", msg)
	}
}

func TestChangedHostKeyFields(t *testing.T) {
	x := newApprovalAPI(t)
	change := standInKeyscan(t)
	x.actAs(t, "admin")
	srv := x.sshServer(t, "web-1", "192.0.2.10", 22, 0)
	base := fmt.Sprintf("/api/projects/1/servers/%d", srv)

	got := x.want(t, "GET", base, "", http.StatusOK)
	for _, f := range []string{"host_key_confirmed_at", "host_key_changed_at"} {
		if v, ok := got[f]; !ok || v != nil {
			t.Errorf("new server %s = %v, want null", f, v)
		}
	}
	for _, f := range []string{"host_key_confirmed_by", "host_key_changed_fingerprint", "host_key_changed_type"} {
		if v, ok := got[f]; !ok || v != "" {
			t.Errorf("new server %s = %v, want \"\"", f, v)
		}
	}

	oldB64, oldFP := madeUpHostKey("fields old")
	change("x ssh-ed25519 " + oldB64)
	x.confirm(t, srv, oldFP)
	got = x.want(t, "GET", base, "", http.StatusOK)
	if got["host_key_confirmed_by"] != "admin" || got["host_key_confirmed_at"] == nil {
		t.Errorf("confirmed server %v", got)
	}

	newB64, newFP := madeUpHostKey("fields new")
	change("x ssh-ed25519 "+oldB64, "x ssh-rsa "+newB64)
	probe := x.want(t, "POST", base+"/host-key-probe", "", http.StatusOK)
	want := fmt.Sprintf(`[{"fingerprint":%q,"same_as_confirmed":true,"type":"ssh-ed25519"},{"fingerprint":%q,"same_as_confirmed":false,"type":"ssh-rsa"}]`, oldFP, newFP)
	if jsonText(probe["keys"]) != want {
		t.Errorf("probe keys %s\nwant       %s", jsonText(probe["keys"]), want)
	}

	change("x ssh-ed25519 " + newB64)
	probe = x.want(t, "POST", base+"/host-key-probe", "", http.StatusOK)
	if probe["confirmed_fingerprint"] != oldFP {
		t.Errorf("probe of a changed server %v", probe)
	}
	got = x.want(t, "GET", base, "", http.StatusOK)
	if got["host_key_state"] != "changed" || got["host_key_trusted"] != false || got["host_key_fingerprint"] != oldFP ||
		got["host_key_changed_fingerprint"] != newFP || got["host_key_changed_type"] != "ssh-ed25519" || got["host_key_changed_at"] == nil ||
		got["host_key_confirmed_by"] != "admin" {
		t.Errorf("changed server %v", got)
	}

	// Keep the old key: no scan needed, the server stays changed.
	change()
	res := x.want(t, "POST", base+"/trust-host-key", fmt.Sprintf(`{"fingerprint": %q}`, oldFP), http.StatusOK)
	wantRes := fmt.Sprintf(`{"fingerprint":%q,"fingerprints":[],"host":"192.0.2.10","host_key_state":"changed","host_key_trusted":false,"key_type":"ssh-ed25519","port":22,"server_id":%d}`, oldFP, srv)
	if jsonText(res) != wantRes {
		t.Errorf("keep %s\nwant %s", jsonText(res), wantRes)
	}
	if got := x.want(t, "GET", base, "", http.StatusOK); got["host_key_state"] != "changed" {
		t.Errorf("after a keep %v", got)
	}

	// Accept the new key.
	change("x ssh-ed25519 " + newB64)
	res = x.confirm(t, srv, newFP)
	if res["host_key_state"] != "confirmed" {
		t.Errorf("accept %v", res)
	}
	got = x.want(t, "GET", base, "", http.StatusOK)
	if got["host_key_state"] != "confirmed" || got["host_key_fingerprint"] != newFP || got["host_key_changed_fingerprint"] != "" {
		t.Errorf("after accepting %v", got)
	}
}

// Each way a run or a test starts refuses a server whose key changed,
// before anything starts and before a run is recorded.
func TestChangedHostKeyIsRefusedEverywhere(t *testing.T) {
	x := newApprovalAPI(t)
	change := standInKeyscan(t)
	lab := x.lab(t)
	x.actAs(t, "admin")
	labSrv := x.sshServer(t, "lab-1", "192.0.2.20", 22, lab)
	guarded := x.sshServer(t, "guarded-1", "192.0.2.21", 22, 0)
	unconfirmed := x.sshServer(t, "lab-2", "192.0.2.22", 22, lab)
	x.changeKey(t, change, labSrv, "lab")
	x.actAs(t, "requester")
	e := x.refused(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/runs", x.task),
		fmt.Sprintf(`{"values": {"message": "x"}, "server_ids": [%d], "confirm_protected": true}`, guarded), http.StatusConflict, "approval_required")
	appID := id(e["details"].(obj)["approval_id"])
	x.actAs(t, "admin")
	x.changeKey(t, change, guarded, "guarded")
	noRuns := func(t *testing.T) {
		t.Helper()
		if n := x.count(t, `SELECT count(*) FROM runs`); n != 0 {
			t.Fatalf("%d runs recorded, want none", n)
		}
	}

	t.Run("task run", func(t *testing.T) {
		x.actAs(t, "admin")
		e := x.refused(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/runs", x.task),
			fmt.Sprintf(`{"values": {"message": "x"}, "server_ids": [%d, %d]}`, unconfirmed, labSrv), http.StatusConflict, "host_key_changed")
		// Changed wins over not confirmed, and names only the changed one.
		wantChanged(t, e, labSrv, "lab-1")
		noRuns(t)
	})
	t.Run("custom run", func(t *testing.T) {
		x.actAs(t, "admin")
		e := x.refused(t, "POST", "/api/projects/1/runs",
			fmt.Sprintf(`{"repository_id": 1, "playbook": "playbooks/show-values.yml", "server_ids": [%d], "arguments": {"message": "x"}}`, labSrv),
			http.StatusConflict, "host_key_changed")
		wantChanged(t, e, labSrv, "lab-1")
		noRuns(t)
	})
	t.Run("schedule", func(t *testing.T) {
		x.actAs(t, "admin")
		sch := x.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", x.task),
			fmt.Sprintf(`{"name": "Hourly", "cron_expr": "@hourly", "server_ids": [%d], "values": {"message": "x"}}`, labSrv), http.StatusCreated)
		x.actAs(t, "owner")
		x.due(t, id(sch["id"]))
		noRuns(t)
		got := x.schedule(t, id(sch["id"]))
		if msg, _ := got["last_error"].(string); !strings.Contains(msg, "lab-1") || !strings.Contains(msg, "changed") || !strings.Contains(msg, "Servers page") {
			t.Errorf("last_error %q, want the changed-key refusal", got["last_error"])
		}
		if got["enabled"] != true {
			t.Errorf("schedule %v, want it still on", got)
		}
	})
	t.Run("approval launch", func(t *testing.T) {
		x.actAs(t, "protected")
		e := x.refused(t, "POST", fmt.Sprintf("/api/projects/1/approvals/%d/approve", appID), `{}`, http.StatusConflict, "host_key_changed")
		wantChanged(t, e, guarded, "guarded-1")
		noRuns(t)
		if a := x.approval(t, appID); a["status"] != "pending" {
			t.Errorf("approval %v, want it still pending", a)
		}
	})
	t.Run("connection test", func(t *testing.T) {
		x.actAs(t, "admin")
		e := x.refused(t, "POST", fmt.Sprintf("/api/projects/1/servers/%d/test", labSrv), "", http.StatusConflict, "host_key_changed")
		wantChanged(t, e, labSrv, "lab-1")
		if msg, _ := e["message"].(string); !strings.Contains(msg, "test") {
			t.Errorf("message %q, want it to speak of the test", msg)
		}
	})
}

// A run in which ssh refused a server over its host key makes mangest scan
// that server once; another unreachable server is not scanned.
func TestRunRefusedOverAHostKeyScansThatServer(t *testing.T) {
	x := newApprovalAPI(t)
	change := standInKeyscan(t)
	lab := x.lab(t)
	x.actAs(t, "admin")
	web1 := x.sshServer(t, "web-1", "192.0.2.40", 22, lab)
	web2 := x.sshServer(t, "web-2", "192.0.2.41", 22, lab)
	b1, fp1 := madeUpHostKey("run web-1")
	b2, fp2 := madeUpHostKey("run web-2")
	change("x ssh-ed25519 " + b1)
	x.confirm(t, web1, fp1)
	change("x ssh-ed25519 " + b2)
	x.confirm(t, web2, fp2)
	newB64, newFP := madeUpHostKey("run new")
	change("x ssh-ed25519 " + newB64)

	ansibletest.StandIn(t, "ansible-playbook", "#!/bin/sh\n[ \"$1\" = --version ] && exit 0\ncat <<'EOF'\n"+
		"PLAY [all] *********************************************************************\n\n"+
		"TASK [Gathering Facts] *********************************************************\n"+
		`fatal: [web-1]: UNREACHABLE! => {"changed": false, "msg": "Failed to connect to the host via ssh: @@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@\r\n@    WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED!     @\r\nHost key verification failed.", "unreachable": true}`+"\n"+
		`fatal: [web-2]: UNREACHABLE! => {"changed": false, "msg": "Failed to connect to the host via ssh: ssh: connect to host 192.0.2.41 port 22: Connection refused", "unreachable": true}`+"\n\n"+
		"PLAY RECAP *********************************************************************\n"+
		"web-1                      : ok=0    changed=0    unreachable=1    failed=0    skipped=0    rescued=0    ignored=0\n"+
		"web-2                      : ok=0    changed=0    unreachable=1    failed=0    skipped=0    rescued=0    ignored=0\n"+
		"EOF\nexit 4\n")
	x.want(t, "POST", "/api/projects/1/runs",
		fmt.Sprintf(`{"repository_id": 1, "playbook": "playbooks/show-values.yml", "server_ids": [%d, %d], "arguments": {"message": "x"}}`, web1, web2),
		http.StatusAccepted)
	x.waitAll(t)

	got := x.want(t, "GET", fmt.Sprintf("/api/projects/1/servers/%d", web1), "", http.StatusOK)
	if got["host_key_state"] != "changed" || got["host_key_changed_fingerprint"] != newFP {
		t.Errorf("web-1 after the run %v", got)
	}
	if got := x.want(t, "GET", fmt.Sprintf("/api/projects/1/servers/%d", web2), "", http.StatusOK); got["host_key_state"] != "confirmed" {
		t.Errorf("web-2 after the run %v", got)
	}
	if n := x.count(t, `SELECT count(*) FROM audit_events WHERE action = 'server.host_key_changed' AND changes_json LIKE '%"run"%' AND actor_name = 'admin'`); n != 1 {
		t.Errorf("%d server.host_key_changed events by admin from the run, want 1", n)
	}
}

// A git host whose key changed is refused with host_key_changed, for a
// sync and for a run's own sync.
func TestChangedGitHostIsRefused(t *testing.T) {
	x := newApprovalAPI(t)
	log := loggingSSH(t)
	change := standInKeyscan(t)
	lab := x.lab(t)
	labLocal := id(x.want(t, "POST", "/api/projects/1/servers", fmt.Sprintf(`{"name": "lab-local", "connection": "local", "environment_id": %d}`, lab), http.StatusCreated)["id"])
	const url = "ssh://git@example.invalid:2222/team/ops.git"
	x.gitOverSSH(t, url)
	oldB64, oldFP := madeUpHostKey("git old")
	newB64, _ := madeUpHostKey("git new")
	change("x ssh-ed25519 " + oldB64)
	x.actAs(t, "admin")
	x.want(t, "POST", "/api/projects/1/repositories/1/trust-host-key", fmt.Sprintf(`{"fingerprint": %q}`, oldFP), http.StatusOK)
	change("x ssh-ed25519 " + newB64)
	x.want(t, "POST", "/api/projects/1/repositories/1/host-key-probe", "", http.StatusOK)
	if got := x.want(t, "GET", "/api/projects/1/repositories/1", "", http.StatusOK); got["host_key_state"] != "changed" || got["host_key_changed_at"] == nil {
		t.Fatalf("repository %v", got)
	}

	e := x.refused(t, "POST", "/api/projects/1/repositories/1/sync", "", http.StatusConflict, "host_key_changed")
	if msg, _ := e["message"].(string); !strings.Contains(msg, "changed") || !strings.Contains(msg, "repository's settings") {
		t.Errorf("message %q", msg)
	}
	if d, _ := e["details"].(obj); d == nil || jsonText(d["servers"]) != `[]` || jsonText(d["repository"]) != `{"id":1,"name":"pack"}` {
		t.Errorf("details %v", e["details"])
	}
	x.refused(t, "POST", "/api/projects/1/runs",
		fmt.Sprintf(`{"repository_id": 1, "playbook": "playbooks/show-values.yml", "server_ids": [%d], "arguments": {"message": "x"}}`, labLocal),
		http.StatusConflict, "host_key_changed")
	if n := x.count(t, `SELECT count(*) FROM runs`); n != 0 {
		t.Errorf("%d runs recorded", n)
	}
	if b, _ := os.ReadFile(log); len(b) != 0 {
		t.Errorf("ssh ran: %s", b)
	}
}
