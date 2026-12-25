package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"mangest/internal/inventory"
	"mangest/internal/repos"
	"mangest/internal/repos/repotest"
	"mangest/internal/servers"
	"mangest/internal/store"
)

type inventoryAPI struct {
	ts      *httptest.Server
	db      *sql.DB
	data    string
	logs    *bytes.Buffer
	repo    int64
	src     string
	servers *servers.Service
}

// newInventoryAPI commits files to a new git repository, connects it in
// project 1 and wires the API the way the program does, logging to a
// buffer.
func newInventoryAPI(t *testing.T, files map[string]string, scripts ...string) inventoryAPI {
	t.Helper()
	if _, err := exec.LookPath("ansible-inventory"); err != nil {
		t.Fatal("ansible-inventory is not on PATH. mangest needs Ansible, and this test runs it against this machine")
	}
	src := filepath.Join(t.TempDir(), "source")
	for name, text := range files {
		p := filepath.Join(src, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0o644)
		if slices.Contains(scripts, name) {
			mode = 0o755
		}
		if err := os.WriteFile(p, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"init", "--quiet", "--initial-branch=main"}, {"add", "--all"}, {"commit", "--quiet", "-m", "files"},
	} {
		if _, err := repotest.Run(src, args...); err != nil {
			t.Fatal(err)
		}
	}
	data := t.TempDir()
	st, err := store.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	rps, err := repos.New(st.DB(), repos.Config{DataDir: data})
	if err != nil {
		t.Fatal(err)
	}
	repo, err := rps.Connect(context.Background(), 1, repos.Input{Name: repos.Some("ops"), URL: repos.Some(src)})
	if err != nil {
		t.Fatal(err)
	}
	srvs, err := servers.New(st.DB(), servers.Config{KnownHostsFile: filepath.Join(data, "known_hosts"), Files: rps})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := srvs.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	inv, err := inventory.New(st.DB(), inventory.Config{Source: rps, Servers: srvs, Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ts := httptest.NewServer(New(withPeople(st.DB(), Config{Version: "x", Logger: log, Repos: rps, Servers: srvs, Inventory: inv})))
	t.Cleanup(ts.Close)
	return inventoryAPI{ts: ts, db: st.DB(), data: data, logs: &logs, repo: repo.ID, src: src, servers: srvs}
}

func (a inventoryAPI) preview(t *testing.T, prefix, path string) response {
	t.Helper()
	return call(t, a.ts, "GET", fmt.Sprintf("%s/repositories/%d/inventory?path=%s", prefix, a.repo, url.QueryEscape(path)), "")
}

// previewJSON is the contract's answer, decoded strictly so a missing or
// extra field shows.
type previewJSON struct {
	Path  string `json:"path"`
	Hosts []struct {
		Name       string   `json:"name"`
		Address    string   `json:"address"`
		SSHPort    int      `json:"ssh_port"`
		SSHUser    string   `json:"ssh_user"`
		Connection string   `json:"connection"`
		Groups     []string `json:"groups"`
	} `json:"hosts"`
	Skipped []struct {
		Name   string `json:"name"`
		Reason string `json:"reason"`
	} `json:"skipped"`
}

func decodePreview(t *testing.T, r response) previewJSON {
	t.Helper()
	if r.status != 200 {
		t.Fatalf("status %d: %s", r.status, r.body)
	}
	var p previewJSON
	dec := json.NewDecoder(bytes.NewReader(r.body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		t.Fatalf("decode %s: %v", r.body, err)
	}
	for _, field := range []string{`"hosts":[`, `"skipped":[`} {
		if !bytes.Contains(r.body, []byte(field)) {
			t.Errorf("%s is not a list: %s", field, r.body)
		}
	}
	return p
}

func sampleLabINI(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "examples", "sample-repo-2", "inventories", "lab.ini"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Acceptance: lab.ini gives three hosts, web-1 with the groups lab and
// web, under the project's path and slice 1's, changing nothing.
func TestInventoryPreview(t *testing.T) {
	a := newInventoryAPI(t, map[string]string{
		"inventories/lab.ini":   sampleLabINI(t),
		"inventories/range.ini": "[db]\ndb-[1:3] ansible_host=192.0.2.1 ansible_user=deploy\n[web]\nweb-1 ansible_host='{{ lookup(\"env\", \"HOME\") }}'\n",
		"inventories/here.ini":  "[lab]\nhere ansible_connection=local ansible_host=192.0.2.30 ansible_port=2201 ansible_user=ops\n",
	})
	for _, prefix := range []string{"/api/projects/1", "/api"} {
		p := decodePreview(t, a.preview(t, prefix, "inventories/lab.ini"))
		got, _ := json.Marshal(p)
		want := `{"path":"inventories/lab.ini","hosts":[` +
			`{"name":"db-1","address":"db-1","ssh_port":22,"ssh_user":"","connection":"local","groups":["db","lab"]},` +
			`{"name":"web-1","address":"web-1","ssh_port":22,"ssh_user":"","connection":"local","groups":["lab","web"]},` +
			`{"name":"web-2","address":"web-2","ssh_port":22,"ssh_user":"","connection":"local","groups":["lab","web"]}],"skipped":[]}`
		if string(got) != want {
			t.Errorf("%s: answer\n %s\nwant\n %s", prefix, got, want)
		}
	}

	// A local host keeps what the file says.
	got, _ := json.Marshal(decodePreview(t, a.preview(t, "/api/projects/1", "inventories/here.ini")))
	want := `{"path":"inventories/here.ini","hosts":[` +
		`{"name":"here","address":"192.0.2.30","ssh_port":2201,"ssh_user":"ops","connection":"local","groups":["lab"]}],"skipped":[]}`
	if string(got) != want {
		t.Errorf("local host with values: answer\n %s\nwant\n %s", got, want)
	}

	p := decodePreview(t, a.preview(t, "/api/projects/1", "inventories/range.ini"))
	var names []string
	for _, h := range p.Hosts {
		names = append(names, h.Name)
		if h.Address != "192.0.2.1" || h.SSHPort != 22 || h.SSHUser != "deploy" || h.Connection != "ssh" {
			t.Errorf("host %+v", h)
		}
	}
	if !slices.Equal(names, []string{"db-1", "db-2", "db-3"}) {
		t.Errorf("hosts %v, want db-1 to db-3", names)
	}
	if len(p.Skipped) != 1 || p.Skipped[0].Name != "web-1" || !strings.Contains(p.Skipped[0].Reason, "address") {
		t.Errorf("skipped %+v, want web-1 for its address", p.Skipped)
	}

	for _, table := range []string{"servers", "inventory_sources"} {
		var n int
		if err := a.db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("%s has %d rows after a preview", table, n)
		}
	}
}

func TestInventoryPreviewErrors(t *testing.T) {
	a := newInventoryAPI(t, map[string]string{
		"inventories/lab.ini":    sampleLabINI(t),
		"inventories/dynamic.sh": "#!/bin/sh\necho '{}'\n",
		"inventories/noop.sh":    "#!/bin/sh\ntrue\n",
		"playbooks/site.yml":     "- hosts: all\n  tasks: []\n",
	}, "inventories/dynamic.sh", "inventories/noop.sh")

	r := call(t, a.ts, "GET", fmt.Sprintf("/api/projects/1/repositories/%d/inventory", a.repo), "")
	if e := wantError(t, r, 422, "validation_error"); e.Error.Details["field"] != "path" {
		t.Errorf("details %v", e.Error.Details)
	}
	for _, path := range []string{"playbooks/site.yml", "inventories/../inventories/lab.ini", "../lab.ini", "/etc/hosts"} {
		wantError(t, a.preview(t, "/api/projects/1", path), 422, "inventory_not_found")
	}
	// A script is refused before Ansible reads it, so there is no text of
	// Ansible's; one whose lines read as INI is refused all the same.
	for _, path := range []string{"inventories/dynamic.sh", "inventories/noop.sh"} {
		e := wantError(t, a.preview(t, "/api/projects/1", path), 422, "inventory_unreadable")
		if out, ok := e.Error.Details["output"].(string); !ok || out != "" || !strings.Contains(e.Error.Message, path+" is a script") {
			t.Errorf("%s: %q, details %v", path, e.Error.Message, e.Error.Details)
		}
	}
	r = call(t, a.ts, "GET", "/api/projects/1/repositories/999/inventory?path=inventories/lab.ini", "")
	wantError(t, r, 404, "repository_not_found")
}

// Acceptance: the value of ansible_password is not in the preview's
// answer, the database, the log or an error. Nor is any other value of a
// file Ansible refuses, however short, though Ansible quotes the line.
func TestInventoryPreviewKeepsSecretsOut(t *testing.T) {
	// Made up. Short, so no rule about length lets them through.
	const secret, other = "q7Zx9", "v4Wk2"
	a := newInventoryAPI(t, map[string]string{
		"inventories/good.ini": "[web]\nweb-1 ansible_host=192.0.2.10 ansible_password=" + secret + " dummy_note=" + other + "\n",
		"inventories/bad.ini":  "[web]\nweb-1 ansible_password=\"" + secret + " dummy_note=" + other + "\n",
	})
	good := a.preview(t, "/api/projects/1", "inventories/good.ini")
	decodePreview(t, good)
	bad := a.preview(t, "/api/projects/1", "inventories/bad.ini")
	e := wantError(t, bad, 422, "inventory_unreadable")
	if out, _ := e.Error.Details["output"].(string); !strings.Contains(out, "Error parsing host definition '…': …") ||
		!strings.Contains(out, "Completely failed to parse inventory source inventories/bad.ini") {
		t.Errorf("details.output lost Ansible's own words: %q", out)
	}
	for what, b := range map[string][]byte{"answer": good.body, "error": bad.body, "log": a.logs.Bytes()} {
		for _, s := range []string{secret, other} {
			if bytes.Contains(b, []byte(s)) {
				t.Errorf("%q is in the %s: %s", s, what, b)
			}
		}
	}
	for _, name := range []string{store.FileName, store.FileName + "-wal"} {
		b, err := os.ReadFile(filepath.Join(a.data, name))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		for _, s := range []string{secret, other} {
			if bytes.Contains(b, []byte(s)) {
				t.Errorf("%q is in %s", s, name)
			}
		}
	}
}
