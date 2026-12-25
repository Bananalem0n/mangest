package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mangest/internal/repos/repotest"
)

// scanJSON is the contract's scan object, decoded strictly so a missing or
// extra field shows.
type scanJSON struct {
	Commit    string `json:"commit"`
	Playbooks []struct {
		Path  string `json:"path"`
		Plays []struct {
			Name  string `json:"name"`
			Hosts string `json:"hosts"`
		} `json:"plays"`
	} `json:"playbooks"`
	Inventories []string `json:"inventories"`
	Roles       []struct {
		Name string `json:"name"`
		Path string `json:"path"`
	} `json:"roles"`
	GroupVars    []string `json:"group_vars"`
	HostVars     []string `json:"host_vars"`
	Config       *string  `json:"config"`
	Requirements []struct {
		Path string `json:"path"`
		Kind string `json:"kind"`
	} `json:"requirements"`
	Findings []struct {
		Kind    string `json:"kind"`
		Path    string `json:"path"`
		Message string `json:"message"`
	} `json:"findings"`
	Unreadable []struct {
		Path   string `json:"path"`
		Reason string `json:"reason"`
	} `json:"unreadable"`
}

func decodeScan(t *testing.T, r response) (scanJSON, map[string]json.RawMessage) {
	t.Helper()
	if r.status != http.StatusOK {
		t.Fatalf("status %d, want 200: %s", r.status, r.body)
	}
	if ct := r.header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type %q", ct)
	}
	var sc scanJSON
	dec := json.NewDecoder(strings.NewReader(string(r.body)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&sc); err != nil {
		t.Fatalf("decode %s: %v", r.body, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(r.body, &fields); err != nil {
		t.Fatal(err)
	}
	return sc, fields
}

// GET /api/repositories/{id}/scan answers with the scan object for the
// checkout as it is, without syncing.
func TestScanCall(t *testing.T) {
	ts, data := newReposAPI(t)
	src := repotest.NewSource(t, "main")
	for name, content := range map[string]string{
		"site.yml":    "- name: Ask\n  hosts: web\n  vars_prompt:\n    - name: who\n      prompt: Who\n",
		"broken.yml":  "- hosts: all\n tasks: [\n",
		"ansible.cfg": "[defaults]\n",
	} {
		src.Write(t, name, content)
		src.Git(t, "add", "--", name)
	}
	src.Git(t, "commit", "--quiet", "--message", "playbooks")
	repo := decodeRepo(t, call(t, ts, "POST", "/api/repositories", connectBody("ops", src.Dir)), http.StatusCreated)
	src.Commit(t, "not synced")

	sc, fields := decodeScan(t, call(t, ts, "GET", "/api/repositories/1/scan", ""))
	if got := strings.Join(keys(t, mustJSON(t, fields)), ","); got != "commit,config,findings,group_vars,host_vars,inventories,playbooks,requirements,roles,unreadable" {
		t.Errorf("scan fields %s", got)
	}
	for _, f := range []string{"inventories", "roles", "group_vars", "host_vars", "requirements"} {
		if string(fields[f]) != "[]" {
			t.Errorf("%s is %s, want []", f, fields[f])
		}
	}
	if sc.Commit != repo.Commit {
		t.Errorf("commit %s, want the connected %s: the scan must not sync", sc.Commit, repo.Commit)
	}
	if len(sc.Playbooks) != 1 || sc.Playbooks[0].Path != "site.yml" || len(sc.Playbooks[0].Plays) != 1 ||
		sc.Playbooks[0].Plays[0].Name != "Ask" || sc.Playbooks[0].Plays[0].Hosts != "web" {
		t.Errorf("playbooks %+v", sc.Playbooks)
	}
	if sc.Config == nil || *sc.Config != "ansible.cfg" {
		t.Errorf("config %v", sc.Config)
	}
	if len(sc.Findings) != 1 || sc.Findings[0].Kind != "vars_prompt" || sc.Findings[0].Path != "site.yml" || sc.Findings[0].Message == "" {
		t.Errorf("findings %+v", sc.Findings)
	}
	if len(sc.Unreadable) != 1 || sc.Unreadable[0].Path != "broken.yml" || !strings.HasPrefix(sc.Unreadable[0].Reason, "not valid YAML: line ") {
		t.Errorf("unreadable %+v", sc.Unreadable)
	}

	// A checkout that is there but cannot be read is still a scan, with
	// the checkout itself listed as unreadable.
	checkout := filepath.Join(data, "repos", "1")
	if err := os.Chmod(checkout, 0o100); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(checkout, 0o755) })
	sc, _ = decodeScan(t, call(t, ts, "GET", "/api/repositories/1/scan", ""))
	if err := os.Chmod(checkout, 0o755); err != nil {
		t.Fatal(err)
	}
	if len(sc.Playbooks) != 0 || len(sc.Findings) != 0 || len(sc.Unreadable) != 1 ||
		sc.Unreadable[0].Path != "." || sc.Unreadable[0].Reason != "could not be read: permission denied" {
		t.Errorf("unreadable checkout: playbooks %+v, findings %+v, unreadable %+v", sc.Playbooks, sc.Findings, sc.Unreadable)
	}

	// A checkout that went missing is mangest's fault, not the caller's.
	if err := os.RemoveAll(checkout); err != nil {
		t.Fatal(err)
	}
	e := wantError(t, call(t, ts, "GET", "/api/repositories/1/scan", ""), http.StatusInternalServerError, "internal_error")
	if strings.Contains(e.Error.Message, data) || !strings.Contains(e.Error.Message, "Sync the repository") {
		t.Errorf("message %q", e.Error.Message)
	}
}

func TestScanCallErrors(t *testing.T) {
	ts, _ := newReposAPI(t)
	for _, id := range []string{"0", "-1", "abc", "99", "9999999999999999999"} {
		wantError(t, call(t, ts, "GET", "/api/repositories/"+id+"/scan", ""), http.StatusNotFound, "repository_not_found")
	}
	wantError(t, call(t, ts, "POST", "/api/repositories/1/scan", ""), http.StatusMethodNotAllowed, "method_not_allowed")
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
