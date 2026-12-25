package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"mangest/internal/ansible/ansibletest"
	"mangest/internal/repos/repotest"
	"mangest/internal/servers"
	"mangest/internal/store"
)

// TestMain keeps every test here off SSH (see ansibletest.Main) and keeps
// git off the user's settings and credentials (see repotest.IsolateGit).
func TestMain(m *testing.M) {
	if err := repotest.IsolateGit(); err != nil {
		panic(err)
	}
	os.Exit(ansibletest.Main(m))
}

func newServersAPI(t *testing.T, testTimeout time.Duration) *httptest.Server {
	t.Helper()
	return newServersAPIIn(t, t.TempDir(), testTimeout)
}

// newServersAPIIn wires the servers calls the way the program does, with
// dir as the data folder.
func newServersAPIIn(t *testing.T, dir string, testTimeout time.Duration) *httptest.Server {
	t.Helper()
	st, err := store.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	svc, err := servers.New(st.DB(), servers.Config{
		KnownHostsFile: filepath.Join(dir, "known_hosts"),
		TestTimeout:    testTimeout,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(New(withPeople(st.DB(), Config{Version: "x", Servers: svc})))
	t.Cleanup(ts.Close)
	return ts
}

type response struct {
	status int
	header http.Header
	body   []byte
}

func call(t *testing.T, ts *httptest.Server, method, path, body string) response {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, ts.URL+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response{status: resp.StatusCode, header: resp.Header, body: b}
}

// serverJSON is the contract's server object, decoded strictly so a
// missing or extra field shows.
type serverJSON struct {
	ID         int64    `json:"id"`
	Name       string   `json:"name"`
	Connection string   `json:"connection"`
	Address    string   `json:"address"`
	SSHUser    string   `json:"ssh_user"`
	SSHPort    int      `json:"ssh_port"`
	SSHKeyPath string   `json:"ssh_key_path"`
	Groups     []string `json:"groups"`
	UsesSudo   bool     `json:"uses_sudo"`
	CreatedAt  string   `json:"created_at"`
	Test       struct {
		Status   string `json:"status"`
		TestedAt string `json:"tested_at"`
		Checks   []struct {
			Name    string `json:"name"`
			Status  string `json:"status"`
			Message string `json:"message"`
			Detail  string `json:"detail"`
		} `json:"checks"`
	} `json:"test"`
	ProjectID   int64 `json:"project_id"`
	Environment struct {
		ID        int64  `json:"id"`
		Name      string `json:"name"`
		Protected bool   `json:"protected"`
	} `json:"environment"`
	Origin             string  `json:"origin"`
	InventorySourceID  *int64  `json:"inventory_source_id"`
	InInventory        bool    `json:"in_inventory"`
	LeftInventoryAt    *string `json:"left_inventory_at"`
	Status             string  `json:"status"`
	StatusReason       string  `json:"status_reason"`
	SSHCredentialID    *int64  `json:"ssh_credential_id"`
	BecomeCredentialID *int64  `json:"become_credential_id"`
	HostKeyTrusted     bool    `json:"host_key_trusted"`
	HostKeyFingerprint string  `json:"host_key_fingerprint"`
	HostKeyType        string  `json:"host_key_type"`
	HostKeyState       string  `json:"host_key_state"`
	// Ruling D14 (docs/api-slice-7.md, "A changed key").
	HostKeyConfirmedAt        *string `json:"host_key_confirmed_at"`
	HostKeyConfirmedBy        string  `json:"host_key_confirmed_by"`
	HostKeyChangedFingerprint string  `json:"host_key_changed_fingerprint"`
	HostKeyChangedType        string  `json:"host_key_changed_type"`
	HostKeyChangedAt          *string `json:"host_key_changed_at"`
	// docs/api-slice-8.md, "Server facts".
	Facts json.RawMessage `json:"facts"`
}

var rfc3339UTC = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$`)

func decodeServer(t *testing.T, r response, status int) serverJSON {
	t.Helper()
	if r.status != status {
		t.Fatalf("status %d, want %d: %s", r.status, status, r.body)
	}
	if ct := r.header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type %q", ct)
	}
	var s serverJSON
	dec := json.NewDecoder(strings.NewReader(string(r.body)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		t.Fatalf("decode %s: %v", r.body, err)
	}
	checkServerShape(t, r.body, s)
	return s
}

// checkServerShape checks what the contract fixes for every server object.
func checkServerShape(t *testing.T, raw []byte, s serverJSON) {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err == nil {
		for _, f := range []string{"id", "name", "connection", "address", "ssh_user", "ssh_port", "ssh_key_path", "groups", "uses_sudo", "created_at", "test",
			"project_id", "environment", "origin", "inventory_source_id", "in_inventory", "left_inventory_at", "status", "status_reason",
			"host_key_trusted", "host_key_fingerprint", "host_key_type", "host_key_state", "facts"} {
			if _, ok := fields[f]; !ok {
				t.Errorf("server object lacks %s: %s", f, raw)
			}
		}
		if string(fields["groups"]) == "null" {
			t.Error("groups is null, want []")
		}
	}
	// Every server here is added by hand, and its test has finished.
	if s.Origin != "manual" || s.InventorySourceID != nil || !s.InInventory || s.LeftInventoryAt != nil {
		t.Errorf("origin %q, inventory_source_id %v, in_inventory %v, left_inventory_at %v: want a manual server",
			s.Origin, s.InventorySourceID, s.InInventory, s.LeftInventoryAt)
	}
	if s.ProjectID < 1 || s.Environment.ID < 1 || s.Environment.Name == "" {
		t.Errorf("project_id %d, environment %+v", s.ProjectID, s.Environment)
	}
	// An ssh server is added without a test: no host key can be
	// confirmed before it exists (docs/api-slice-7.md, "Host keys").
	if s.Connection == "ssh" && s.Status == "not_tested" {
		if len(s.Test.Checks) != 0 || s.StatusReason != "" || s.HostKeyState == "" {
			t.Errorf("a new ssh server has test %+v, reason %q, host_key_state %q", s.Test, s.StatusReason, s.HostKeyState)
		}
		return
	}
	reason := ""
	for _, c := range s.Test.Checks {
		if c.Status == "failed" {
			reason = c.Message
			break
		}
	}
	if s.StatusReason != reason {
		t.Errorf("status_reason %q, want the first failed check's message %q", s.StatusReason, reason)
	}
	if (s.Status == "ready") != (s.Test.Status == "passed") || s.Status == "not_tested" {
		t.Errorf("status %q with test status %q", s.Status, s.Test.Status)
	}
	if !rfc3339UTC.MatchString(s.CreatedAt) || !rfc3339UTC.MatchString(s.Test.TestedAt) {
		t.Errorf("created_at %q, tested_at %q: want RFC 3339 in UTC", s.CreatedAt, s.Test.TestedAt)
	}
	want := []string{"login", "python"}
	if s.UsesSudo {
		want = append(want, "sudo")
	}
	var got []string
	failed := false
	for _, c := range s.Test.Checks {
		got = append(got, c.Name)
		if c.Status == "failed" {
			failed = true
		}
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("checks %v, want %v", got, want)
	}
	if wantStatus := map[bool]string{false: "passed", true: "failed"}[failed]; s.Test.Status != wantStatus {
		t.Errorf("test status %q with checks %+v", s.Test.Status, s.Test.Checks)
	}
}

type errorJSON struct {
	Error struct {
		Code    string         `json:"code"`
		Message string         `json:"message"`
		Details map[string]any `json:"details"`
	} `json:"error"`
}

func wantError(t *testing.T, r response, status int, code string) errorJSON {
	t.Helper()
	var e errorJSON
	if err := json.Unmarshal(r.body, &e); err != nil {
		t.Fatalf("decode %s: %v", r.body, err)
	}
	if r.status != status || e.Error.Code != code {
		t.Fatalf("got %d %s, want %d %s: %s", r.status, e.Error.Code, status, code, r.body)
	}
	if e.Error.Message == "" || e.Error.Details == nil {
		t.Errorf("error body %s lacks a message or details", r.body)
	}
	return e
}

// Acceptance: adding a local server returns 201 with test.status passed.
// This runs the real Ansible against this machine.
func TestAddLocalServer(t *testing.T) {
	ts := newServersAPI(t, 0)
	s := decodeServer(t, call(t, ts, "POST", "/api/servers", `{"name": "this-machine", "connection": "local", "groups": ["demo"]}`), http.StatusCreated)
	if s.ID != 1 || s.Name != "this-machine" || s.Connection != "local" || s.Test.Status != "passed" {
		t.Fatalf("server %+v", s)
	}
	if s.Address != "" || s.SSHUser != "" || s.SSHPort != 0 || s.SSHKeyPath != "" || s.UsesSudo {
		t.Errorf("local server fields %+v, want empty ssh fields", s)
	}
	if strings.Join(s.Groups, ",") != "demo" {
		t.Errorf("groups %v", s.Groups)
	}
	if c := s.Test.Checks[0]; c.Status != "passed" || !strings.Contains(c.Message, "No login is needed") {
		t.Errorf("login check %+v", c)
	}
	if c := s.Test.Checks[1]; c.Status != "passed" || c.Message != "Python is usable." {
		t.Errorf("python check %+v", c)
	}
}

// A local server needs no ssh, so mangest's data folder may have a name
// ssh could not be given as a known-hosts path, such as one with a double
// quote. The real Ansible runs against this machine.
func TestAddLocalServerWithAQuoteInTheDataFolder(t *testing.T) {
	ts := newServersAPIIn(t, filepath.Join(t.TempDir(), `data"quoted`), 0)
	s := decodeServer(t, call(t, ts, "POST", "/api/servers", `{"name": "this-machine", "connection": "local"}`), http.StatusCreated)
	if s.Test.Status != "passed" {
		t.Errorf("server %+v, want the test passed", s)
	}
	var list struct{ Servers []serverJSON }
	if err := json.Unmarshal(call(t, ts, "GET", "/api/servers", "").body, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Servers) != 1 || list.Servers[0].Name != "this-machine" {
		t.Errorf("servers stored: %+v, want this-machine only", list.Servers)
	}
}

// A local server that does not use sudo still passes when an ansible.cfg
// switches Ansible's privilege escalation on for every call. Ansible's sudo
// is a stand-in that refuses, and the test must not reach it.
func TestAddLocalServerWithBecomeOnByDefault(t *testing.T) {
	sudo := ansibletest.BecomeByDefault(t, true)
	ts := newServersAPI(t, 0)
	s := decodeServer(t, call(t, ts, "POST", "/api/servers", `{"name": "this-machine", "connection": "local"}`), http.StatusCreated)
	if s.Test.Status != "passed" || s.UsesSudo {
		t.Errorf("server %+v, want uses_sudo false and the test passed", s)
	}
	if calls := sudo.Calls(t); len(calls) != 0 {
		t.Errorf("sudo was run for a server that does not use it: %q", calls)
	}
}

func TestServerCalls(t *testing.T) {
	ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), ansibletest.Recorded(t, "id-root"))
	ts := newServersAPI(t, 0)

	r := call(t, ts, "GET", "/api/servers", "")
	if r.status != http.StatusOK || strings.TrimSpace(string(r.body)) != `{"servers":[]}` {
		t.Fatalf("empty list: %d %s", r.status, r.body)
	}

	web := addSSHTested(t, ts, "/api/servers", `{"name": "web-1", "connection": "ssh",
		"address": "192.0.2.10", "ssh_user": "deploy", "ssh_key_path": "/home/me/.ssh/id_ed25519",
		"groups": ["web"], "uses_sudo": true}`)
	if web.SSHPort != 22 || web.Test.Status != "passed" || web.Test.Checks[0].Message != "Logged in as deploy." {
		t.Errorf("web-1 %+v", web)
	}
	db := decodeServer(t, call(t, ts, "POST", "/api/servers", `{"name": "db-1", "connection": "ssh",
		"address": "db.example.test", "ssh_user": "ops", "ssh_port": 2222, "ssh_key_path": "/k", "groups": [], "uses_sudo": false}`), http.StatusCreated)

	r = call(t, ts, "GET", "/api/servers", "")
	var list struct {
		Servers []json.RawMessage `json:"servers"`
	}
	if err := json.Unmarshal(r.body, &list); err != nil || r.status != http.StatusOK || len(list.Servers) != 2 {
		t.Fatalf("list: %d %s %v", r.status, r.body, err)
	}
	for i, want := range []int64{web.ID, db.ID} {
		var s serverJSON
		if err := json.Unmarshal(list.Servers[i], &s); err != nil || s.ID != want {
			t.Errorf("list entry %d is %s, want id %d", i, list.Servers[i], want)
		}
	}

	got := decodeServer(t, call(t, ts, "GET", "/api/servers/2", ""), http.StatusOK)
	if got.Name != "db-1" || got.SSHPort != 2222 || got.CreatedAt != db.CreatedAt {
		t.Errorf("GET /api/servers/2: %+v", got)
	}

	ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), ansibletest.Recorded(t, "id-sudo-password"))
	retested := decodeServer(t, call(t, ts, "POST", "/api/servers/1/test", ""), http.StatusOK)
	if retested.Test.Status != "failed" || retested.Test.Checks[2].Status != "failed" {
		t.Errorf("retest %+v", retested.Test)
	}
	if got := decodeServer(t, call(t, ts, "GET", "/api/servers/1", ""), http.StatusOK); got.Test.Status != "failed" {
		t.Errorf("the fresh test was not kept: %+v", got.Test)
	}

	r = call(t, ts, "DELETE", "/api/servers/1", "")
	if r.status != http.StatusNoContent || len(r.body) != 0 {
		t.Errorf("delete: %d %q", r.status, r.body)
	}
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/servers/1"}, {"POST", "/api/servers/1/test"}, {"DELETE", "/api/servers/1"},
		{"GET", "/api/servers/0"}, {"GET", "/api/servers/-1"}, {"GET", "/api/servers/abc"},
		{"GET", "/api/servers/+2"}, {"GET", "/api/servers/2.0"}, {"GET", "/api/servers/99999999999999999999"},
	} {
		t.Run(c.method+" "+c.path, func(t *testing.T) {
			wantError(t, call(t, ts, c.method, c.path, ""), http.StatusNotFound, "server_not_found")
		})
	}

	wantError(t, call(t, ts, "PUT", "/api/servers/2", "{}"), http.StatusMethodNotAllowed, "method_not_allowed")
	wantError(t, call(t, ts, "GET", "/api/servers/2/test", ""), http.StatusMethodNotAllowed, "method_not_allowed")
}

// Acceptance: every invalid field in the table returns validation_error
// naming the field.
func TestServerFieldErrors(t *testing.T) {
	fake := ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), ansibletest.Reply{})
	ts := newServersAPI(t, 0)
	ssh := `"connection": "ssh", "address": "192.0.2.10", "ssh_user": "deploy", "ssh_key_path": "/k"`
	cases := []struct{ field, body string }{
		{"name", `{"connection": "local"}`},
		{"name", `{"name": "", "connection": "local"}`},
		{"name", `{"name": "Web_1", "connection": "local"}`},
		{"name", `{"name": "` + strings.Repeat("a", 64) + `", "connection": "local"}`},
		{"name", `{"name": 5, "connection": "local"}`},
		{"connection", `{"name": "a"}`},
		{"connection", `{"name": "a", "connection": "winrm"}`},
		{"connection", `{"name": "a", "connection": true}`},
		{"address", `{"name": "a", "connection": "ssh", "ssh_user": "deploy", "ssh_key_path": "/k"}`},
		{"address", `{"name": "a", "connection": "ssh", "address": "-oProxyCommand=x", "ssh_user": "deploy", "ssh_key_path": "/k"}`},
		{"address", `{"name": "a", "connection": "local", "address": "192.0.2.10"}`},
		{"ssh_user", `{"name": "a", "connection": "ssh", "address": "192.0.2.10", "ssh_key_path": "/k"}`},
		{"ssh_user", `{"name": "a", "connection": "local", "ssh_user": "deploy"}`},
		{"ssh_port", `{"name": "a", ` + ssh + `, "ssh_port": 0}`},
		{"ssh_port", `{"name": "a", ` + ssh + `, "ssh_port": 65536}`},
		{"ssh_port", `{"name": "a", ` + ssh + `, "ssh_port": "22"}`},
		{"ssh_port", `{"name": "a", ` + ssh + `, "ssh_port": 22.5}`},
		{"ssh_port", `{"name": "a", "connection": "local", "ssh_port": 22}`},
		{"ssh_key_path", `{"name": "a", "connection": "ssh", "address": "192.0.2.10", "ssh_user": "deploy"}`},
		{"ssh_key_path", `{"name": "a", "connection": "ssh", "address": "192.0.2.10", "ssh_user": "deploy", "ssh_key_path": "id_ed25519"}`},
		{"ssh_key_path", `{"name": "a", "connection": "local", "ssh_key_path": "/k"}`},
		{"groups", `{"name": "a", "connection": "local", "groups": ["Web"]}`},
		{"groups", `{"name": "a", "connection": "local", "groups": ["all"]}`},
		{"groups", `{"name": "a", "connection": "local", "groups": ["ungrouped"]}`},
		{"groups", `{"name": "a", "connection": "local", "groups": "web"}`},
		{"groups", `{"name": "a", "connection": "local", "groups": [1]}`},
		{"uses_sudo", `{"name": "a", "connection": "local", "uses_sudo": "yes"}`},
		{"id", `{"id": 3, "name": "a", "connection": "local"}`},
		{"password", `{"name": "a", "connection": "local", "password": "x"}`},
		// For local the ssh_* fields must be absent, and null is not absent.
		{"ssh_user", `{"name": "a", "connection": "local", "ssh_user": null}`},
		{"ssh_port", `{"name": "a", "connection": "local", "ssh_port": null}`},
		{"ssh_key_path", `{"name": "a", "connection": "local", "ssh_key_path": null}`},
		{"address", `{"name": "a", "connection": "local", "address": null}`},
		{"name", `{"name": null, "connection": "local"}`},
		{"ssh_port", `{"name": "a", ` + ssh + `, "ssh_port": null}`},
		{"groups", `{"name": "a", "connection": "local", "groups": null}`},
		{"uses_sudo", `{"name": "a", "connection": "local", "uses_sudo": null}`},
		// Names match exactly.
		{"Name", `{"Name": "a", "connection": "local"}`},
		{"ssh_key_path", `{"name": "a", "connection": "ssh", "address": "192.0.2.10", "ssh_user": "deploy", "ssh_key_path": "/keys/${HOME}/id"}`},
		{"ssh_key_path", `{"name": "a", "connection": "ssh", "address": "192.0.2.10", "ssh_user": "deploy", "ssh_key_path": "/keys/{% if x %}"}`},
	}
	for _, c := range cases {
		t.Run(c.field, func(t *testing.T) {
			e := wantError(t, call(t, ts, "POST", "/api/servers", c.body), http.StatusUnprocessableEntity, "validation_error")
			if e.Error.Details["field"] != c.field {
				t.Errorf("details.field %v, want %s (%s)", e.Error.Details["field"], c.field, c.body)
			}
		})
	}
	if calls := fake.Calls(t); len(calls) != 0 {
		t.Errorf("ansible ran for invalid servers: %q", calls)
	}
	r := call(t, ts, "GET", "/api/servers", "")
	if strings.TrimSpace(string(r.body)) != `{"servers":[]}` {
		t.Errorf("invalid servers were created: %s", r.body)
	}
	wantError(t, call(t, ts, "POST", "/api/servers", `{"name": `), http.StatusBadRequest, "invalid_json")
	wantError(t, call(t, ts, "POST", "/api/servers", ``), http.StatusBadRequest, "invalid_json")
	wantError(t, call(t, ts, "POST", "/api/servers", `["a"]`), http.StatusBadRequest, "invalid_json")
	wantError(t, call(t, ts, "POST", "/api/servers", `{"name": "a"} {}`), http.StatusBadRequest, "invalid_json")
}

// The contract asks only for an absolute key path. One with a percent sign
// is stored and returned as sent, and the stand-in ansible gets it written
// for ssh, where %% is one percent sign.
func TestKeyPathWithPercent(t *testing.T) {
	fake := ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-refused"), ansibletest.Reply{})
	ts := newServersAPI(t, 0)
	body := `{"name": "web-1", "connection": "ssh", "address": "192.0.2.10", "ssh_user": "deploy", "ssh_key_path": "/fixture/100%-key"}`
	s := addSSHTested(t, ts, "/api/servers", body)
	if s.SSHKeyPath != "/fixture/100%-key" {
		t.Errorf("ssh_key_path %q, want it as sent", s.SSHKeyPath)
	}
	got := decodeServer(t, call(t, ts, "GET", "/api/servers/"+strconv.FormatInt(s.ID, 10), ""), http.StatusOK)
	if got.SSHKeyPath != "/fixture/100%-key" {
		t.Errorf("stored ssh_key_path %q, want it as sent", got.SSHKeyPath)
	}
	if inv := fake.Inventory(t, "ping"); !strings.Contains(inv, `"ansible_ssh_private_key_file": "/fixture/100%%-key"`) {
		t.Errorf("inventory does not hold the key path written for ssh:\n%s", inv)
	}
}

// Acceptance: a duplicate name returns name_taken.
func TestDuplicateServerName(t *testing.T) {
	ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), ansibletest.Reply{})
	ts := newServersAPI(t, 0)
	decodeServer(t, call(t, ts, "POST", "/api/servers", `{"name": "web-1", "connection": "local"}`), http.StatusCreated)
	e := wantError(t, call(t, ts, "POST", "/api/servers", `{"name": "web-1", "connection": "ssh", "address": "192.0.2.10", "ssh_user": "deploy", "ssh_key_path": "/k"}`),
		http.StatusConflict, "name_taken")
	if !strings.Contains(e.Error.Message, "web-1") {
		t.Errorf("message %q does not name the server", e.Error.Message)
	}
}

const sshBody = `{"name": "web-1", "connection": "ssh", "address": "192.0.2.10", "ssh_user": "deploy",
	"ssh_key_path": "/home/me/.ssh/id_ed25519", "uses_sudo": true}`

// Acceptance, with the stand-in: an unreachable server fails login and
// skips the rest; a sudo password prompt fails sudo with a message that
// mangest only supports sudo without a password; a changed host key fails
// login with a message that the key changed.
func TestConnectionTestFailures(t *testing.T) {
	type want struct{ status, message, detail string }
	skipped := want{"skipped", "Skipped because an earlier check failed.", ""}
	cases := []struct {
		name     string
		ping, id string
		checks   []want
	}{
		{"unreachable", "ping-refused", "id-root", []want{
			{"failed", "mangest could not connect to 192.0.2.10 on port 22.", "Connection refused"}, skipped, skipped}},
		{"sudo password", "ping-ok", "id-sudo-password", []want{
			{"passed", "Logged in as deploy.", ""}, {"passed", "Python is usable.", ""},
			{"failed", "sudo asked for a password. mangest only supports sudo without a password for now.", "sudo: a password is required"}}},
		{"host key changed", "ping-hostkey", "id-root", []want{
			{"failed", "The server's SSH key changed since mangest first connected", "Host key verification failed."}, skipped, skipped}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ansibletest.FakeAnsible(t, ansibletest.Recorded(t, c.ping), ansibletest.Recorded(t, c.id))
			ts := newServersAPI(t, 0)
			s := addSSHTested(t, ts, "/api/servers", sshBody)
			if s.Test.Status != "failed" {
				t.Errorf("test status %q", s.Test.Status)
			}
			for i, w := range c.checks {
				got := s.Test.Checks[i]
				if got.Status != w.status || !strings.HasPrefix(got.Message, w.message) || !strings.Contains(got.Detail, w.detail) {
					t.Errorf("check %s = %+v\nwant %+v", got.Name, got, w)
				}
			}
			// A failed test still creates the server.
			decodeServer(t, call(t, ts, "GET", "/api/servers/1", ""), http.StatusOK)
		})
	}
}

// Acceptance: a test with a stand-in that hangs ends within the time limit
// as failed. The limit is 1 second here instead of 30; the bound allows 2
// more for stopping the stand-in.
func TestHangingConnectionTest(t *testing.T) {
	ansibletest.FakeAnsible(t, ansibletest.Reply{Hang: true}, ansibletest.Reply{})
	ts := newServersAPI(t, time.Second)
	start := time.Now()
	s := addSSHTested(t, ts, "/api/servers", sshBody)
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("adding and testing the server took %v with a 1 second test limit", took)
	}
	if s.Test.Status != "failed" || s.Test.Checks[0].Status != "failed" ||
		!strings.Contains(s.Test.Checks[0].Message, "took longer than 1 second") {
		t.Errorf("test %+v", s.Test)
	}
}

func TestServerCallsWithoutAnsible(t *testing.T) {
	ts := newServersAPI(t, 0)
	t.Setenv("PATH", t.TempDir())
	e := wantError(t, call(t, ts, "POST", "/api/servers", `{"name": "a", "connection": "local"}`), http.StatusServiceUnavailable, "tool_missing")
	if e.Error.Details["tool"] != "ansible" {
		t.Errorf("details %v", e.Error.Details)
	}
	r := call(t, ts, "GET", "/api/servers", "")
	if strings.TrimSpace(string(r.body)) != `{"servers":[]}` {
		t.Errorf("a server was created without a test: %s", r.body)
	}
}

func TestServerCallsWithoutService(t *testing.T) {
	ts := httptest.NewServer(New(Config{Version: "x"}))
	defer ts.Close()
	wantError(t, call(t, ts, "GET", "/api/servers", ""), http.StatusInternalServerError, "internal_error")
}

func TestServerPatchRefusals(t *testing.T) {
	ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), ansibletest.Recorded(t, "id-root"))
	a := newInventoryAPI(t, map[string]string{"inventories/lab.ini": "[web]\ninv-1\n\n[all:vars]\nansible_connection=local\n"})

	// Follow an inventory file so server 1 has origin "inventory".
	src := decodeSource(t, call(t, a.ts, "POST", "/api/projects/1/inventory-sources",
		`{"repository_id": 1, "path": "inventories/lab.ini", "environment_id": 1}`), http.StatusCreated)
	if src.ServerCount < 1 {
		t.Fatalf("expected inventory servers, got %+v", src)
	}

	// Create two manual servers: one local, one SSH (named RecordedHost so fake ping-ok produces ready status).
	localSrv := decodeServer(t, call(t, a.ts, "POST", "/api/projects/1/servers",
		`{"name": "local-one", "connection": "local"}`), http.StatusCreated)
	sshSrv := addSSHTested(t, a.ts, "/api/projects/1/servers",
		`{"name": "`+ansibletest.RecordedHost+`", "connection": "ssh", "address": "192.0.2.10", "ssh_user": "deploy", "ssh_key_path": "/k"}`)

	// Inventory server refuses any editable field with 409 server_from_inventory.
	wantError(t, call(t, a.ts, "PATCH", "/api/projects/1/servers/1", `{"name": "renamed"}`),
		http.StatusConflict, "server_from_inventory")

	// Connection cannot be changed.
	localPath := "/api/projects/1/servers/" + strconv.FormatInt(localSrv.ID, 10)
	sshPath := "/api/projects/1/servers/" + strconv.FormatInt(sshSrv.ID, 10)
	wantError(t, call(t, a.ts, "PATCH", localPath, `{"connection": "ssh"}`),
		http.StatusUnprocessableEntity, "validation_error")

	// SSH fields on a local server are validation_error.
	for _, body := range []string{
		`{"address": "192.0.2.9"}`,
		`{"ssh_user": "deploy"}`,
		`{"ssh_port": 22}`,
		`{"ssh_key_path": "/k"}`,
	} {
		wantError(t, call(t, a.ts, "PATCH", localPath, body),
			http.StatusUnprocessableEntity, "validation_error")
	}

	// Invalid values and null fail validation_error.
	for _, body := range []string{
		`{"name": null}`,
		`{"name": "BAD NAME"}`,
		`{"address": "192.0.2.-"}`,
		`{"ssh_user": "-bad"}`,
		`{"ssh_port": 70000}`,
		`{"ssh_key_path": "relative"}`,
		`{"groups": ["all"]}`,
		`{"uses_sudo": null}`,
	} {
		wantError(t, call(t, a.ts, "PATCH", sshPath, body),
			http.StatusUnprocessableEntity, "validation_error")
	}

	// Duplicate name returns 409 name_taken.
	wantError(t, call(t, a.ts, "PATCH", sshPath, `{"name": "local-one"}`),
		http.StatusConflict, "name_taken")

	// Verify nothing changed on either manual server after all refusals.
	gotLocal := decodeServer(t, call(t, a.ts, "GET", localPath, ""), http.StatusOK)
	if gotLocal.Name != "local-one" || gotLocal.Address != "" || gotLocal.SSHUser != "" {
		t.Fatalf("local server mutated by refused PATCH: %+v", gotLocal)
	}
	gotSSH := decodeServer(t, call(t, a.ts, "GET", sshPath, ""), http.StatusOK)
	if gotSSH.Name != ansibletest.RecordedHost || gotSSH.Address != "192.0.2.10" || gotSSH.SSHPort != 22 || gotSSH.Status != "ready" {
		t.Fatalf("ssh server mutated by refused PATCH: %+v", gotSSH)
	}

	// Valid single-field PATCH via alias /api/servers/{id} succeeds and resets status on ssh_user change.
	var patched serverJSON
	decodeStrict(t, call(t, a.ts, "PATCH", "/api/servers/"+strconv.FormatInt(sshSrv.ID, 10), `{"ssh_user": "ops2"}`), http.StatusOK, &patched)
	if patched.SSHUser != "ops2" || patched.Status != "not_tested" || patched.Test.Status != "" {
		t.Fatalf("valid PATCH mismatch: %+v", patched)
	}
}
