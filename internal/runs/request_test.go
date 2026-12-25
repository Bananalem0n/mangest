package runs

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mangest/internal/ansible"
	"mangest/internal/servers"
)

func validRequest() Request {
	return Request{
		RepositoryID: 1,
		Playbook:     "playbooks/site.yml",
		Servers:      []servers.Server{{ID: 1, Name: "web-1", Connection: servers.ConnectionLocal}},
		Arguments:    []byte(` { "b": 1, "a": {"x": [1, "y"]} } `),
		Commit:       strings.Repeat("a", 40),
	}
}

func TestRequestCheck(t *testing.T) {
	c, err := validRequest().check()
	if err != nil {
		t.Fatal(err)
	}
	if c.argumentsJSON != `{"b":1,"a":{"x":[1,"y"]}}` {
		t.Errorf("arguments stored as %s, want them as sent without spacing", c.argumentsJSON)
	}
	if c.TimeoutSeconds != DefaultTimeoutSeconds || c.StartedBy != "admin" || c.Tags == nil || c.SkipTags == nil {
		t.Errorf("defaults not filled in: %+v", c.Request)
	}
	if c.playbookPath != filepath.Join("playbooks", "site.yml") {
		t.Errorf("playbook path %q", c.playbookPath)
	}

	empty := validRequest()
	empty.Arguments = nil
	if c, err := empty.check(); err != nil || c.argumentsJSON != "{}" || len(c.arguments) != 0 {
		t.Errorf("no arguments: %q %v, %v", c.argumentsJSON, c.arguments, err)
	}

	for name, change := range map[string]func(*Request){
		"no repository":          func(r *Request) { r.RepositoryID = 0 },
		"no playbook":            func(r *Request) { r.Playbook = "" },
		"playbook leaves":        func(r *Request) { r.Playbook = "../site.yml" },
		"playbook leaves inside": func(r *Request) { r.Playbook = "playbooks/../../site.yml" },
		"absolute playbook":      func(r *Request) { r.Playbook = "/etc/site.yml" },
		"backslash playbook":     func(r *Request) { r.Playbook = `playbooks\site.yml` },
		"no servers":             func(r *Request) { r.Servers = nil },
		"server twice": func(r *Request) {
			r.Servers = append(r.Servers, r.Servers[0])
		},
		"name twice": func(r *Request) {
			r.Servers = append(r.Servers, servers.Server{ID: 2, Name: "web-1"})
		},
		"arguments a list":      func(r *Request) { r.Arguments = []byte(`[]`) },
		"arguments null":        func(r *Request) { r.Arguments = []byte(`null`) },
		"arguments two objects": func(r *Request) { r.Arguments = []byte(`{} {}`) },
		"arguments broken":      func(r *Request) { r.Arguments = []byte(`{"a":`) },
		"ansible_ argument":     func(r *Request) { r.Arguments = []byte(`{"ansible_host": "x"}`) },
		"mangest_ argument":     func(r *Request) { r.Arguments = []byte(`{"mangest_artifacts_dir": "/"}`) },
		"bad tag":               func(r *Request) { r.Tags = []string{"a,b"} },
		"bad skip tag":          func(r *Request) { r.SkipTags = []string{" "} },
		"timeout too long":      func(r *Request) { r.TimeoutSeconds = MaxTimeoutSeconds + 1 },
		"timeout below 0":       func(r *Request) { r.TimeoutSeconds = -1 },
		"short commit":          func(r *Request) { r.Commit = "abc123" },
		"commit not a hash":     func(r *Request) { r.Commit = "HEAD" },
		"no file path":          func(r *Request) { r.File = &File{} },
		"file leaves":           func(r *Request) { r.File = &File{Path: "../lab.ini"} },
		"absolute file":         func(r *Request) { r.File = &File{Path: "/etc/lab.ini"} },
		"backslash file":        func(r *Request) { r.File = &File{Path: `inventories\lab.ini`} },
		// A name that could be an option or a pattern never reaches
		// Ansible from a file.
		"option name from a file": func(r *Request) {
			r.File = &File{Path: "inventories/lab.ini"}
			r.Servers = []servers.Server{{ID: 1, Name: "--version", Connection: servers.ConnectionLocal}}
		},
		"pattern name from a file": func(r *Request) {
			r.File = &File{Path: "inventories/lab.ini"}
			r.Servers = []servers.Server{{ID: 1, Name: "web*", Connection: servers.ConnectionLocal}}
		},
		"starter account below 0": func(r *Request) { r.StartedByUserID = -1 },
	} {
		r := validRequest()
		change(&r)
		if _, err := r.check(); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%s: %v, want ErrInvalidRequest", name, err)
		}
	}
	withFile := validRequest()
	withFile.File = &File{Path: "inventories/lab.ini", User: "deploy"}
	if c, err := withFile.check(); err != nil || c.filePath != filepath.Join("inventories", "lab.ini") {
		t.Errorf("a run from a file: %q, %v", c.filePath, err)
	}
}

func TestReservedNames(t *testing.T) {
	got := ReservedNames(map[string]any{"mangest_run_id": 1, "ok": 1, "ansible_host": 1, "ansible": 1, "Ansible_x": 1})
	if strings.Join(got, ",") != "ansible_host,mangest_run_id" {
		t.Errorf("reserved %q", got)
	}
}

func TestOutputWritesEveryByteAndReadsTheSummary(t *testing.T) {
	recorded, err := os.ReadFile(filepath.Join("..", "ansible", "testdata", "recap", "fetch-two-servers.txt"))
	if err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("x", maxSummaryLine+10) + "\n"
	text := long + string(recorded) + "cut off with no line ending"
	log := filepath.Join(t.TempDir(), "output.log")
	f, err := os.Create(log)
	if err != nil {
		t.Fatal(err)
	}
	o := &output{log: f, grew: &signal{}}
	// Chunks of every size up to 7 bytes, so lines and the summary arrive
	// split at every point.
	for b, size := []byte(text), 1; len(b) > 0; size = size%7 + 1 {
		n := min(size, len(b))
		if got, err := o.Write(b[:n]); got != n || err != nil {
			t.Fatalf("Write = %d, %v", got, err)
		}
		b = b[n:]
	}
	if err := o.close(); err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if string(written) != text {
		t.Errorf("output.log differs from what Ansible printed (%d bytes, want %d)", len(written), len(text))
	}
	hosts, found := o.recap.Hosts()
	want := map[string]ansible.Counts{"web-1": {OK: 2, Changed: 1}, "db-primary-eu-west-1-replica-02": {OK: 2, Changed: 1}}
	if !found || len(hosts) != 2 || hosts["web-1"] != want["web-1"] || hosts["db-primary-eu-west-1-replica-02"] != want["db-primary-eu-west-1-replica-02"] {
		t.Errorf("summary %v %+v, want %+v", found, hosts, want)
	}
}

func TestOutputKeepsGoingWhenTheLogCannotBeWritten(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "output.log"))
	if err != nil {
		t.Fatal(err)
	}
	f.Close() // every write now fails
	o := &output{log: f, grew: &signal{}}
	text := []byte("PLAY RECAP ***\nweb-1 : ok=1    changed=0    unreachable=0    failed=0    skipped=0    rescued=0    ignored=0\n\n")
	if n, err := o.Write(text); n != len(text) || err != nil {
		t.Errorf("Write = %d, %v; want every byte taken", n, err)
	}
	if err := o.close(); err == nil {
		t.Error("close reported no error for a log that could not be written")
	}
	if hosts, _ := o.recap.Hosts(); hosts["web-1"] != (ansible.Counts{OK: 1}) {
		t.Errorf("summary %+v", hosts)
	}
}
