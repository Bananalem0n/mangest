package api

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

// noRedirects sends one request and does not follow a redirect.
func noRedirects(t *testing.T, method, url, body string) (*http.Response, []byte) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, rd)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, b
}

// Acceptance: a path with an empty segment is not_found as JSON, not
// a redirect to the path without it. Dot segments are the same.
func TestPathThatIsNotCleanIsNotFound(t *testing.T) {
	_, ts, _ := newTestServer(t)
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api//health"},
		{"GET", "//api/health"},
		{"GET", "/api/health//"},
		{"GET", "/api/./health"},
		{"GET", "/api/nope/../health"},
		{"POST", "/api//servers"},
		{"GET", "/api/servers//1"},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			resp, body := noRedirects(t, tc.method, ts.URL+tc.path, "")
			checkError(t, resp, body, http.StatusNotFound, "not_found")
			if loc := resp.Header.Get("Location"); loc != "" {
				t.Errorf("Location %q, want none", loc)
			}
		})
	}
	resp, body := noRedirects(t, "GET", ts.URL+"/api/health", "")
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET /api/health: %d %s", resp.StatusCode, body)
	}
}

// padded is body with spaces after it, n bytes in all.
func padded(body string, n int) string {
	return body + strings.Repeat(" ", n-len(body))
}

// Acceptance: a body of 1 MiB and 1 byte is 413 body_too_large,
// whether or not it is valid JSON. A body of 1 MiB is read.
func TestBodyOver1MiBIsTooLarge(t *testing.T) {
	ts := withEcho(t)
	const limit = 1 << 20
	name := func(n int) string {
		return `{"name": "` + strings.Repeat("a", n-len(`{"name": ""}`)) + `"}`
	}
	if resp, body := do(t, "POST", ts.URL+"/api/test/echo", name(limit), nil); resp.StatusCode != http.StatusOK {
		t.Errorf("a body of 1 MiB: %d %.200s", resp.StatusCode, body)
	}
	for what, in := range map[string]string{
		"valid JSON":         name(limit + 1),
		"valid JSON, padded": padded(`{"name": "a"}`, limit+1),
		"not JSON":           strings.Repeat("x", limit+1),
		"much larger":        name(4 * limit),
	} {
		t.Run(what, func(t *testing.T) {
			resp, body := do(t, "POST", ts.URL+"/api/test/echo", in, nil)
			e := checkError(t, resp, body, http.StatusRequestEntityTooLarge, "body_too_large")
			if string(e.Error.Details) != "{}" {
				t.Errorf("details %s, want {}", e.Error.Details)
			}
		})
	}
}

// Acceptance: POST /api/servers/{id}/test with an unknown field is a
// validation_error; with {} and with no body it tests the server. Sync and
// cancel, the other calls that take no body, are the same, and a body
// over 1 MiB is too large for them too.
func TestCallsThatTakeNoBody(t *testing.T) {
	a := newRunsAPI(t)
	refusals := []struct {
		body, status, code, field string
	}{
		{`{"unknown": true}`, "422", "validation_error", "unknown"},
		{`{"b": 1, "a": 2}`, "422", "validation_error", "a"},
		{`null`, "422", "validation_error", ""},
		{`[]`, "422", "validation_error", ""},
		{`"text"`, "422", "validation_error", ""},
		{`{`, "422", "validation_error", ""},
		{`{} {}`, "422", "validation_error", ""},
		{`{"a": 1} x`, "422", "validation_error", ""},
		{padded("{}", 1<<20+1), "413", "body_too_large", ""},
	}
	refused := func(t *testing.T, path string) {
		t.Helper()
		for _, r := range refusals {
			got := call(t, a.ts, "POST", path, r.body)
			e := wantError(t, got, map[string]int{"400": 400, "413": 413, "422": 422}[r.status], r.code)
			if r.code == "validation_error" && e.Error.Details["field"] != r.field {
				t.Errorf("POST %s %.20q: details %v, want field %q", path, r.body, e.Error.Details, r.field)
			}
		}
	}

	refused(t, "/api/servers/1/test")
	for _, body := range []string{"", "{}", " {}\n", "\n", padded("{}", 1<<20)} {
		r := call(t, a.ts, "POST", "/api/servers/1/test", body)
		if s := decodeServer(t, r, http.StatusOK); s.Test.Status != "passed" {
			t.Errorf("test with body %.20q: %+v", body, s.Test)
		}
	}
	wantError(t, call(t, a.ts, "POST", "/api/servers/99/test", "{}"), http.StatusNotFound, "server_not_found")

	refused(t, "/api/repositories/1/sync")
	for _, body := range []string{"", "{}"} {
		decodeRepo(t, call(t, a.ts, "POST", "/api/repositories/1/sync", body), http.StatusOK)
	}

	run := started(t, a.start(t, a.waitBody("[1]")))
	path := fmt.Sprintf("/api/runs/%d/cancel", run.ID)
	refused(t, path)
	if got := decodeRun(t, call(t, a.ts, "GET", fmt.Sprintf("/api/runs/%d", run.ID), "").body); got.Status != "running" {
		t.Fatalf("a refused cancel stopped the run: %+v", got)
	}
	if r := call(t, a.ts, "POST", path, "{}"); r.status != http.StatusAccepted {
		t.Fatalf("cancel with {}: %d %s", r.status, r.body)
	}
	if ended := a.wait(t, run.ID); ended.Status != "cancelled" {
		t.Errorf("run ended %s, want cancelled", ended.Status)
	}
	wantError(t, call(t, a.ts, "POST", path, ""), http.StatusConflict, "run_not_running")
}

// Acceptance: a number in arguments that does not fit a 64-bit float
// is a validation_error on arguments, before anything else is checked;
// 1e308 is accepted and passed on.
func TestStartRefusesANumberTooLargeForAFloat(t *testing.T) {
	a := newRunsAPI(t)
	for _, args := range []string{`{"n": 1e400}`, `{"n": -1E400}`, `{"l": [1, {"m": 2e308}]}`, `{"n": ` + strings.Repeat("9", 400) + `}`} {
		// playbooks/none.yml is not in the scan: the arguments are checked
		// first.
		r := a.start(t, `{"repository_id": 1, "playbook": "playbooks/none.yml", "server_ids": [1], "arguments": `+args+`}`)
		if e := wantError(t, r, http.StatusUnprocessableEntity, "validation_error"); e.Error.Details["field"] != "arguments" {
			t.Errorf("arguments %s: details %v, want field arguments", args, e.Error.Details)
		}
	}
	run := started(t, a.start(t, `{"repository_id": 1, "playbook": "playbooks/ping.yml", "server_ids": [1], "arguments": {"n": 1e308, "m": -1.7976931348623157e308}}`))
	if string(run.Arguments) != `{"n":1e308,"m":-1.7976931348623157e308}` {
		t.Errorf("arguments %s, want the numbers as sent", run.Arguments)
	}
	if ended := a.wait(t, run.ID); ended.Status != "succeeded" {
		t.Errorf("run with 1e308 ended %s: %s", ended.Status, ended.Message)
	}
}

// Acceptance: show_diff is stored and returned; false when left out.
func TestShowDiffCall(t *testing.T) {
	a := newRunsAPI(t)
	run := started(t, a.start(t, `{"repository_id": 1, "playbook": "playbooks/ping.yml", "server_ids": [1], "dry_run": true, "show_diff": true}`))
	if !run.ShowDiff || !run.DryRun {
		t.Errorf("started %+v, want show_diff and dry_run true", run)
	}
	if ended := a.wait(t, run.ID); !ended.ShowDiff || ended.Status != "succeeded" {
		t.Errorf("ended %+v, want show_diff true", ended)
	}
	plain := started(t, a.start(t, `{"repository_id": 1, "playbook": "playbooks/ping.yml", "server_ids": [1], "dry_run": true}`))
	if plain.ShowDiff {
		t.Errorf("started %+v, want show_diff false when left out", plain)
	}
	a.wait(t, plain.ID)
	r := call(t, a.ts, "GET", "/api/runs", "")
	if r.status != http.StatusOK || !strings.Contains(string(r.body), `"show_diff":true`) || !strings.Contains(string(r.body), `"show_diff":false`) {
		t.Errorf("list: %d %s", r.status, r.body)
	}
	for _, v := range []string{"null", `"yes"`, "1"} {
		r := a.start(t, `{"repository_id": 1, "playbook": "playbooks/ping.yml", "server_ids": [1], "show_diff": `+v+`}`)
		if e := wantError(t, r, http.StatusUnprocessableEntity, "validation_error"); e.Error.Details["field"] != "show_diff" {
			t.Errorf("show_diff %s: details %v", v, e.Error.Details)
		}
	}
}

// S3, Small corrections: a body over 1 MiB is body_too_large on every
// call, one that reads no body included, and the call changes nothing.
func TestBodyOver1MiBIsTooLargeOnEveryCall(t *testing.T) {
	a := newRunsAPI(t)
	tooLarge := padded("{}", 1<<20+1)
	for _, c := range []struct{ method, path string }{
		{"DELETE", "/api/servers/1"},
		{"DELETE", "/api/repositories/1"},
		{"GET", "/api/health"},
		{"GET", "/api/servers/1"},
		{"GET", "/api/repositories/1/scan"},
		{"GET", "/api/runs"},
		{"GET", "/api/runs/1/artifacts/report.txt"},
	} {
		r := call(t, a.ts, c.method, c.path, tooLarge)
		if r.status != http.StatusRequestEntityTooLarge || !strings.Contains(string(r.body), `"body_too_large"`) {
			t.Errorf("%s %s with a body over 1 MiB: %d %.200s", c.method, c.path, r.status, r.body)
		}
	}
	if s := decodeServer(t, call(t, a.ts, "GET", "/api/servers/1", ""), http.StatusOK); s.ID != 1 {
		t.Errorf("server %+v, want server 1 still there", s)
	}
	if repo := decodeRepo(t, call(t, a.ts, "GET", "/api/repositories/1", ""), http.StatusOK); repo.ID != 1 {
		t.Errorf("repository %+v, want repository 1 still there", repo)
	}
	// A body of 1 MiB is read, and the call goes on as without one.
	if r := call(t, a.ts, "DELETE", "/api/servers/1", padded("{}", 1<<20)); r.status != http.StatusNoContent {
		t.Errorf("DELETE /api/servers/1 with a body of 1 MiB: %d %s", r.status, r.body)
	}
	wantError(t, call(t, a.ts, "GET", "/api/servers/1", ""), http.StatusNotFound, "server_not_found")
}
