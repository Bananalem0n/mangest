package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type errorResponse struct {
	Error struct {
		Code    string          `json:"code"`
		Message string          `json:"message"`
		Details json.RawMessage `json:"details"`
	} `json:"error"`
}

func newTestServer(t *testing.T) (*Server, *httptest.Server, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	s := New(Config{Version: "9.9.9-test", Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	return s, ts, &logs
}

func do(t *testing.T, method, url, body string, header http.Header) (*http.Response, []byte) {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, r)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	if h := header.Get("Host"); h != "" {
		req.Host = h
	}
	resp, err := http.DefaultClient.Do(req)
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

// checkError asserts the contract's error body: the code, a plain message,
// and details as an object.
func checkError(t *testing.T, resp *http.Response, body []byte, status int, code string) errorResponse {
	t.Helper()
	if resp.StatusCode != status {
		t.Errorf("status %d, want %d (body %s)", resp.StatusCode, status, body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type %q, want application/json", ct)
	}
	var e errorResponse
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&e); err != nil {
		t.Fatalf("body is not the error body: %v: %s", err, body)
	}
	if e.Error.Code != code {
		t.Errorf("code %q, want %q", e.Error.Code, code)
	}
	if strings.TrimSpace(e.Error.Message) == "" {
		t.Error("message is empty")
	}
	if len(e.Error.Details) == 0 || e.Error.Details[0] != '{' {
		t.Errorf("details %s, want an object", e.Error.Details)
	}
	return e
}

func detailsField(t *testing.T, e errorResponse) string {
	t.Helper()
	var d struct {
		Field string `json:"field"`
	}
	if err := json.Unmarshal(e.Error.Details, &d); err != nil {
		t.Fatalf("details: %v", err)
	}
	return d.Field
}

func TestUnknownRouteAnswers404WithErrorBody(t *testing.T) {
	_, ts, _ := newTestServer(t)
	for _, path := range []string{"/", "/nope", "/api", "/api/nope", "/api/health/extra"} {
		t.Run(path, func(t *testing.T) {
			resp, body := do(t, "GET", ts.URL+path, "", nil)
			e := checkError(t, resp, body, http.StatusNotFound, "not_found")
			if string(e.Error.Details) != "{}" {
				t.Errorf("details %s, want {}", e.Error.Details)
			}
		})
	}
}

func TestWrongMethodAnswers405WithErrorBody(t *testing.T) {
	_, ts, _ := newTestServer(t)
	for _, method := range []string{"POST", "PUT", "DELETE", "PATCH"} {
		t.Run(method, func(t *testing.T) {
			resp, body := do(t, method, ts.URL+"/api/health", "", nil)
			checkError(t, resp, body, http.StatusMethodNotAllowed, "method_not_allowed")
			if allow := resp.Header.Get("Allow"); !strings.Contains(allow, "GET") {
				t.Errorf("Allow %q, want it to list GET", allow)
			}
		})
	}
}

type health struct {
	Status                 string  `json:"status"`
	Version                string  `json:"version"`
	GitVersion             *string `json:"git_version"`
	AnsibleVersion         *string `json:"ansible_version"`
	AnsiblePlaybookPresent bool    `json:"ansible_playbook_present"`
	StuckRuns              []int64 `json:"stuck_runs"`
	RunnerIsolation        struct {
		Mode      string `json:"mode"`
		Backend   string `json:"backend"`
		Available bool   `json:"available"`
		Isolated  bool   `json:"isolated"`
		Reason    string `json:"reason"`
	} `json:"runner_isolation"`
}

func getHealth(t *testing.T, url string) (health, map[string]json.RawMessage) {
	t.Helper()
	resp, body := do(t, "GET", url+"/api/health", "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type %q", ct)
	}
	var h health
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&h); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatal(err)
	}
	// Never null: an empty list when no run is stuck.
	if h.StuckRuns == nil {
		t.Errorf("stuck_runs in %s: want a list", body)
	}
	return h, raw
}

// installedVersion reads a tool's version the way a person would, from the
// first line of its --version output, so the test does not reuse the
// server's parser.
func installedVersion(t *testing.T, tool string) *string {
	t.Helper()
	if _, err := exec.LookPath(tool); err != nil {
		return nil
	}
	out, err := exec.Command(tool, "--version").Output()
	if err != nil {
		t.Fatalf("%s --version: %v", tool, err)
	}
	first := strings.SplitN(string(out), "\n", 2)[0]
	var v string
	switch tool {
	case "git": // git version 2.54.0 (Apple Git-157)
		v = strings.Fields(first)[2]
	case "ansible": // ansible [core 2.21.4]
		v = strings.TrimSuffix(strings.Fields(first)[2], "]")
	}
	return &v
}

func TestHealthReportsVersionsOnPath(t *testing.T) {
	_, ts, _ := newTestServer(t)
	h, _ := getHealth(t, ts.URL)

	wantGit := installedVersion(t, "git")
	wantAnsible := installedVersion(t, "ansible")
	_, playbookErr := exec.LookPath("ansible-playbook")
	if wantGit == nil || wantAnsible == nil || playbookErr != nil {
		t.Skip("git or Ansible is not installed here; the stand-in tests cover parsing")
	}
	if h.GitVersion == nil || *h.GitVersion != *wantGit {
		t.Errorf("git_version %v, want %s", deref(h.GitVersion), *wantGit)
	}
	if h.AnsibleVersion == nil || *h.AnsibleVersion != *wantAnsible {
		t.Errorf("ansible_version %v, want %s", deref(h.AnsibleVersion), *wantAnsible)
	}
	if h.Status != "ok" {
		t.Errorf("status %q, want ok", h.Status)
	}
	if h.Version != "9.9.9-test" {
		t.Errorf("version %q, want the configured one", h.Version)
	}
}

func deref(p *string) string {
	if p == nil {
		return "null"
	}
	return *p
}

func TestHealthDegradedWithEmptyPath(t *testing.T) {
	t.Setenv("PATH", "")
	_, ts, _ := newTestServer(t)
	h, raw := getHealth(t, ts.URL)

	if h.Status != "degraded" {
		t.Errorf("status %q, want degraded", h.Status)
	}
	for _, field := range []string{"git_version", "ansible_version"} {
		if string(raw[field]) != "null" {
			t.Errorf("%s is %s, want null", field, raw[field])
		}
	}
}

// standIns writes small programs that print what the real tools print, into
// a folder that becomes the whole PATH.
func standIns(t *testing.T, tools ...string) string {
	t.Helper()
	dir := t.TempDir()
	scripts := map[string]string{
		"git":              "#!/bin/sh\necho 'git version 3.1.4'\n",
		"ansible":          "#!/bin/sh\nprintf 'ansible [core 7.0.1]\\n  config file = None\\n'\n",
		"ansible-playbook": "#!/bin/sh\necho 'ansible-playbook [core 7.0.1]'\n",
	}
	for _, tool := range tools {
		if err := os.WriteFile(filepath.Join(dir, tool), []byte(scripts[tool]), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestHealthWithStandIns(t *testing.T) {
	cases := []struct {
		name        string
		tools       []string
		status      string
		git         string
		ansible     string
		gitNull     bool
		ansibleNull bool
	}{
		{name: "all", tools: []string{"git", "ansible", "ansible-playbook"}, status: "ok", git: "3.1.4", ansible: "7.0.1"},
		{name: "only git", tools: []string{"git"}, status: "degraded", git: "3.1.4", ansibleNull: true},
		// ansible is on PATH, so its version is reported, but runs need
		// ansible-playbook as well.
		{name: "no ansible-playbook", tools: []string{"git", "ansible"}, status: "degraded", git: "3.1.4", ansible: "7.0.1"},
		{name: "no ansible", tools: []string{"git", "ansible-playbook"}, status: "degraded", git: "3.1.4", ansibleNull: true},
		{name: "no git", tools: []string{"ansible", "ansible-playbook"}, status: "degraded", gitNull: true, ansible: "7.0.1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("PATH", standIns(t, c.tools...))
			_, ts, _ := newTestServer(t)
			h, _ := getHealth(t, ts.URL)
			if h.Status != c.status {
				t.Errorf("status %q, want %q", h.Status, c.status)
			}
			if c.gitNull != (h.GitVersion == nil) || (!c.gitNull && *h.GitVersion != c.git) {
				t.Errorf("git_version %s", deref(h.GitVersion))
			}
			if c.ansibleNull != (h.AnsibleVersion == nil) || (!c.ansibleNull && *h.AnsibleVersion != c.ansible) {
				t.Errorf("ansible_version %s", deref(h.AnsibleVersion))
			}
		})
	}
}

func TestParseVersions(t *testing.T) {
	git := map[string]string{
		"git version 2.54.0 (Apple Git-157)\n": "2.54.0",
		"git version 2.43.0\n":                 "2.43.0",
		"git version 2.45.1.windows.1\n":       "2.45.1.windows.1",
		"something else\n":                     "",
	}
	for in, want := range git {
		if got := parseGitVersion(in); got != want {
			t.Errorf("parseGitVersion(%q) = %q, want %q", in, got, want)
		}
	}
	ansible := map[string]string{
		"ansible [core 2.21.4]\n  config file = None\n": "2.21.4",
		"ansible 2.9.27\n  config file = None\n":        "2.9.27",
		"python 3.12\n":                                 "",
	}
	for in, want := range ansible {
		if got := parseAnsibleVersion(in); got != want {
			t.Errorf("parseAnsibleVersion(%q) = %q, want %q", in, got, want)
		}
	}
}

// echoBody is a route that exists only in these tests, to exercise request
// decoding the way the later calls use it.
type echoBody struct {
	Name  string   `json:"name"`
	Count int      `json:"count"`
	Tags  []string `json:"tags"`
	Inner *struct {
		Flag bool `json:"flag"`
	} `json:"inner"`
}

func withEcho(t *testing.T) *httptest.Server {
	t.Helper()
	s, ts, _ := newTestServer(t)
	s.handle("POST /api/test/echo", func(w http.ResponseWriter, r *http.Request) error {
		var b echoBody
		if err := decodeJSON(w, r, &b); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, b)
		return nil
	})
	return ts
}

func TestDecodeAcceptsKnownFields(t *testing.T) {
	ts := withEcho(t)
	resp, body := do(t, "POST", ts.URL+"/api/test/echo", `{"name": "a", "count": 2, "tags": ["x"], "inner": {"flag": true}}`+"\n", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
}

func TestDecodeRefusesInvalidJSON(t *testing.T) {
	ts := withEcho(t)
	cases := map[string]string{
		"empty":         "",
		"cut off":       `{"name": "a"`,
		"not json":      `name=a`,
		"two values":    `{} {}`,
		"trailing text": `{"name": "a"} x`,
		"not an object": `["a"]`,
		"a string":      `"a"`,
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			resp, body := do(t, "POST", ts.URL+"/api/test/echo", in, nil)
			checkError(t, resp, body, http.StatusBadRequest, "invalid_json")
		})
	}
}

func TestDecodeRefusesUnknownAndMistypedFields(t *testing.T) {
	ts := withEcho(t)
	cases := []struct{ in, field string }{
		{`{"name": "a", "writable": false}`, "writable"},
		// encoding/json names only the unknown key, not its parent.
		{`{"inner": {"flag": true, "other": 1}}`, "other"},
		{`{"count": "two"}`, "count"},
		{`{"name": 5}`, "name"},
		{`{"tags": "x"}`, "tags"},
		{`{"tags": [1]}`, "tags"},
		{`{"inner": {"flag": "yes"}}`, "inner.flag"},
	}
	for _, c := range cases {
		t.Run(c.in, func(t *testing.T) {
			resp, body := do(t, "POST", ts.URL+"/api/test/echo", c.in, nil)
			e := checkError(t, resp, body, http.StatusUnprocessableEntity, "validation_error")
			if got := detailsField(t, e); got != c.field {
				t.Errorf("details.field %q, want %q", got, c.field)
			}
		})
	}
}

func TestPanicAnswersInternalErrorWithoutInternals(t *testing.T) {
	s, ts, logs := newTestServer(t)
	s.handle("GET /api/test/panic", func(w http.ResponseWriter, r *http.Request) error {
		panic("secret-internal-detail")
	})
	resp, body := do(t, "GET", ts.URL+"/api/test/panic", "", nil)
	checkError(t, resp, body, http.StatusInternalServerError, "internal_error")
	if strings.Contains(string(body), "secret-internal-detail") {
		t.Errorf("the response leaks the panic: %s", body)
	}
	if !strings.Contains(logs.String(), "secret-internal-detail") {
		t.Errorf("the log does not record the panic: %s", logs.String())
	}
}

func TestHandlerErrorAnswersInternalErrorWithoutInternals(t *testing.T) {
	s, ts, logs := newTestServer(t)
	s.handle("GET /api/test/fail", func(w http.ResponseWriter, r *http.Request) error {
		return errors.New("disk I/O error at /secret/path")
	})
	resp, body := do(t, "GET", ts.URL+"/api/test/fail", "", nil)
	checkError(t, resp, body, http.StatusInternalServerError, "internal_error")
	if strings.Contains(string(body), "/secret/path") {
		t.Errorf("the response leaks the error: %s", body)
	}
	if !strings.Contains(logs.String(), "/secret/path") {
		t.Errorf("the log does not record the error: %s", logs.String())
	}
}

// A web page on another site must not reach the API through the person's
// browser, by DNS rebinding (Host) or by a cross-site request (Origin).
func TestRequestsFromOtherHostsOrOriginsAreRefused(t *testing.T) {
	_, ts, _ := newTestServer(t)
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(ts.URL, "http://"))

	refused := []http.Header{
		{"Host": {"evil.example"}},
		{"Host": {"evil.example:" + port}},
		{"Host": {"192.0.2.1:" + port}},
		{"Origin": {"http://evil.example"}},
		{"Origin": {"null"}},
		{"Origin": {"http://127.0.0.1.evil.example:" + port}},
	}
	for _, h := range refused {
		resp, body := do(t, "GET", ts.URL+"/api/health", "", h)
		checkError(t, resp, body, http.StatusNotFound, "not_found")
	}

	allowed := []http.Header{
		{"Host": {"localhost:" + port}},
		{"Host": {"[::1]:" + port}},
		{"Host": {"127.0.0.1"}},
		{"Origin": {"http://127.0.0.1:" + port}},
		{"Origin": {"http://localhost:3000"}},
	}
	for _, h := range allowed {
		resp, body := do(t, "GET", ts.URL+"/api/health", "", h)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%v: status %d: %s", h, resp.StatusCode, body)
		}
	}
}

func TestIsLoopbackHost(t *testing.T) {
	yes := []string{"127.0.0.1", "127.1.2.3", "::1", "localhost", "LocalHost", "::ffff:127.0.0.1"}
	no := []string{"", "0.0.0.0", "::", "192.0.2.1", "10.0.0.1", "example.com", "localhost.", "localhost.evil.example", "127.0.0.1.evil.example"}
	for _, h := range yes {
		if !isLoopbackHost(h) {
			t.Errorf("isLoopbackHost(%q) = false", h)
		}
	}
	for _, h := range no {
		if isLoopbackHost(h) {
			t.Errorf("isLoopbackHost(%q) = true", h)
		}
	}
}

func TestServeStopsWhenContextEnds(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	go func() { done <- Serve(ctx, ln, New(Config{Version: "x", Logger: logger}), logger) }()

	if _, raw := getHealth(t, "http://"+ln.Addr().String()); raw == nil {
		t.Fatal("no health body")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Serve returned %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Serve did not return after the context ended")
	}
	if c, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second); err == nil {
		c.Close()
		t.Error("the listener is still open")
	}
}
