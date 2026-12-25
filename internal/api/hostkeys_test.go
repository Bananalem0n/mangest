package api

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"net/http/httptest"

	"mangest/internal/ansible/ansibletest"
)

// madeUpHostKey is the base64 of a made-up host key and its fingerprint.
func madeUpHostKey(seed string) (b64, fp string) {
	blob := []byte("made-up host key " + seed)
	sum := sha256.Sum256(blob)
	return base64.StdEncoding.EncodeToString(blob), "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

// standInKeyscan puts a stand-in ssh-keyscan first on PATH that prints
// lines for whatever host it is asked; change rewrites them.
func standInKeyscan(t *testing.T, lines ...string) (change func(lines ...string)) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "out")
	change = func(lines ...string) {
		if err := os.WriteFile(out, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	change(lines...)
	ansibletest.StandIn(t, "ssh-keyscan", "#!/bin/sh\ncat "+ansibletest.Quote(out)+"\n")
	return change
}

// sshServer adds an ssh server to project 1, in environment env (0 for
// the first), and returns its id.
func (a *taskAPI) sshServer(t *testing.T, name, address string, port int, env int64) int64 {
	t.Helper()
	extra := ""
	if env != 0 {
		extra = fmt.Sprintf(`, "environment_id": %d`, env)
	}
	srv := a.want(t, "POST", "/api/projects/1/servers", fmt.Sprintf(`{"name": %q, "connection": "ssh", "address": %q,
		"ssh_port": %d, "ssh_user": "deploy", "ssh_key_path": "/k"%s}`, name, address, port, extra), http.StatusCreated)
	return id(srv["id"])
}

func (a *taskAPI) confirm(t *testing.T, server int64, fp string) obj {
	t.Helper()
	return a.want(t, "POST", fmt.Sprintf("/api/projects/1/servers/%d/trust-host-key", server), fmt.Sprintf(`{"fingerprint": %q}`, fp), http.StatusOK)
}

// lab adds an environment that needs no approval and returns its id.
func (x *approvalAPI) lab(t *testing.T) int64 {
	t.Helper()
	x.actAs(t, "owner")
	return id(x.want(t, "POST", "/api/projects/1/environments", `{"name": "lab"}`, http.StatusCreated)["id"])
}

func wantUntrusted(t *testing.T, e obj, server int64, name string) {
	t.Helper()
	details, _ := e["details"].(obj)
	if details == nil || jsonText(details["servers"]) != fmt.Sprintf(`[{"id":%d,"name":%q}]`, server, name) {
		t.Errorf("details %v, want servers [{id %d, name %s}]", e["details"], server, name)
	}
	if msg, _ := e["message"].(string); !strings.Contains(msg, name) || !strings.Contains(msg, "Servers page") {
		t.Errorf("message %q, want it to name %s and the Servers page", msg, name)
	}
}

// Scan and confirm, through the API: who may call them, the body, the
// answers, and the server object's new fields.
func TestHostKeyCalls(t *testing.T) {
	x := newApprovalAPI(t)
	b64ED, fpED := madeUpHostKey("ed25519")
	b64RSA, fpRSA := madeUpHostKey("rsa")
	_, fpOther := madeUpHostKey("other")
	standInKeyscan(t, "x ssh-ed25519 "+b64ED, "x ssh-rsa "+b64RSA, "x ssh-rsa "+b64RSA)
	x.actAs(t, "owner")
	srv := x.sshServer(t, "web-1", "192.0.2.10", 2222, 0)
	base := fmt.Sprintf("/api/projects/1/servers/%d", srv)

	got := x.want(t, "GET", base, "", http.StatusOK)
	if got["host_key_state"] != "none" || got["host_key_type"] != "" || got["host_key_trusted"] != false || got["status"] != "not_tested" {
		t.Errorf("new ssh server %v", got)
	}

	for _, who := range []string{"operator", "viewer"} {
		x.actAs(t, who)
		x.refused(t, "POST", base+"/host-key-probe", "", http.StatusForbidden, "forbidden")
		x.refused(t, "POST", base+"/trust-host-key", fmt.Sprintf(`{"fingerprint": %q}`, fpED), http.StatusForbidden, "forbidden")
	}

	x.actAs(t, "admin")
	probe := x.want(t, "POST", base+"/host-key-probe", "", http.StatusOK)
	want := fmt.Sprintf(`{"confirmed_fingerprint":"","host":"192.0.2.10","keys":[{"fingerprint":%q,"same_as_confirmed":false,"type":"ssh-ed25519"},{"fingerprint":%q,"same_as_confirmed":false,"type":"ssh-rsa"}],"port":2222,"seen_fingerprint":"","server_id":%d}`, fpED, fpRSA, srv)
	if jsonText(probe) != want {
		t.Errorf("probe %s\nwant  %s", jsonText(probe), want)
	}

	for _, body := range []string{"", "{}", `{"fingerprint": ""}`, `{"fingerprint": "abc"}`,
		fmt.Sprintf(`{"fingerprint": %q, "expected_fingerprint": %q}`, fpED, fpRSA)} {
		e := x.refused(t, "POST", base+"/trust-host-key", body, http.StatusUnprocessableEntity, "validation_error")
		if e["details"].(obj)["field"] != "fingerprint" {
			t.Errorf("body %q: details %v, want field fingerprint", body, e["details"])
		}
	}
	e := x.refused(t, "POST", base+"/trust-host-key", fmt.Sprintf(`{"fingerprint": %q}`, fpOther), http.StatusConflict, "host_key_mismatch")
	if d := e["details"].(obj); d["expected"] != fpOther || jsonText(d["actual"]) != fmt.Sprintf(`[%q,%q]`, fpED, fpRSA) {
		t.Errorf("mismatch details %v", d)
	}
	if got := x.want(t, "GET", base, "", http.StatusOK); got["host_key_state"] != "none" {
		t.Errorf("after a refused confirm %v", got)
	}

	// expected_fingerprint is the old name of the same field.
	res := x.want(t, "POST", base+"/trust-host-key", fmt.Sprintf(`{"expected_fingerprint": %q}`, fpRSA), http.StatusOK)
	wantRes := fmt.Sprintf(`{"fingerprint":%q,"fingerprints":[%q,%q],"host":"192.0.2.10","host_key_state":"confirmed","host_key_trusted":true,"key_type":"ssh-rsa","port":2222,"server_id":%d}`, fpRSA, fpED, fpRSA, srv)
	if jsonText(res) != wantRes {
		t.Errorf("confirm %s\nwant    %s", jsonText(res), wantRes)
	}
	got = x.want(t, "GET", base, "", http.StatusOK)
	if got["host_key_state"] != "confirmed" || got["host_key_type"] != "ssh-rsa" || got["host_key_fingerprint"] != fpRSA || got["host_key_trusted"] != true {
		t.Errorf("confirmed server %v", got)
	}
	if p := x.want(t, "POST", base+"/host-key-probe", "{}", http.StatusOK); p["confirmed_fingerprint"] != fpRSA {
		t.Errorf("probe of a confirmed server %v", p)
	}

	// A different key named again is the same call.
	x.confirm(t, srv, fpED)
	if got := x.want(t, "GET", base, "", http.StatusOK); got["host_key_fingerprint"] != fpED {
		t.Errorf("confirmed again %v", got)
	}

	// A local server has no key.
	x.refused(t, "POST", fmt.Sprintf("/api/projects/1/servers/%d/host-key-probe", x.server), "", http.StatusUnprocessableEntity, "validation_error")

	// A change of port by hand loses it.
	x.want(t, "PATCH", base, `{"ssh_port": 22}`, http.StatusOK)
	if got := x.want(t, "GET", base, "", http.StatusOK); got["host_key_state"] != "none" {
		t.Errorf("after a port change %v", got)
	}
}

// Each way a run or a test starts refuses a server whose key is not
// confirmed, before anything starts and before a run is recorded.
func TestUnconfirmedHostKeyIsRefusedEverywhere(t *testing.T) {
	x := newApprovalAPI(t)
	lab := x.lab(t)
	labSrv := x.sshServer(t, "lab-1", "192.0.2.20", 22, lab)
	guarded := x.sshServer(t, "guarded-1", "192.0.2.21", 22, 0)
	noRuns := func(t *testing.T) {
		t.Helper()
		if n := x.count(t, `SELECT count(*) FROM runs`); n != 0 {
			t.Fatalf("%d runs recorded, want none", n)
		}
	}

	t.Run("task run", func(t *testing.T) {
		x.actAs(t, "admin")
		e := x.refused(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/runs", x.task),
			fmt.Sprintf(`{"values": {"message": "x"}, "server_ids": [%d]}`, labSrv), http.StatusConflict, "host_key_untrusted")
		wantUntrusted(t, e, labSrv, "lab-1")
		noRuns(t)
	})
	t.Run("custom run", func(t *testing.T) {
		x.actAs(t, "admin")
		e := x.refused(t, "POST", "/api/projects/1/runs",
			fmt.Sprintf(`{"repository_id": 1, "playbook": "playbooks/show-values.yml", "server_ids": [%d], "arguments": {"message": "x"}}`, labSrv),
			http.StatusConflict, "host_key_untrusted")
		wantUntrusted(t, e, labSrv, "lab-1")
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
		if msg, _ := got["last_error"].(string); !strings.Contains(msg, "lab-1") || !strings.Contains(msg, "Servers page") {
			t.Errorf("last_error %q, want the host key refusal", got["last_error"])
		}
		if got["enabled"] != true {
			t.Errorf("schedule %v, want it still on for the next start", got)
		}
	})
	t.Run("approval launch", func(t *testing.T) {
		x.actAs(t, "requester")
		e := x.refused(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/runs", x.task),
			fmt.Sprintf(`{"values": {"message": "x"}, "server_ids": [%d], "confirm_protected": true}`, guarded), http.StatusConflict, "approval_required")
		appID := id(e["details"].(obj)["approval_id"])
		x.actAs(t, "protected")
		e = x.refused(t, "POST", fmt.Sprintf("/api/projects/1/approvals/%d/approve", appID), `{}`, http.StatusConflict, "host_key_untrusted")
		wantUntrusted(t, e, guarded, "guarded-1")
		noRuns(t)
		if a := x.approval(t, appID); a["status"] != "pending" {
			t.Errorf("approval %v, want it still pending", a)
		}
	})
	t.Run("connection test", func(t *testing.T) {
		x.actAs(t, "admin")
		e := x.refused(t, "POST", fmt.Sprintf("/api/projects/1/servers/%d/test", labSrv), "", http.StatusConflict, "host_key_untrusted")
		wantUntrusted(t, e, labSrv, "lab-1")
		if msg, _ := e["message"].(string); !strings.Contains(msg, "test") {
			t.Errorf("message %q, want it to speak of the test", msg)
		}
	})
}

// A run's ssh reads a known-hosts file of its own, in the run's folder,
// holding the lines of its servers and nothing else.
func TestRunReadsItsOwnKnownHosts(t *testing.T) {
	x := newApprovalAPI(t)
	lab := x.lab(t)
	change := standInKeyscan(t)
	ids := map[string]int64{}
	keys := map[string]string{}
	for i, name := range []string{"web-1", "web-2", "web-3"} {
		ids[name] = x.sshServer(t, name, fmt.Sprintf("192.0.2.%d", 30+i), 22, lab)
		b64, fp := madeUpHostKey(name)
		keys[name] = b64
		change("x ssh-ed25519 " + b64)
		x.confirm(t, ids[name], fp)
	}
	seen := t.TempDir()
	ansibletest.StandIn(t, "ansible-playbook", "#!/bin/sh\n[ \"$1\" = --version ] && exit 0\n"+
		"printf '%s\\n' \"$ANSIBLE_SSH_ARGS\" > "+ansibletest.Quote(filepath.Join(seen, "ssh-args"))+"\n"+
		"cp ../known_hosts "+ansibletest.Quote(filepath.Join(seen, "known_hosts"))+"\nexit 0\n")
	x.actAs(t, "admin")
	run := x.want(t, "POST", "/api/projects/1/runs",
		fmt.Sprintf(`{"repository_id": 1, "playbook": "playbooks/show-values.yml", "server_ids": [%d, %d], "arguments": {"message": "x"}}`, ids["web-1"], ids["web-3"]),
		http.StatusAccepted)
	x.waitAll(t)
	got, err := os.ReadFile(filepath.Join(seen, "known_hosts"))
	if err != nil {
		t.Fatalf("the stand-in found no known_hosts beside the run's copy: %v", err)
	}
	want := "192.0.2.30 ssh-ed25519 " + keys["web-1"] + "\n192.0.2.32 ssh-ed25519 " + keys["web-3"] + "\n"
	if string(got) != want {
		t.Errorf("run's known_hosts %q, want %q", got, want)
	}
	args, err := os.ReadFile(filepath.Join(seen, "ssh-args"))
	if err != nil {
		t.Fatal(err)
	}
	runFile := filepath.Join(x.data, "runs", strconv.FormatInt(id(run["id"]), 10), "known_hosts")
	if !strings.Contains(string(args), `UserKnownHostsFile="`+runFile+`"`) {
		t.Errorf("ssh options %q, want the run's own file %s", args, runFile)
	}
}

// addSSHTested adds a server with POST to path and, as a person does next,
// confirms a made-up host key for it and tests it. It answers the server
// as the test left it.
func addSSHTested(t *testing.T, ts *httptest.Server, path, body string) serverJSON {
	t.Helper()
	created := decodeServer(t, call(t, ts, "POST", path, body), http.StatusCreated)
	b64, fp := madeUpHostKey("for tests")
	standInKeyscan(t, "x ssh-ed25519 "+b64)
	one := path + "/" + strconv.FormatInt(created.ID, 10)
	if r := call(t, ts, "POST", one+"/trust-host-key", fmt.Sprintf(`{"fingerprint": %q}`, fp)); r.status != http.StatusOK {
		t.Fatalf("confirm the key of %s: %d %s", created.Name, r.status, r.body)
	}
	return decodeServer(t, call(t, ts, "POST", one+"/test", ""), http.StatusOK)
}
