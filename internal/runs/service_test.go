package runs

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"mangest/internal/ansible"
	"mangest/internal/ansible/ansibletest"
	"mangest/internal/repos"
	"mangest/internal/repos/repotest"
	"mangest/internal/servers"
	"mangest/internal/store"
)

// testFiles are added to examples/sample-repo to make the repository the
// tests run. Its ansible.cfg asks for everything mangest must override,
// and sets a roles path mangest must keep.
var testFiles = map[string]string{
	"ansible.cfg": `[defaults]
stdout_callback = json
nocolor = False
force_color = True
host_key_checking = False
retry_files_enabled = True
roles_path = ./shared-roles
check_mode_markers = False
display_args_to_stdout = True
display_ok_hosts = False
display_skipped_hosts = False

[inventory]
host_pattern_mismatch = ignore
`,
	"shared-roles/hello/tasks/main.yml": `- name: Say hello from the repository's roles path
  ansible.builtin.copy:
    content: "hello from the role\n"
    dest: "{{ mangest_artifacts_dir }}/role.txt"
`,
	"shared-roles/forced/tasks/main.yml": `- name: Write only in a real run
  ansible.builtin.copy:
    content: "real\n"
    dest: "{{ mangest_artifacts_dir }}/real.txt"
- name: Write even in a dry run
  ansible.builtin.copy:
    content: "forced\n"
    dest: "{{ mangest_artifacts_dir }}/forced.txt"
  check_mode: false
`,
	"playbooks/not-dry.yml": `- name: Switch dry-run mode off for some tasks
  hosts: all
  gather_facts: false
  roles:
    - forced
  tasks:
    - name: Stay dry
      ansible.builtin.copy:
        content: "dry\n"
        dest: "{{ mangest_artifacts_dir }}/dry.txt"
    - name: Say ok for real
      ansible.builtin.debug:
        msg: an ok result, which the repository's ansible.cfg would not show
      check_mode: false
    - name: Looks dry [CHECK MODE]
      ansible.builtin.copy:
        content: "looks dry\n"
        dest: "{{ mangest_artifacts_dir }}/looks-dry.txt"
      check_mode: false
    - name: Write even in a dry run
      ansible.builtin.copy:
        content: "again\n"
        dest: "{{ mangest_artifacts_dir }}/again.txt"
      check_mode: false
`,
	"playbooks/role.yml": `- name: Use a role from the roles path in ansible.cfg
  hosts: all
  gather_facts: false
  roles:
    - hello
`,
	"playbooks/fail.yml": `- name: Fail on purpose
  hosts: all
  gather_facts: false
  tasks:
    - name: Fail
      ansible.builtin.fail:
        msg: failing on purpose
`,
	"playbooks/unknown-module.yml": `- name: Use a module that does not exist
  hosts: all
  gather_facts: false
  tasks:
    - name: No such module
      no_such.collection.module_here:
        x: 1
`,
	"playbooks/write-beside.yml": `- name: Write files beside the playbook
  hosts: all
  gather_facts: false
  tasks:
    - name: Write a new file beside the playbook
      ansible.builtin.copy:
        content: "written by the playbook\n"
        dest: "{{ playbook_dir }}/written.txt"
    - name: Change a file of the repository
      ansible.builtin.copy:
        content: "changed by the playbook\n"
        dest: "{{ playbook_dir }}/../README.md"
`,
	"playbooks/arguments.yml": `- name: Write the arguments into artifacts
  hosts: all
  gather_facts: false
  tasks:
    - name: Write them
      ansible.builtin.copy:
        content: "greeting={{ greeting }} next={{ count + 1 }} big={{ big }} run={{ mangest_run_id }}\n"
        dest: "{{ mangest_artifacts_dir }}/arguments.txt"
    - name: Write the object argument as JSON
      ansible.builtin.copy:
        content: "{{ options | default({}) | to_json }}"
        dest: "{{ mangest_artifacts_dir }}/options.json"
`,
	// Only an import: a scan sees no hosts value in this file.
	"playbooks/import-web.yml": `- name: Bring in the web play
  ansible.builtin.import_playbook: web-only.yml
`,
}

// newSource makes a git repository holding examples/sample-repo and
// testFiles, changed by prepare when it is not nil, and returns its folder.
func newSource(t *testing.T, prepare func(dir string) error) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "source")
	sample := filepath.Join("..", "..", "examples", "sample-repo")
	err := filepath.WalkDir(sample, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(sample, p)
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return writeFile(filepath.Join(dir, rel), string(b))
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range testFiles {
		if err := writeFile(filepath.Join(dir, filepath.FromSlash(name)), content); err != nil {
			t.Fatal(err)
		}
	}
	if prepare != nil {
		if err := prepare(dir); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"init", "--quiet", "--initial-branch=main"},
		{"add", "--all"},
		{"commit", "--quiet", "--message", "sample"},
	} {
		if _, err := repotest.Run(dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func writeFile(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0o644)
}

type fixture struct {
	svc   *Service
	repos *repos.Service
	db    *store.Store
	data  string
	repo  repos.Repository
	scan  repos.Scan
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	return newFixtureFrom(t, nil)
}

// newFixtureFrom is newFixture with the repository changed by prepare.
func newFixtureFrom(t *testing.T, prepare func(dir string) error) fixture {
	t.Helper()
	ctx := context.Background()
	data := t.TempDir()
	st, err := store.Open(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	rs, err := repos.New(st.DB(), repos.Config{DataDir: data})
	if err != nil {
		t.Fatal(err)
	}
	repo, err := rs.Connect(ctx, 1, repos.Input{Name: repos.Some("ops"), URL: repos.Some(newSource(t, prepare))})
	if err != nil {
		t.Fatal(err)
	}
	sc, err := rs.Scan(ctx, repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := New(st.DB(), Config{DataDir: data, KnownHostsFile: filepath.Join(data, "known_hosts"), Source: rs})
	if err != nil {
		t.Fatal(err)
	}
	// A run claims its servers only while they are recorded. Tests choose
	// servers by id from 1 to 9 under names of their own, so each id is
	// recorded here under a name no test uses.
	for id := 1; id <= 9; id++ {
		if _, err := st.DB().ExecContext(ctx, `INSERT INTO servers (id, project_id, environment_id, name, connection, created_at, test_json)
			VALUES (?, ?, ?, ?, 'local', '2026-12-06T00:00:00Z', 'null')`, id, store.DefaultProjectID, store.DefaultEnvironmentID,
			fmt.Sprintf("recorded-%d", id)); err != nil {
			t.Fatal(err)
		}
	}
	// Runs after st.Close is registered, so it runs first: no run outlives
	// its database.
	t.Cleanup(svc.wg.Wait)
	return fixture{svc: svc, repos: rs, db: st, data: data, repo: repo, scan: sc}
}

func local(id int64, name string, groups ...string) servers.Server {
	if groups == nil {
		groups = []string{}
	}
	return servers.Server{ID: id, Name: name, Connection: servers.ConnectionLocal, Groups: groups}
}

// request is a run of playbook, as the API would make it from a scan.
func (f fixture) request(t *testing.T, playbook string, args string, chosen ...servers.Server) Request {
	t.Helper()
	req := Request{RepositoryID: f.repo.ID, Playbook: playbook, Servers: chosen,
		Arguments: json.RawMessage(args), Commit: f.scan.Commit}
	found := false
	for _, pb := range f.scan.Playbooks {
		if pb.Path == playbook {
			found = true
			for _, play := range pb.Plays {
				req.PlaybookHosts = append(req.PlaybookHosts, play.Hosts)
			}
		}
	}
	if !found {
		t.Fatalf("the scan has no playbook %s", playbook)
	}
	return req
}

// run starts req and waits for the run to end.
func (f fixture) run(t *testing.T, req Request) Run {
	t.Helper()
	started, err := f.svc.Start(context.Background(), req)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if started.Status != StatusRunning || started.Reason != nil || started.FinishedAt != nil ||
		started.ExitCode != nil || started.Message != "" || len(started.Results) != 0 {
		t.Errorf("started run %+v, want it running with no outcome", started)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	run, err := f.svc.Wait(ctx, started.ID)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(f.svc.Dir(run.ID), "src")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the run's src folder is still there: %v", err)
	}
	if run.FinishedAt == nil || run.FinishedAt.Before(run.StartedAt) {
		t.Errorf("finished at %v, started at %v", run.FinishedAt, run.StartedAt)
	}
	if run.Commit != f.scan.Commit || run.RepositoryID != f.repo.ID || run.Playbook != req.Playbook {
		t.Errorf("run %+v, want commit %s of repository %d", run, f.scan.Commit, f.repo.ID)
	}
	if !regexp.MustCompile(`^2\.\d+\.\d+`).MatchString(run.AnsibleVersion) {
		t.Errorf("ansible version %q", run.AnsibleVersion)
	}
	return run
}

func (f fixture) output(t *testing.T, id int64) string {
	t.Helper()
	b, err := os.ReadFile(f.svc.OutputPath(id))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func wantOutcome(t *testing.T, run Run, status, reason string, exit int) {
	t.Helper()
	gotReason := ""
	if run.Reason != nil {
		gotReason = *run.Reason
	}
	if run.Status != status || gotReason != reason {
		t.Errorf("run ended %s (%s): %s; want %s (%s)", run.Status, gotReason, run.Message, status, reason)
	}
	if run.ExitCode == nil || *run.ExitCode != exit {
		t.Errorf("exit code %v, want %d", run.ExitCode, exit)
	}
	if run.Message == "" {
		t.Error("the run has no message")
	}
}

func wantResults(t *testing.T, run Run, want ...Result) {
	t.Helper()
	if !slices.Equal(run.Results, want) {
		t.Errorf("results\n%+v\nwant\n%+v", run.Results, want)
	}
	ids := make([]int64, len(want))
	for i, r := range want {
		ids[i] = r.ServerID
	}
	if !slices.Equal(run.ServerIDs, ids) {
		t.Errorf("server ids %v, want %v", run.ServerIDs, ids)
	}
}

// Acceptance: a run of playbooks/fetch-file.yml leaves the fetched file in
// artifacts/ and ends succeeded. The repository's ansible.cfg asks for
// JSON output in colour; the output is still plain text with a summary.
func TestFetchFileSucceeds(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	source := filepath.Join(t.TempDir(), "report.txt")
	if err := os.WriteFile(source, []byte("the report\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	args := fmt.Sprintf(`{"source_path": %q}`, source)
	run := f.run(t, f.request(t, "playbooks/fetch-file.yml", args, local(7, "this-mac", "db")))

	wantOutcome(t, run, StatusSucceeded, "", 0)
	if !strings.Contains(run.Message, "this-mac") {
		t.Errorf("message %q does not name the server", run.Message)
	}
	wantResults(t, run, Result{ServerID: 7, ServerName: "this-mac", Status: ResultChanged,
		Counts: ansible.Counts{OK: 2, Changed: 1}})
	got, err := os.ReadFile(filepath.Join(f.svc.ArtifactsDir(run.ID), "report.txt"))
	if err != nil || string(got) != "the report\n" {
		t.Errorf("artifact: %q, %v", got, err)
	}
	if string(run.Arguments) != fmt.Sprintf(`{"source_path":%q}`, source) || run.StartedBy != "admin" ||
		run.TimeoutSeconds != DefaultTimeoutSeconds || run.DryRun || run.UsedLastCommit ||
		len(run.Tags) != 0 || len(run.SkipTags) != 0 || len(run.Notes) != 0 {
		t.Errorf("recorded run %+v", run)
	}

	out := f.output(t, run.ID)
	for _, want := range []string{"PLAY [Fetch a file]", "TASK [Fetch the file into the run's artifacts folder]", "PLAY RECAP"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "\x1b[") || strings.Contains(out, `"plays"`) {
		t.Errorf("output is not plain text:\n%q", out)
	}

	// The run folder holds what it should, and the run's JSON has
	// the contract's field names.
	for _, name := range []string{"inventory.json", "args.json", "output.log", "artifacts"} {
		if _, err := os.Stat(filepath.Join(f.svc.Dir(run.ID), name)); err != nil {
			t.Error(err)
		}
	}
	b, err := json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"id", "project_id", "repository_id", "playbook", "server_ids", "arguments", "dry_run", "show_diff", "tags",
		"skip_tags", "timeout_seconds", "status", "reason", "message", "notes", "commit", "used_last_commit",
		"ansible_version", "started_by", "started_by_user_id", "inventory_path", "confirmed_protected",
		"started_at", "finished_at", "exit_code", "ran_for_real", "results",
		"task_id", "task_name", "task_version", "inventory_repository_id", "inventory_commit"} {
		if _, ok := fields[name]; !ok {
			t.Errorf("run JSON lacks %s: %s", name, b)
		}
	}
	if len(fields) != 32 {
		t.Errorf("run JSON has %d fields, want 32: %s", len(fields), b)
	}
	if !strings.Contains(string(b), `"ran_for_real":[]`) {
		t.Errorf("ran_for_real is not [] for a run that is not a dry run: %s", b)
	}
	if !strings.Contains(string(b), `"started_at":"`+run.StartedAt.Format(time.RFC3339)+`"`) || !strings.HasSuffix(run.StartedAt.Format(time.RFC3339), "Z") {
		t.Errorf("started_at is not RFC 3339 in UTC: %s", b)
	}
}

// Acceptance: playbooks/web-only.yml against a server that is not in web
// ends failed with reason no_servers_targeted, and its message names web
// and the server's groups.
func TestWebOnlyWithNoServerInWeb(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	run := f.run(t, f.request(t, "playbooks/web-only.yml", "", local(3, "this-mac", "db", "monitoring")))
	wantOutcome(t, run, StatusFailed, ReasonNoServersTargeted, 0)
	for _, want := range []string{"web", "db", "monitoring", "this-mac"} {
		if !strings.Contains(run.Message, want) {
			t.Errorf("message %q does not name %s", run.Message, want)
		}
	}
	wantResults(t, run, Result{ServerID: 3, ServerName: "this-mac", Status: ResultNotTargeted})
}

// Acceptance: with two servers where one is in web, the run ends succeeded
// and the other server's result is not_targeted.
func TestWebOnlyWithOneServerInWeb(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	run := f.run(t, f.request(t, "playbooks/web-only.yml", "",
		local(5, "db-1", "db"), local(2, "web-1", "web")))
	wantOutcome(t, run, StatusSucceeded, "", 0)
	wantResults(t, run,
		Result{ServerID: 5, ServerName: "db-1", Status: ResultNotTargeted},
		Result{ServerID: 2, ServerName: "web-1", Status: ResultOK, Counts: ansible.Counts{OK: 1}})
	// What a restart would read: the second server, by position only.
	if b, err := os.ReadFile(filepath.Join(f.svc.Dir(run.ID), summaryFile)); err != nil ||
		string(b) != `[{"position":1,"counts":{"ok":1,"changed":0,"unreachable":0,"failed":0,"skipped":0,"rescued":0,"ignored":0}}]` {
		t.Errorf("summary %s (%v)", b, err)
	}
}

// Acceptance: a failing task ends failed with reason server_failed.
func TestFailingTask(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	run := f.run(t, f.request(t, "playbooks/fail.yml", "", local(1, "this-mac")))
	wantOutcome(t, run, StatusFailed, ReasonServerFailed, 2)
	if !strings.Contains(run.Message, "this-mac") {
		t.Errorf("message %q does not name the server", run.Message)
	}
	wantResults(t, run, Result{ServerID: 1, ServerName: "this-mac", Status: ResultFailed,
		Counts: ansible.Counts{Failed: 1}})
}

// Acceptance: an unknown module ends failed with reason ansible_error.
func TestUnknownModule(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	run := f.run(t, f.request(t, "playbooks/unknown-module.yml", "", local(1, "this-mac")))
	wantOutcome(t, run, StatusFailed, ReasonAnsibleError, 4)
	wantResults(t, run, Result{ServerID: 1, ServerName: "this-mac", Status: ResultNotTargeted})
	if out := f.output(t, run.ID); !strings.Contains(out, "no_such.collection.module_here") {
		t.Errorf("output does not say what went wrong:\n%s", out)
	}
}

// snapshot describes every file, folder and link under dir, .git included.
func snapshot(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			fmt.Fprintf(&b, "%s/ %v\n", rel, info.Mode())
		case info.Mode()&fs.ModeSymlink != 0:
			target, _ := os.Readlink(p)
			fmt.Fprintf(&b, "%s -> %s\n", rel, target)
		default:
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			fmt.Fprintf(&b, "%s %v %x\n", rel, info.Mode(), sha256.Sum256(data))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// Acceptance: a playbook that writes a file beside itself leaves the
// repository checkout unchanged.
func TestPlaybookWritingBesideItselfLeavesTheCheckout(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	checkout := f.repos.CheckoutDir(f.repo.ID)
	before := snapshot(t, checkout)
	run := f.run(t, f.request(t, "playbooks/write-beside.yml", "", local(1, "this-mac")))
	wantOutcome(t, run, StatusSucceeded, "", 0)
	wantResults(t, run, Result{ServerID: 1, ServerName: "this-mac", Status: ResultChanged,
		Counts: ansible.Counts{OK: 2, Changed: 2}})
	if after := snapshot(t, checkout); after != before {
		t.Errorf("the checkout changed:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	status, err := repotest.Run(checkout, "status", "--porcelain", "--ignored", "--untracked-files=all")
	if err != nil || status != "" {
		t.Errorf("checkout status %q, %v", status, err)
	}
}

// The repository's ansible.cfg stays in effect: its roles path finds the
// role. Its output, colour, host-key and retry-file settings are
// overridden.
func TestRepositoryConfigStaysInEffect(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	run := f.run(t, f.request(t, "playbooks/role.yml", "", local(1, "this-mac")))
	wantOutcome(t, run, StatusSucceeded, "", 0)
	got, err := os.ReadFile(filepath.Join(f.svc.ArtifactsDir(run.ID), "role.txt"))
	if err != nil || string(got) != "hello from the role\n" {
		t.Errorf("the role did not run: %q, %v\n%s", got, err, f.output(t, run.ID))
	}
	if out := f.output(t, run.ID); strings.Contains(out, "\x1b[") || !strings.Contains(out, "PLAY RECAP") {
		t.Errorf("output is not plain text:\n%q", out)
	}
}

// Arguments reach the playbook as given: text is never evaluated as a
// template, and numbers keep every digit. mangest_run_id is the run's id.
func TestArgumentsReachThePlaybookAsGiven(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	// An object near Ansible's own markers, beside ordinary strings.
	options := `{"{{ 6 * 7 }}": "{{ lookup('pipe', 'echo evaluated') }}", "__ansible_other": {"_ansible_unsafe": "near"},
		"list": ["{% raw %}", 1.5, true, null, {"k": "{{ 1 + 1 }}"}]}`
	run := f.run(t, f.request(t, "playbooks/arguments.yml",
		`{"greeting": "{{ lookup('pipe', 'echo evaluated') }}", "count": 41, "big": 123456789012345678901234567890,
		"options": `+options+`}`,
		local(1, "this-mac")))
	wantOutcome(t, run, StatusSucceeded, "", 0)
	got, err := os.ReadFile(filepath.Join(f.svc.ArtifactsDir(run.ID), "arguments.txt"))
	want := fmt.Sprintf("greeting={{ lookup('pipe', 'echo evaluated') }} next=42 big=123456789012345678901234567890 run=%d\n", run.ID)
	if err != nil || string(got) != want {
		t.Errorf("arguments.txt %q, %v; want %q", got, err, want)
	}
	gotOptions, err := os.ReadFile(filepath.Join(f.svc.ArtifactsDir(run.ID), "options.json"))
	if err != nil {
		t.Fatal(err)
	}
	var gotValue, wantValue any
	if err := json.Unmarshal(gotOptions, &gotValue); err != nil {
		t.Fatalf("options.json: %v\n%s", err, gotOptions)
	}
	if err := json.Unmarshal([]byte(options), &wantValue); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotValue, wantValue) {
		t.Errorf("the playbook got options\n%s\nwant\n%s", gotOptions, options)
	}
}

// Acceptance: args.json is the only place the arguments appear. A
// stand-in ansible-playbook records its command line, and only whether each
// argument canary is in its environment: the environment itself, which may
// hold anything this machine has, is never written down or printed.
func TestArgumentsAreOnlyInArgsJSON(t *testing.T) {
	f := newFixture(t)
	canaries := []string{"canary-path-q7x4", "canary-text-q7x4", "907134713", "canary-deep-q7x4",
		"canary_source_path_q7x4", "canary_token_like_q7x4"}
	record := filepath.Join(t.TempDir(), "record")
	ansibletest.StandIn(t, "ansible-playbook", `#!/bin/sh
if [ "$1" = "--version" ]; then
  echo "ansible-playbook [core 2.99.1]"
  exit 0
fi
for a in "$@"; do printf 'arg=%s\n' "$a"; done > `+ansibletest.Quote(record)+`
for c in `+strings.Join(canaries, " ")+`; do
  if env | grep -qF -e "$c"; then printf 'env-has=%s\n' "$c"; fi
done >> `+ansibletest.Quote(record)+`
echo "PLAY RECAP *****"
echo "web-1                      : ok=1    changed=0    unreachable=0    failed=0    skipped=0    rescued=0    ignored=0   "
echo
`)
	req := f.request(t, "playbooks/fetch-file.yml",
		`{"canary_source_path_q7x4": "/srv/canary-path-q7x4", "canary_token_like_q7x4": "canary-text-q7x4", "n": 907134713,
		"list": [{"deep": "canary-deep-q7x4"}]}`,
		local(1, "web-1", "web"))
	req.Tags = []string{"fetch"}
	req.SkipTags = []string{"slow"}
	run := f.run(t, req)
	if run.AnsibleVersion != "2.99.1" {
		t.Errorf("ansible version %q", run.AnsibleVersion)
	}
	wantOutcome(t, run, StatusSucceeded, "", 0)

	b, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	recorded := string(b)
	for _, c := range canaries {
		if strings.Contains(recorded, c) {
			t.Errorf("%s is on ansible-playbook's command line or in its environment:\n%s", c, recorded)
		}
	}
	var args []string
	for _, line := range strings.Split(recorded, "\n") {
		if a, ok := strings.CutPrefix(line, "arg="); ok {
			args = append(args, a)
		}
	}
	dir := f.svc.Dir(run.ID)
	want := []string{"--inventory", filepath.Join(dir, "inventory.json"), "--extra-vars", "@" + filepath.Join(dir, "args.json"),
		"--tags=fetch", "--skip-tags=slow", "--", filepath.Join("playbooks", "fetch-file.yml")}
	if !slices.Equal(args, want) {
		t.Errorf("command line %q, want %q", args, want)
	}

	argsJSON, err := os.ReadFile(filepath.Join(dir, "args.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, needle := range slices.Concat(canaries, []string{`"mangest_artifacts_dir"`, f.svc.ArtifactsDir(run.ID),
		`"mangest_run_id": ` + fmt.Sprint(run.ID)}) {
		if !strings.Contains(string(argsJSON), needle) {
			t.Errorf("args.json lacks %s:\n%s", needle, argsJSON)
		}
	}
	inventory, err := os.ReadFile(filepath.Join(dir, "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(inventory), "canary") {
		t.Errorf("the inventory holds an argument:\n%s", inventory)
	}
	if info, err := os.Stat(filepath.Join(dir, "args.json")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("args.json mode %v, %v", info.Mode(), err)
	}
}

func TestStartWithoutAnsibleRecordsNothing(t *testing.T) {
	f := newFixture(t)
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	// git stays on PATH for the export; ansible-playbook does not.
	bin := t.TempDir()
	if err := os.Symlink(gitPath, filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	_, err = f.svc.Start(context.Background(), f.request(t, "playbooks/ping.yml", "", local(1, "this-mac")))
	if !errors.Is(err, ansible.ErrPlaybookNotInstalled) {
		t.Errorf("Start: %v, want ErrPlaybookNotInstalled", err)
	}
	var n int
	if err := f.db.DB().QueryRow(`SELECT COUNT(*) FROM runs`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d runs recorded, %v", n, err)
	}
	if entries, _ := os.ReadDir(filepath.Join(f.data, "runs")); len(entries) != 0 {
		t.Errorf("the runs folder holds %d entries", len(entries))
	}
}

func TestStartRefusesAnInvalidRequest(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for _, args := range []string{
		`{"ansible_host": "elsewhere"}`,
		// Ansible's JSON reader would take these for its own markers.
		`{"plain": "text", "options": {"nested": [{"__ansible_unsafe": "x"}]}}`,
		`{"options": {"__ansible_vault": "x", "other": 1}}`,
		// Ansible would read these as YAML, every string a template.
		`{"deep": ` + strings.Repeat("[", ansible.MaxVarsDepth+1) + strings.Repeat("]", ansible.MaxVarsDepth+1) + `}`,
		`{"big": ` + strings.Repeat("9", 4301) + `}`,
	} {
		req := f.request(t, "playbooks/ping.yml", args, local(1, "this-mac"))
		if _, err := f.svc.Start(context.Background(), req); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("Start with %.80s: %v, want ErrInvalidRequest", args, err)
		}
	}
	var n int
	if err := f.db.DB().QueryRow(`SELECT COUNT(*) FROM runs`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d runs recorded, %v", n, err)
	}
}

// Start returns the run as recorded, running, even when Ansible ends
// before Start returns.
func TestStartReturnsTheRunningRecordWhenAnsibleEndsAtOnce(t *testing.T) {
	f := newFixture(t)
	ansibletest.StandIn(t, "ansible-playbook", `#!/bin/sh
if [ "$1" = "--version" ]; then
  echo "ansible-playbook [core 2.99.1]"
  exit 0
fi
echo "PLAY RECAP *****"
echo "web-1                      : ok=1    changed=0    unreachable=0    failed=0    skipped=0    rescued=0    ignored=0   "
echo
`)
	ended := false
	f.svc.launched = func(id int64) {
		run, err := f.svc.Wait(context.Background(), id)
		ended = err == nil && run.Status == StatusSucceeded
	}
	started, err := f.svc.Start(context.Background(), f.request(t, "playbooks/ping.yml", "", local(1, "web-1")))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !ended {
		t.Fatal("the run had not ended before Start returned")
	}
	if started.Status != StatusRunning || started.Reason != nil || started.FinishedAt != nil ||
		started.ExitCode != nil || started.Message != "" || len(started.Results) != 0 {
		t.Errorf("Start returned %+v, want the run as recorded, running", started)
	}
	if !slices.Equal(started.ServerIDs, []int64{1}) || started.AnsibleVersion != "2.99.1" {
		t.Errorf("Start returned %+v, want server 1 and Ansible 2.99.1", started)
	}
}

// An imported play's hosts pattern is not in the scan, but Ansible names
// it when it matches nothing, and the message names it too.
func TestImportedPlayWithNoServerNamesItsHosts(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	req := f.request(t, "playbooks/import-web.yml", "", local(3, "db-1", "db"))
	if slices.ContainsFunc(req.PlaybookHosts, func(h string) bool { return strings.TrimSpace(h) != "" }) {
		t.Fatalf("the scan gave hosts %q for an import", req.PlaybookHosts)
	}
	run := f.run(t, req)
	wantOutcome(t, run, StatusFailed, ReasonNoServersTargeted, 0)
	for _, want := range []string{"for web", "db-1 is in the group db", "Choose a server in web"} {
		if !strings.Contains(run.Message, want) {
			t.Errorf("message %q does not say %q", run.Message, want)
		}
	}
	wantResults(t, run, Result{ServerID: 3, ServerName: "db-1", Status: ResultNotTargeted})
}

// A playbook or ansible.cfg that is a link leading outside the repository's
// files is not handed to Ansible: the run ends failed before Ansible
// starts. Links that stay inside work as files do.
func TestPlaybookAndConfigMustBeInsideTheRepository(t *testing.T) {
	t.Parallel()
	outside := t.TempDir()
	escape := `- name: Outside the repository
  hosts: all
  gather_facts: false
  tasks:
    - name: Note that it ran
      ansible.builtin.copy:
        content: "escaped\n"
        dest: "{{ mangest_artifacts_dir }}/escaped.txt"
`
	for name, content := range map[string]string{
		"site.yml":        escape,
		"dir/site.yml":    escape,
		"ansible.cfg":     "[defaults]\n",
		"dir/ansible.cfg": "[defaults]\n",
	} {
		if err := writeFile(filepath.Join(outside, filepath.FromSlash(name)), content); err != nil {
			t.Fatal(err)
		}
	}
	link := func(links map[string]string) func(dir string) error {
		return func(dir string) error {
			for name, target := range links {
				p := filepath.Join(dir, filepath.FromSlash(name))
				if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return err
				}
				if err := os.Symlink(target, p); err != nil {
					return err
				}
			}
			return nil
		}
	}
	// The repository's ansible.cfg, moved beside the link to it, so its
	// roles path still works.
	movedConfig := func(dir string) error {
		if err := os.Rename(filepath.Join(dir, "ansible.cfg"), filepath.Join(dir, "real.cfg")); err != nil {
			return err
		}
		return os.Symlink("real.cfg", filepath.Join(dir, "ansible.cfg"))
	}
	for _, tc := range []struct {
		name     string
		prepare  func(dir string) error
		playbook string
		// refused names what the message is about, or is "" when the run
		// works.
		refused string
	}{
		{"playbook linked inside", link(map[string]string{"playbooks/linked.yml": "role.yml"}), "playbooks/linked.yml", ""},
		{"folder linked inside", link(map[string]string{"linked": "playbooks"}), "linked/role.yml", ""},
		{"ansible.cfg linked inside", movedConfig, "playbooks/role.yml", ""},
		{"playbook linked outside", link(map[string]string{"playbooks/outside.yml": filepath.Join(outside, "site.yml")}),
			"playbooks/outside.yml", "playbooks/outside.yml"},
		{"folder linked outside", link(map[string]string{"outside": filepath.Join(outside, "dir")}),
			"outside/site.yml", "outside/site.yml"},
		{"ansible.cfg linked outside", link(map[string]string{"ansible.cfg": filepath.Join(outside, "ansible.cfg")}),
			"playbooks/role.yml", "ansible.cfg"},
		{"ansible.cfg in a folder linked outside", link(map[string]string{"cfg": filepath.Join(outside, "dir"), "ansible.cfg": "cfg/ansible.cfg"}),
			"playbooks/role.yml", "ansible.cfg"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixtureFrom(t, tc.prepare)
			req := Request{RepositoryID: f.repo.ID, Playbook: tc.playbook, Servers: []servers.Server{local(1, "this-mac")},
				Commit: f.scan.Commit}
			if tc.refused == "" {
				run := f.run(t, req)
				wantOutcome(t, run, StatusSucceeded, "", 0)
				if got, err := os.ReadFile(filepath.Join(f.svc.ArtifactsDir(run.ID), "role.txt")); err != nil || string(got) != "hello from the role\n" {
					t.Errorf("the role did not run: %q, %v\n%s", got, err, f.output(t, run.ID))
				}
				return
			}
			run, err := f.svc.Start(context.Background(), req)
			if err == nil {
				t.Error("Start returned no error")
			}
			if run.ID == 0 || run.Status != StatusFailed || run.Reason == nil || *run.Reason != ReasonAnsibleError ||
				run.ExitCode != nil || run.FinishedAt == nil {
				t.Errorf("run %+v, want it failed with ansible_error and no exit code", run)
			}
			if !strings.Contains(run.Message, tc.refused) || !strings.Contains(run.Message, "inside the repository") {
				t.Errorf("message %q does not say %s is not inside the repository", run.Message, tc.refused)
			}
			if _, err := os.Lstat(f.svc.OutputPath(run.ID)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("Ansible was started: output.log %v", err)
			}
			if _, err := os.Lstat(filepath.Join(f.svc.Dir(run.ID), "src")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("src is still there: %v", err)
			}
		})
	}
	if _, err := os.Lstat(filepath.Join(outside, "dir", "escaped.txt")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("something wrote outside the repository: %v", err)
	}
}

// failingSource cannot give a run its files.
type failingSource struct{}

func (failingSource) Export(ctx context.Context, id int64, commit, dest string) error {
	if err := os.Mkdir(dest, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dest, "partial.yml"), nil, 0o600); err != nil {
		return err
	}
	return errors.New("export broke")
}

// A run that is recorded but cannot be prepared ends failed at once, and
// is never left running.
func TestStartThatCannotPrepareEndsTheRun(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	svc, err := New(f.db.DB(), Config{DataDir: f.data, KnownHostsFile: filepath.Join(f.data, "known_hosts"), Source: failingSource{}})
	if err != nil {
		t.Fatal(err)
	}
	run, err := svc.Start(context.Background(), f.request(t, "playbooks/ping.yml", "", local(4, "this-mac")))
	if err == nil || !strings.Contains(err.Error(), "export broke") {
		t.Errorf("Start: %v, want the export's error", err)
	}
	if run.ID == 0 || run.Status != StatusFailed || run.Reason == nil || *run.Reason != ReasonAnsibleError ||
		run.ExitCode != nil || run.FinishedAt == nil || run.Message == "" {
		t.Errorf("run %+v, want it failed with ansible_error, no exit code", run)
	}
	wantResults(t, run, Result{ServerID: 4, ServerName: "this-mac", Status: ResultNotTargeted})
	if _, err := os.Lstat(filepath.Join(svc.Dir(run.ID), "src")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("src is still there: %v", err)
	}
	got, err := svc.Wait(context.Background(), run.ID)
	if err != nil || got.Status != StatusFailed {
		t.Errorf("Wait: %+v, %v", got, err)
	}
}

func TestGetUnknownRun(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if _, err := f.svc.Get(context.Background(), 99); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get: %v, want ErrNotFound", err)
	}
	if _, err := f.svc.Wait(context.Background(), 99); !errors.Is(err, ErrNotFound) {
		t.Errorf("Wait: %v, want ErrNotFound", err)
	}
}
