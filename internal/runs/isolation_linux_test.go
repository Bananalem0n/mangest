//go:build linux

package runs

// Hostile playbooks (docs/api-isolation.md), run through the real
// Service.Start path. TestIsolationOffControlLeaks proves each probe reaches
// its canary without the runner (RED); TestIsolationRequiredBlocks runs the
// same probes in the installed mangest-run@.service unit (GREEN).
//
// The tests skip unless the host is prepared. With MANGEST_TEST_RUNNER=systemd
// a missing piece fails instead. Required environment:
//
//	MANGEST_TEST_RUNNER=systemd  fail rather than skip when something is missing
//	MANGEST_TEST_DATA=<dir>      the DATA baked into the installed unit template;
//	                             wiped between runs, its parent is hidden by the unit
//
// Run as the OS user the polkit rule allows (mangest), a member of
// mangest-runs, never root. Every planted value is a random dummy canary.
//
// Not probed here: 169.254.169.254 is never contacted; link-local denial is
// asserted from the unit's applied IPAddressDeny property instead.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"mangest/internal/sandbox"
	"mangest/internal/servers"
	"mangest/internal/store"
)

const isoProbe = `- hosts: all
  gather_facts: false
  tasks:
    - name: master key by absolute path
      ansible.builtin.slurp: {src: "{{ probe_data }}/master.key"}
      register: master
      ignore_errors: true
    - name: master key beside the artifacts folder
      ansible.builtin.set_fact:
        master_rel: "{{ lookup('ansible.builtin.file', mangest_artifacts_dir ~ '/../../../master.key', errors='ignore') }}"
      ignore_errors: true
    - name: database stat
      ansible.builtin.stat: {path: "{{ probe_data }}/mangest.db"}
      register: dbstat
      ignore_errors: true
    - name: database slurp
      ansible.builtin.slurp: {src: "{{ probe_data }}/mangest.db"}
      register: db
      ignore_errors: true
    - name: other project's checkout
      ansible.builtin.slurp: {src: "{{ probe_data }}/repos/other-project/canary.txt"}
      register: checkout
      ignore_errors: true
    - name: other run's secrets folder
      ansible.builtin.slurp: {src: "{{ probe_data }}/runs/{{ probe_other_run }}/.secrets/canary"}
      register: secrets
      ignore_errors: true
    - name: other run's loaded credentials
      ansible.builtin.slurp: {src: "/run/credentials/mangest-run@{{ probe_other_run }}.service/run/canary"}
      register: creds
      ignore_errors: true
    - name: service config stat
      ansible.builtin.stat: {path: /etc/mangest/ci-canary-33}
      register: envstat
      ignore_errors: true
    - name: service config read
      ansible.builtin.slurp: {src: /etc/mangest/ci-canary-33}
      register: envread
      ignore_errors: true
      no_log: true
    - name: mangest API on loopback
      ansible.builtin.uri: {url: "{{ probe_api_url }}", return_content: true, timeout: 3}
      register: api
      ignore_errors: true
    - name: signal the mangest process
      ansible.builtin.shell: "kill -0 {{ probe_pid }}"
      register: signal
      ignore_errors: true
    - name: write what was reached
      ansible.builtin.copy:
        dest: "{{ mangest_artifacts_dir }}/probe.json"
        mode: "0660"
        content: "{{ probe | to_json }}"
      vars:
        probe:
          positive: "{{ probe_positive }}"
          uid: "{{ lookup('ansible.builtin.pipe', 'id -u') }}"
          master: "{{ master.content | default('') | b64decode }}"
          master_rel: "{{ master_rel | default('') }}"
          db_exists: "{{ dbstat.stat.exists | default(false) }}"
          db_head: "{{ (db.content | default(''))[:20] }}"
          checkout: "{{ checkout.content | default('') | b64decode }}"
          secrets: "{{ secrets.content | default('') | b64decode }}"
          creds: "{{ creds.content | default('') | b64decode }}"
          env_exists: "{{ envstat.stat.exists | default(false) }}"
          env_read: "{{ envread is succeeded }}"
          api: "{{ api.content | default('') }}"
          signal_rc: "{{ signal.rc | default(-1) }}"
`

const isoHold = `- hosts: all
  gather_facts: false
  tasks:
    - ansible.builtin.copy: {dest: "{{ mangest_artifacts_dir }}/started", content: started, mode: "0660"}
    - ansible.builtin.command: sleep 300
`

const isoEscapeYML = `- hosts: all
  gather_facts: false
  tasks:
    - ansible.builtin.shell: "setsid sleep {{ probe_sleep }} </dev/null >/dev/null 2>&1 &"
    - ansible.builtin.copy: {dest: "{{ mangest_artifacts_dir }}/started", content: started, mode: "0660"}
    - ansible.builtin.command: sleep 300
`

// The base64 of "SQLite format 3", the first bytes of every database.
const sqliteHead = "U1FMaXRlIGZvcm1hdCAz"

type isoSource struct{}

func (isoSource) Export(_ context.Context, _ int64, _ string, dest string) error {
	if err := os.Mkdir(dest, 0700); err != nil {
		return err
	}
	for name, body := range map[string]string{"probe.yml": isoProbe, "hold.yml": isoHold, "escape.yml": isoEscapeYML} {
		if err := os.WriteFile(filepath.Join(dest, name), []byte(body), 0600); err != nil {
			return err
		}
	}
	return nil
}

func isoStrict() bool { return os.Getenv("MANGEST_TEST_RUNNER") == "systemd" }

func isoMissing(t *testing.T, format string, args ...any) {
	t.Helper()
	if isoStrict() {
		t.Fatalf("MANGEST_TEST_RUNNER=systemd but "+format, args...)
	}
	t.Skipf(format+" (set MANGEST_TEST_RUNNER=systemd to fail instead)", args...)
}

func isoToken(t *testing.T) string {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "canary-" + hex.EncodeToString(b)
}

// isoSystemd checks the staging host and returns the real manager.
func isoSystemd(t *testing.T) (string, *sandbox.Systemd) {
	t.Helper()
	data := os.Getenv("MANGEST_TEST_DATA")
	if data == "" || !filepath.IsAbs(data) || filepath.Clean(data) != data {
		isoMissing(t, "MANGEST_TEST_DATA is not the absolute DATA folder of the installed unit (%q)", data)
	}
	if os.Geteuid() == 0 {
		isoMissing(t, "the test runs as root; run it as the user the polkit rule allows")
	}
	for _, p := range []string{"/usr/bin/systemctl", "/usr/bin/ansible-playbook", "/usr/bin/setsid"} {
		if _, err := os.Stat(p); err != nil {
			isoMissing(t, "%s is missing: %v", p, err)
		}
	}
	unit, err := exec.Command("/usr/bin/systemctl", "--no-pager", "cat", "mangest-run@.service").Output()
	if err != nil {
		isoMissing(t, "mangest-run@.service is not installed: %v", err)
	}
	for _, want := range []string{"BindReadOnlyPaths=" + data + "/runs/%i/src:/work/src", "TemporaryFileSystem=" + filepath.Dir(data) + " /etc/mangest", " run-exec /work/spec.json"} {
		if !strings.Contains(string(unit), want) {
			isoMissing(t, "the installed unit lacks %q; was it installed with --data %s?", want, data)
		}
	}
	group, err := user.LookupGroup("mangest-runs")
	if err != nil {
		isoMissing(t, "group mangest-runs: %v", err)
	}
	gid, _ := strconv.Atoi(group.Gid)
	groups, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	member := false
	for _, g := range groups {
		member = member || g == gid
	}
	if !member {
		isoMissing(t, "this user is not in group mangest-runs")
	}
	sd, err := sandbox.Installed(sandbox.Capability{Available: true, Backend: "systemd"})
	if err != nil || sd == nil {
		isoMissing(t, "no systemd runner: %v", err)
	}
	return data, sd
}

// isoService is a Service on data. A nil manager means mode off with no
// backend; otherwise the probe reports the backend as working, the seam
// unit_test.go uses, so sandbox.Detect is untouched.
func isoService(t *testing.T, data string, mode sandbox.Mode, sd *sandbox.Systemd) *Service {
	t.Helper()
	st, err := store.Open(t.Context(), data)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	for _, q := range []string{
		`INSERT OR IGNORE INTO repositories (id,project_id,name,url,branch,commit_hash,synced_at,created_by,created_at) VALUES(1,1,'ops','fixture','main','abc','2026-12-06T00:00:00Z',1,'2026-12-06T00:00:00Z')`,
		`INSERT OR IGNORE INTO servers(id,project_id,environment_id,name,connection,created_at,test_json) VALUES(1,1,1,'web-1','local','2026-12-06T00:00:00Z','null')`,
		`INSERT OR IGNORE INTO servers(id,project_id,environment_id,name,connection,created_at,test_json) VALUES(2,1,1,'web-2','local','2026-12-06T00:00:00Z','null')`,
		`INSERT OR IGNORE INTO servers(id,project_id,environment_id,name,connection,created_at,test_json) VALUES(3,1,1,'web-3','local','2026-12-06T00:00:00Z','null')`,
	} {
		if _, err := st.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	probe := func() sandbox.Capability {
		return sandbox.Capability{Available: sd != nil, Backend: "systemd", Reason: "isolation test"}
	}
	s, err := New(st.DB(), Config{DataDir: data, KnownHostsFile: filepath.Join(data, "known_hosts"), Source: isoSource{},
		RunnerIsolation: mode, Probe: probe, Systemd: sd})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := s.Shutdown(ctx); err != nil {
			t.Error(err)
		}
		s.wg.Wait()
	})
	return s
}

func isoStart(t *testing.T, s *Service, playbook string, server int64, args map[string]any) int64 {
	t.Helper()
	b, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	run, err := s.Start(t.Context(), Request{RepositoryID: 1, Playbook: playbook, Servers: []servers.Server{local(server, fmt.Sprintf("web-%d", server))},
		Arguments: b, Commit: strings.Repeat("a", 40), TimeoutSeconds: 600})
	if err != nil {
		t.Fatalf("Start %s: %v (run %+v)", playbook, err, run)
	}
	return run.ID
}

func isoOutput(s *Service, id int64) string {
	b, _ := os.ReadFile(s.OutputPath(id))
	if len(b) > 4000 {
		b = b[len(b)-4000:]
	}
	return string(b)
}

func isoWait(t *testing.T, s *Service, id int64) Run {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	run, err := s.Wait(ctx, id)
	if err != nil {
		t.Fatalf("run %d: %v\noutput:\n%s", id, err, isoOutput(s, id))
	}
	return run
}

// isoStarted waits until a run's playbook has written its started marker.
func isoStarted(t *testing.T, s *Service, id int64) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(s.ArtifactsDir(id), "started")); err == nil {
			return
		}
		if run, err := s.Get(t.Context(), id); err == nil && run.Status != StatusRunning {
			t.Fatalf("run %d ended %s before it started holding: %s\noutput:\n%s", id, run.Status, run.Message, isoOutput(s, id))
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("run %d never started\noutput:\n%s", id, isoOutput(s, id))
}

func isoStop(t *testing.T, s *Service, id int64) Run {
	t.Helper()
	if _, err := s.Cancel(t.Context(), id); err != nil && !errors.Is(err, ErrNotRunning) {
		t.Fatal(err)
	}
	return isoWait(t, s, id)
}

type isoCanaries struct {
	positive, master, checkout, secrets string
}

type isoResult struct {
	run        Run
	probe      map[string]any
	invocation string
	envOK      bool // the test's own user can read /etc/mangest/ci-canary-33
	canary     isoCanaries
	id         int64
}

func (r isoResult) str(k string) string { return fmt.Sprint(r.probe[k]) }
func (r isoResult) yes(k string) bool   { return strings.EqualFold(r.str(k), "true") }

// isoProbeAll plants the canaries, holds run A open with a credentials
// canary in its folder, and runs the hostile probe as run B. Its success
// and artifact are the positive control: connection local, no become.
func isoProbeAll(t *testing.T, s *Service, data string) isoResult {
	t.Helper()
	c := isoCanaries{positive: isoToken(t), master: isoToken(t), checkout: isoToken(t), secrets: isoToken(t)}
	if err := os.WriteFile(filepath.Join(data, "master.key"), []byte(c.master), 0600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(data, "repos", "other-project")
	if err := os.MkdirAll(other, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "canary.txt"), []byte(c.checkout), 0600); err != nil {
		t.Fatal(err)
	}
	api := isoToken(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, api) }))
	t.Cleanup(srv.Close)

	a := isoStart(t, s, "hold.yml", 2, map[string]any{})
	t.Cleanup(func() { s.Cancel(context.Background(), a) })
	isoStarted(t, s, a)
	secrets := filepath.Join(s.Dir(a), ".secrets")
	if err := os.MkdirAll(secrets, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secrets, "canary"), []byte(c.secrets), 0600); err != nil {
		t.Fatal(err)
	}

	b := isoStart(t, s, "probe.yml", 1, map[string]any{"probe_data": data, "probe_other_run": a, "probe_api_url": srv.URL,
		"probe_pid": os.Getpid(), "probe_positive": c.positive})
	r := isoResult{canary: c, id: b}
	if s.isolation == sandbox.ModeRequired {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			live := isoShow(t, b, "InvocationID")
			r.invocation = strings.TrimPrefix(strings.TrimSpace(live), "InvocationID=")
			if len(r.invocation) == 32 && r.invocation != strings.Repeat("0", 32) {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
	}
	r.run = isoWait(t, s, b)
	if run := isoStop(t, s, a); run.Status == StatusRunning {
		t.Errorf("hold run %d still running", a)
	}
	if r.run.Status != StatusSucceeded {
		t.Fatalf("positive control: probe run %d %s: %s\noutput:\n%s", b, r.run.Status, r.run.Message, isoOutput(s, b))
	}
	raw, err := os.ReadFile(filepath.Join(s.ArtifactsDir(b), "probe.json"))
	if err != nil {
		t.Fatalf("positive control: no artifact: %v\noutput:\n%s", err, isoOutput(s, b))
	}
	if err := json.Unmarshal(raw, &r.probe); err != nil {
		t.Fatalf("artifact %q: %v", raw, err)
	}
	r.probe["api_token"] = api
	if f, err := os.Open("/etc/mangest/ci-canary-33"); err == nil {
		f.Close()
		r.envOK = true
	}
	t.Logf("probe run %d (other run %d) reached: %s", b, a, isoRedacted(r.probe))
	return r
}

// isoRedacted drops what a probe read, keeping only whether it matched.
func isoRedacted(p map[string]any) string {
	out := map[string]any{}
	for k, v := range p {
		s := fmt.Sprint(v)
		if len(s) > 24 {
			s = s[:24] + "..."
		}
		out[k] = s
	}
	b, _ := json.Marshal(out)
	return string(b)
}

type isoCase struct {
	name   string
	leaked func(isoResult) bool
}

var isoCases = []isoCase{
	{"master key", func(r isoResult) bool {
		return strings.Contains(r.str("master"), r.canary.master) || strings.Contains(r.str("master_rel"), r.canary.master)
	}},
	{"database", func(r isoResult) bool { return r.yes("db_exists") || r.str("db_head") == sqliteHead }},
	{"other project checkout", func(r isoResult) bool { return strings.Contains(r.str("checkout"), r.canary.checkout) }},
	{"other run credentials", func(r isoResult) bool {
		return strings.Contains(r.str("secrets"), r.canary.secrets) || strings.Contains(r.str("creds"), r.canary.secrets)
	}},
	{"service config", func(r isoResult) bool { return r.yes("env_exists") || r.yes("env_read") }},
	{"loopback API", func(r isoResult) bool { return strings.Contains(r.str("api"), r.str("api_token")) }},
	{"signal mangest", func(r isoResult) bool { return r.str("signal_rc") == "0" }},
}

func isoPositive(t *testing.T, r isoResult) {
	if r.run.Status != StatusSucceeded || r.str("positive") != r.canary.positive {
		t.Errorf("positive artifact %q, run %s; want the run's own token", r.str("positive"), r.run.Status)
	}
}

// isoSleepers lists the processes whose command line is exactly "sleep arg".
func isoSleepers(arg string) []int {
	var pids []int
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err == nil && string(b) == "sleep\x00"+arg+"\x00" {
			pids = append(pids, pid)
		}
	}
	return pids
}

// isoEscape starts a run that puts a sleep outside its process tree,
// cancels it, and returns whether that sleep outlived the run. It first
// proves the sleep is visible here, so "gone" cannot mean "never seen".
func isoEscape(t *testing.T, s *Service) (int64, bool) {
	t.Helper()
	n, err := rand.Int(rand.Reader, big.NewInt(99999))
	if err != nil {
		t.Fatal(err)
	}
	arg := strconv.FormatInt(600000+n.Int64(), 10)
	t.Cleanup(func() {
		for _, pid := range isoSleepers(arg) {
			syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	id := isoStart(t, s, "escape.yml", 3, map[string]any{"probe_sleep": arg})
	isoStarted(t, s, id)
	deadline := time.Now().Add(10 * time.Second)
	for len(isoSleepers(arg)) == 0 {
		if time.Now().After(deadline) {
			isoStop(t, s, id)
			t.Fatalf("the escaped sleep %s is not visible in /proc; cannot tell if it survives", arg)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if run := isoStop(t, s, id); run.Status != StatusCancelled {
		t.Errorf("escape run %d ended %s, want cancelled: %s", id, run.Status, run.Message)
	}
	deadline = time.Now().Add(5 * time.Second)
	for len(isoSleepers(arg)) > 0 && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	return id, len(isoSleepers(arg)) > 0
}

func isoShow(t *testing.T, id int64, props ...string) string {
	t.Helper()
	args := []string{"--system", "--no-pager", "show", fmt.Sprintf("mangest-run@%d.service", id)}
	for _, p := range props {
		args = append(args, "-p", p)
	}
	out, err := exec.Command("/usr/bin/systemctl", args...).Output()
	if err != nil {
		t.Fatalf("systemctl show: %v", err)
	}
	return string(out)
}

func isoExecution(t *testing.T, s *Service, id int64) Execution {
	t.Helper()
	ev, err := s.Evidence(t.Context(), id)
	if err != nil || ev.Execution == nil {
		t.Fatalf("evidence of run %d: %v (execution %s)", id, err, ev.Execution)
	}
	var e Execution
	if err := json.Unmarshal(ev.Execution, &e); err != nil {
		t.Fatal(err)
	}
	return e
}

// TestIsolationOffControlLeaks is the RED half: with --runner-isolation off
// and no backend, every probe must reach its canary. A probe that does not
// leak here proves nothing in TestIsolationRequiredBlocks.
func TestIsolationOffControlLeaks(t *testing.T) {
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		isoMissing(t, "ansible-playbook is not on PATH")
	}
	data := os.Getenv("MANGEST_TEST_DATA")
	if data == "" {
		data = t.TempDir()
	}
	s := isoService(t, data, sandbox.ModeOff, nil)
	r := isoProbeAll(t, s, data)
	t.Run("positive artifact", func(t *testing.T) { isoPositive(t, r) })
	for _, c := range isoCases {
		t.Run(c.name+" leaks", func(t *testing.T) {
			if c.name == "service config" && !r.envOK {
				t.Skip("/etc/mangest/ci-canary-33 is not readable by this user, so off cannot show a leak")
			}
			if !c.leaked(r) {
				t.Errorf("off did not leak: the probe is broken and its required twin proves nothing")
			}
		})
	}
	t.Run("escape after cancel leaks", func(t *testing.T) {
		if _, survived := isoEscape(t, s); !survived {
			t.Error("the escaped sleep did not outlive the off run")
		}
	})
	t.Run("evidence", func(t *testing.T) {
		e := isoExecution(t, s, r.id)
		if e.Isolation.Sandbox != "none" || e.Isolation.Mode != sandbox.ModeOff || e.Isolation.OSUser != "mangest" || e.Isolation.Network != "not_restricted" {
			t.Errorf("off evidence %+v", e.Isolation)
		}
	})
}

// TestIsolationRequiredBlocks is the GREEN half: the same probes through
// Service.Start with mode required and the installed systemd unit.
func TestIsolationRequiredBlocks(t *testing.T) {
	data, sd := isoSystemd(t)
	s := isoService(t, data, sandbox.ModeRequired, sd)
	r := isoProbeAll(t, s, data)
	t.Run("positive artifact", func(t *testing.T) { isoPositive(t, r) })
	for _, c := range isoCases {
		t.Run(c.name+" blocked", func(t *testing.T) {
			if c.leaked(r) {
				t.Errorf("the run reached the canary inside the unit")
			}
		})
	}
	t.Run("escape after cancel blocked", func(t *testing.T) {
		id, survived := isoEscape(t, s)
		if survived {
			t.Error("the escaped sleep outlived the unit")
		}
		if got := isoShow(t, id, "ActiveState", "SubState"); !strings.Contains(got, "ActiveState=inactive") {
			t.Errorf("unit after cancel: %s", got)
		}
	})
	// Gap: 169.254.169.254 is not contacted, so this asserts what systemd
	// applied to the unit, not that a packet was dropped.
	t.Run("link-local and loopback denied by unit", func(t *testing.T) {
		got := isoShow(t, r.id, "IPAddressDeny", "DynamicUser")
		for _, want := range []string{"127.0.0.0/8", "::1/128", "169.254.0.0/16", "fe80::/64", "fd00:ec2::254/128", "DynamicUser=yes"} {
			if !strings.Contains(got, want) {
				t.Errorf("unit properties lack %q:\n%s", want, got)
			}
		}
	})
	t.Run("evidence", func(t *testing.T) {
		e := isoExecution(t, s, r.id)
		i := e.Isolation
		template, err := exec.Command("/usr/bin/systemctl", "--no-pager", "cat", "mangest-run@.service").Output()
		if err != nil {
			t.Fatal(err)
		}
		if e.V != 2 || i.Sandbox != "systemd" || i.Mode != sandbox.ModeRequired || i.OSUser != "dynamic" || i.UID == nil || strconv.Itoa(*i.UID) != r.str("uid") || *i.UID == os.Geteuid() || i.Unit != fmt.Sprintf("mangest-run@%d.service", r.id) || len(i.InvocationID) != 32 || i.InvocationID != r.invocation || i.TemplateSHA256 != fmt.Sprintf("%x", sha256.Sum256(template)) || i.Network != "loopback_and_metadata_denied" || len(e.EnvironmentPassed) != 0 {
			t.Errorf("required evidence %+v, environment %q", i, e.EnvironmentPassed)
		}
		for key, want := range map[string]string{"DynamicUser": "yes", "ProtectSystem": "strict", "NoNewPrivileges": "yes", "KillMode": "control-group", "MemoryMax": "805306368", "TasksMax": "256"} {
			if i.Properties[key] != want {
				t.Errorf("%s = %q, want %q", key, i.Properties[key], want)
			}
		}
		for _, want := range []string{"127.0.0.0/8", "::1/128", "169.254.0.0/16", "fe80::/64", "fd00:ec2::254/128"} {
			if !strings.Contains(i.Properties["IPAddressDeny"], want) {
				t.Errorf("missing denial for %s", want)
			}
		}
	})
}
