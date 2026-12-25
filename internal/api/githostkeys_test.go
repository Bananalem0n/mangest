package api

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mangest/internal/ansible/ansibletest"
)

// gitOverSSH points repository 1 of x at an ssh url no test can reach.
func (x *approvalAPI) gitOverSSH(t *testing.T, url string) {
	t.Helper()
	if _, err := x.db.DB().Exec(`UPDATE repositories SET url = ? WHERE id = 1`, url); err != nil {
		t.Fatal(err)
	}
}

// loggingSSH puts a stand-in ssh first on PATH that notes each call and
// fails; it returns its log.
func loggingSSH(t *testing.T) string {
	t.Helper()
	log := filepath.Join(t.TempDir(), "ssh.log")
	ansibletest.StandIn(t, "ssh", "#!/bin/sh\nprintf '%s\\n' \"$*\" >> "+ansibletest.Quote(log)+"\nexit 255\n")
	return log
}

// Scan and confirm of the repository's git host, through the API: who may
// call them, the bodies, the answers, the repository's new fields.
func TestGitHostKeyCalls(t *testing.T) {
	x := newApprovalAPI(t)
	b64ED, fpED := madeUpHostKey("ed25519")
	b64RSA, fpRSA := madeUpHostKey("rsa")
	_, fpOther := madeUpHostKey("other")
	standInKeyscan(t, "x ssh-ed25519 "+b64ED, "x ssh-rsa "+b64RSA)
	x.gitOverSSH(t, "ssh://git@Example.Invalid:2222/team/ops.git")
	base := "/api/projects/1/repositories/1"

	x.actAs(t, "owner")
	got := x.want(t, "GET", base, "", http.StatusOK)
	if got["ssh_host"] != "example.invalid" || got["ssh_port"] != float64(2222) || got["host_key_state"] != "none" ||
		got["host_key_type"] != "" || got["host_key_fingerprint"] != "" {
		t.Errorf("ssh repository %v", got)
	}

	calls := [][2]string{
		{base + "/host-key-probe", ""},
		{base + "/trust-host-key", fmt.Sprintf(`{"fingerprint": %q}`, fpED)},
		{"/api/projects/1/repositories/host-key-probe", `{"url": "git@other.invalid:a.git"}`},
		{"/api/projects/1/repositories/trust-host-key", fmt.Sprintf(`{"url": "git@other.invalid:a.git", "fingerprint": %q}`, fpED)},
	}
	for _, who := range []string{"operator", "viewer"} {
		x.actAs(t, who)
		for _, c := range calls {
			x.refused(t, "POST", c[0], c[1], http.StatusForbidden, "forbidden")
		}
	}

	x.actAs(t, "admin")
	probe := x.want(t, "POST", base+"/host-key-probe", "", http.StatusOK)
	want := fmt.Sprintf(`{"confirmed_fingerprint":"","host":"example.invalid","keys":[{"fingerprint":%q,"same_as_confirmed":false,"type":"ssh-ed25519"},{"fingerprint":%q,"same_as_confirmed":false,"type":"ssh-rsa"}],"port":2222,"repository_id":1,"seen_fingerprint":""}`, fpED, fpRSA)
	if jsonText(probe) != want {
		t.Errorf("probe %s\nwant  %s", jsonText(probe), want)
	}
	x.refused(t, "POST", base+"/host-key-probe", `{"url": "x"}`, http.StatusUnprocessableEntity, "validation_error")
	x.refused(t, "POST", "/api/projects/1/repositories/99/host-key-probe", "", http.StatusNotFound, "repository_not_found")
	x.refused(t, "POST", "/api/projects/1/repositories/99/trust-host-key", fmt.Sprintf(`{"fingerprint": %q}`, fpED), http.StatusNotFound, "repository_not_found")

	byURL := x.want(t, "POST", "/api/projects/1/repositories/host-key-probe", `{"url": "git@other.invalid:a.git"}`, http.StatusOK)
	if byURL["repository_id"] != nil || byURL["host"] != "other.invalid" || byURL["port"] != float64(22) {
		t.Errorf("probe by url %v", byURL)
	}
	for _, body := range []string{"", "{}", `{"url": ""}`, `{"url": "https://example.com/a.git"}`, `{"url": "/srv/a.git"}`} {
		e := x.refused(t, "POST", "/api/projects/1/repositories/host-key-probe", body, http.StatusUnprocessableEntity, "validation_error")
		if e["details"].(obj)["field"] != "url" {
			t.Errorf("probe body %q: details %v, want field url", body, e["details"])
		}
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

	res := x.want(t, "POST", base+"/trust-host-key", fmt.Sprintf(`{"expected_fingerprint": %q}`, fpRSA), http.StatusOK)
	wantRes := fmt.Sprintf(`{"fingerprint":%q,"fingerprints":[%q,%q],"host":"example.invalid","host_key_state":"confirmed","host_key_trusted":true,"key_type":"ssh-rsa","port":2222,"repository_id":1}`, fpRSA, fpED, fpRSA)
	if jsonText(res) != wantRes {
		t.Errorf("confirm %s\nwant    %s", jsonText(res), wantRes)
	}
	got = x.want(t, "GET", base, "", http.StatusOK)
	if got["host_key_state"] != "confirmed" || got["host_key_type"] != "ssh-rsa" || got["host_key_fingerprint"] != fpRSA {
		t.Errorf("confirmed repository %v", got)
	}
	if p := x.want(t, "POST", base+"/host-key-probe", "{}", http.StatusOK); p["confirmed_fingerprint"] != fpRSA {
		t.Errorf("probe of a confirmed git host %v", p)
	}
	b, err := os.ReadFile(filepath.Join(x.data, "projects", "1", "known_hosts.d", "git"))
	if err != nil || string(b) != "[example.invalid]:2222 ssh-rsa "+b64RSA+"\n" {
		t.Errorf("git file %q (%v)", b, err)
	}

	// Before a connect: by url.
	res = x.want(t, "POST", "/api/projects/1/repositories/trust-host-key",
		fmt.Sprintf(`{"url": "git@other.invalid:a.git", "fingerprint": %q}`, fpED), http.StatusOK)
	if res["repository_id"] != nil || res["host"] != "other.invalid" || res["fingerprint"] != fpED {
		t.Errorf("confirm by url %v", res)
	}
	x.refused(t, "POST", "/api/projects/1/repositories/trust-host-key", fmt.Sprintf(`{"fingerprint": %q}`, fpED), http.StatusUnprocessableEntity, "validation_error")
	if n := x.count(t, `SELECT count(*) FROM audit_events WHERE action = 'project.git_host_key_trusted'`); n != 2 {
		t.Errorf("%d project.git_host_key_trusted events, want 2", n)
	}
}

// A connect, a sync, and each way a run syncs refuse a git host whose key
// is not confirmed, before git starts.
func TestUnconfirmedGitHostIsRefused(t *testing.T) {
	x := newApprovalAPI(t)
	log := loggingSSH(t)
	lab := x.lab(t)
	labLocal := id(x.want(t, "POST", "/api/projects/1/servers", fmt.Sprintf(`{"name": "lab-local", "connection": "local", "environment_id": %d}`, lab), http.StatusCreated)["id"])
	x.gitOverSSH(t, "ssh://git@example.invalid:2222/team/ops.git")
	noRuns := func(t *testing.T) {
		t.Helper()
		if n := x.count(t, `SELECT count(*) FROM runs`); n != 0 {
			t.Fatalf("%d runs recorded, want none", n)
		}
	}
	wantGitUntrusted := func(t *testing.T, e obj, repo string) {
		t.Helper()
		d, _ := e["details"].(obj)
		wantRepo := `null`
		if repo != "" {
			wantRepo = fmt.Sprintf(`{"id":1,"name":%q}`, repo)
		}
		if d == nil || jsonText(d["servers"]) != `[]` || jsonText(d["repository"]) != wantRepo {
			t.Errorf("details %v, want servers [] and repository %s", e["details"], wantRepo)
		}
		if gh, _ := d["git_host"].(obj); gh == nil || gh["host"] != "example.invalid" {
			t.Errorf("git_host %v", d["git_host"])
		}
		if msg, _ := e["message"].(string); !strings.Contains(msg, "example.invalid") || !strings.Contains(msg, "not confirmed") {
			t.Errorf("message %q", msg)
		}
	}

	t.Run("sync", func(t *testing.T) {
		x.actAs(t, "operator")
		e := x.refused(t, "POST", "/api/projects/1/repositories/1/sync", "", http.StatusConflict, "host_key_untrusted")
		wantGitUntrusted(t, e, "pack")
		if got := x.want(t, "GET", "/api/projects/1/repositories/1", "", http.StatusOK); got["sync_status"] != "sync_failed" || got["sync_error"] != e["message"] {
			t.Errorf("repository after a refused sync %v", got)
		}
	})
	t.Run("connect", func(t *testing.T) {
		x.actAs(t, "admin")
		e := x.refused(t, "POST", "/api/projects/1/repositories", `{"name": "other", "url": "git@example.invalid:team/other.git"}`, http.StatusConflict, "host_key_untrusted")
		wantGitUntrusted(t, e, "")
		if n := x.count(t, `SELECT count(*) FROM repositories`); n != 1 {
			t.Errorf("%d repositories, want the refused one not recorded", n)
		}
	})
	t.Run("custom run", func(t *testing.T) {
		x.actAs(t, "admin")
		e := x.refused(t, "POST", "/api/projects/1/runs",
			fmt.Sprintf(`{"repository_id": 1, "playbook": "playbooks/show-values.yml", "server_ids": [%d], "arguments": {"message": "x"}}`, labLocal),
			http.StatusConflict, "host_key_untrusted")
		wantGitUntrusted(t, e, "pack")
		noRuns(t)
	})
	t.Run("task run", func(t *testing.T) {
		x.actAs(t, "admin")
		e := x.refused(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/runs", x.task),
			fmt.Sprintf(`{"values": {"message": "x"}, "server_ids": [%d]}`, labLocal), http.StatusConflict, "host_key_untrusted")
		wantGitUntrusted(t, e, "pack")
		noRuns(t)
	})
	t.Run("schedule", func(t *testing.T) {
		x.actAs(t, "admin")
		sch := x.want(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/schedules", x.task),
			fmt.Sprintf(`{"name": "Hourly", "cron_expr": "@hourly", "server_ids": [%d], "values": {"message": "x"}}`, labLocal), http.StatusCreated)
		x.actAs(t, "owner")
		x.due(t, id(sch["id"]))
		noRuns(t)
		got := x.schedule(t, id(sch["id"]))
		if msg, _ := got["last_error"].(string); !strings.Contains(msg, "git host example.invalid") {
			t.Errorf("last_error %q, want the git host refusal", got["last_error"])
		}
		if got["enabled"] != true {
			t.Errorf("schedule %v, want it still on", got)
		}
	})
	t.Run("approval launch", func(t *testing.T) {
		x.actAs(t, "requester")
		e := x.refused(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/runs", x.task),
			fmt.Sprintf(`{"values": {"message": "x"}, "server_ids": [%d], "confirm_protected": true}`, x.server), http.StatusConflict, "approval_required")
		appID := id(e["details"].(obj)["approval_id"])
		x.actAs(t, "protected")
		e = x.refused(t, "POST", fmt.Sprintf("/api/projects/1/approvals/%d/approve", appID), `{}`, http.StatusConflict, "host_key_untrusted")
		wantGitUntrusted(t, e, "pack")
		noRuns(t)
		if a := x.approval(t, appID); a["status"] != "pending" {
			t.Errorf("approval %v, want it still pending", a)
		}
	})
	if b, _ := os.ReadFile(log); len(b) != 0 {
		t.Errorf("ssh ran for an unconfirmed git host:\n%s", b)
	}
}
