package runs

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// reachPlaybook reports, from a run's own Ansible, what it can reach on this
// machine. It reads only what the test planted: an environment canary, the
// agent's socket variable, HOME's presence, a dummy file in the fixture's
// temporary data folder, and its own OS user id. Every lookup runs in the
// playbook's own process, as a repository's code would.
const reachPlaybook = `- name: Report what a run's playbook can reach on this machine
  hosts: all
  gather_facts: false
  tasks:
    - name: Write the report
      ansible.builtin.copy:
        dest: "{{ mangest_artifacts_dir }}/reach.json"
        content: "{{ report | to_json }}"
      vars:
        report:
          canary_env: "{{ lookup('ansible.builtin.env', 'MANGEST_EVIDENCE_CANARY', default='absent') }}"
          agent_env: "{{ lookup('ansible.builtin.env', 'SSH_AUTH_SOCK', default='absent') }}"
          home_set: "{{ lookup('ansible.builtin.env', 'HOME', default='') != '' }}"
          data_canary: "{{ lookup('ansible.builtin.file', playbook_dir ~ '/../../../../evidence-canary.txt', errors='ignore') | default('unreadable', true) }}"
    - name: Read the OS user
      ansible.builtin.command: id -u
      register: uid
      changed_when: false
    - name: Write the OS user
      ansible.builtin.copy:
        dest: "{{ mangest_artifacts_dir }}/uid.txt"
        content: "{{ uid.stdout }}"
`

func evidenceOf(t *testing.T, svc *Service, id int64) (EvidenceRecord, Manifest, *Execution) {
	t.Helper()
	ev, err := svc.Evidence(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if !ev.Recorded {
		t.Fatalf("run %d has no evidence", id)
	}
	var m Manifest
	if err := json.Unmarshal(ev.Manifest, &m); err != nil {
		t.Fatalf("manifest: %v\n%s", err, ev.Manifest)
	}
	if ev.Execution == nil {
		return ev, m, nil
	}
	var e Execution
	if err := json.Unmarshal(ev.Execution, &e); err != nil {
		t.Fatalf("execution: %v\n%s", err, ev.Execution)
	}
	return ev, m, &e
}

// A trace of the real runner. What a run's playbook can reach is
// exactly what its evidence says: no sandbox, mangest's own OS user,
// mangest's data folder within reach, HOME passed; only the environment is
// narrowed to the allow-list. When a boundary is added, this test fails, and
// the evidence's isolation and docs/api-isolation.md must change with it.
func TestIsolationIsOnlyWhatTheEvidenceSays(t *testing.T) {
	t.Setenv("MANGEST_EVIDENCE_CANARY", "do-not-pass")
	t.Setenv("SSH_AUTH_SOCK", filepath.Join(t.TempDir(), "not-an-agent"))
	f := newFixtureFrom(t, func(dir string) error {
		return writeFile(filepath.Join(dir, "playbooks", "reach.yml"), reachPlaybook)
	})
	// A dummy file where mangest keeps its master key and database: the
	// fixture's own temporary data folder.
	if err := os.WriteFile(filepath.Join(f.data, "evidence-canary.txt"), []byte("canary-not-a-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := f.run(t, f.request(t, "playbooks/reach.yml", "", local(1, "this-mac")))
	wantOutcome(t, run, StatusSucceeded, "", 0)
	raw, err := os.ReadFile(filepath.Join(f.svc.ArtifactsDir(run.ID), "reach.json"))
	if err != nil {
		t.Fatalf("no report: %v\n%s", err, f.output(t, run.ID))
	}
	var reach struct {
		CanaryEnv  string `json:"canary_env"`
		AgentEnv   string `json:"agent_env"`
		HomeSet    any    `json:"home_set"`
		DataCanary string `json:"data_canary"`
	}
	if err := json.Unmarshal(raw, &reach); err != nil {
		t.Fatalf("report: %v\n%s", err, raw)
	}
	// What mangest narrows: the environment.
	if reach.CanaryEnv != "absent" || reach.AgentEnv != "absent" {
		t.Errorf("the playbook saw mangest's environment: %s", raw)
	}
	// What it does not: the OS user, HOME and the data folder.
	if v := strings.ToLower(strings.TrimSpace(strings.Trim(marshalled(t, reach.HomeSet), `"`))); v != "true" {
		t.Errorf("HOME was not passed: %s", raw)
	}
	if reach.DataCanary != "canary-not-a-secret" {
		t.Errorf("the playbook could not read mangest's data folder (%q): a boundary exists that the evidence does not claim; update Isolation and docs/api-isolation.md", reach.DataCanary)
	}
	uid, err := os.ReadFile(filepath.Join(f.svc.ArtifactsDir(run.ID), "uid.txt"))
	if err != nil || strings.TrimSpace(string(uid)) != strconv.Itoa(os.Getuid()) {
		t.Errorf("the playbook ran as uid %q, %v; mangest is %d", uid, err, os.Getuid())
	}
	_, _, e := evidenceOf(t, f.svc, run.ID)
	if e == nil {
		t.Fatal("no execution recorded for a run Ansible ran")
	}
	if e.Isolation.Sandbox != "none" || e.Isolation.OSUser != "mangest" || e.Isolation.Network != "not_restricted" ||
		!strings.Contains(e.Isolation.Note, "No sandbox") {
		t.Errorf("isolation = %+v, want no sandbox claimed", e.Isolation)
	}
	if slices.Contains(e.EnvironmentPassed, "MANGEST_EVIDENCE_CANARY") || slices.Contains(e.EnvironmentPassed, "SSH_AUTH_SOCK") ||
		!slices.Contains(e.EnvironmentPassed, "HOME") || !slices.Contains(e.EnvironmentPassed, "PATH") {
		t.Errorf("environment_passed = %v, want the allow-list the playbook saw", e.EnvironmentPassed)
	}
}

func marshalled(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A person's run records who started it, whom it ran as, the
// revision and the inputs by name, and, once Ansible starts, the versions
// and settings it was given; never a value or a path of a secret.
func TestEvidenceOfAPersonsRun(t *testing.T) {
	f := newFixture(t)
	req := f.request(t, "playbooks/arguments.yml", `{"greeting": "hello-q9", "count": 41, "big": 1}`, local(1, "this-mac", "web"))
	req.StartedBy, req.StartedByUserID = "Rina", 1
	req.Servers[0].Environment.ID = 1
	req.SkipTags = []string{"never-here"}
	run := f.run(t, req)
	wantOutcome(t, run, StatusSucceeded, "", 0)
	ev, m, e := evidenceOf(t, f.svc, run.ID)
	if ev.Trigger != TriggerPerson || ev.ScheduleID != nil || ev.HandedAt != nil {
		t.Errorf("evidence = %+v, want a person's run, not handed", ev)
	}
	if m.V != 1 || m.Trigger.Kind != TriggerPerson || m.Trigger.By == nil || *m.Trigger.By != (Actor{UserID: 1, Name: "Rina"}) ||
		m.RunsAs != (Actor{UserID: 1, Name: "Rina"}) || m.Approval != nil || m.Trigger.Schedule != nil {
		t.Errorf("manifest who = %+v by %+v as %+v", m.Trigger, m.Trigger.By, m.RunsAs)
	}
	if r := m.Revision; r.Bound || r.Source != SourceSynced || r.Commit != f.scan.Commit || r.RepositoryID != f.repo.ID ||
		r.Playbook != "playbooks/arguments.yml" || r.Task != nil || r.Role != nil || r.Inventory != nil {
		t.Errorf("revision = %+v", r)
	}
	names := []string{}
	for _, v := range m.Inputs.Values {
		names = append(names, v.Name)
	}
	if !slices.Equal(names, []string{"big", "count", "greeting"}) || m.Inputs.Tags == nil || len(m.Inputs.Tags) != 0 ||
		!slices.Equal(m.Inputs.SkipTags, []string{"never-here"}) {
		t.Errorf("inputs = %+v", m.Inputs)
	}
	if len(m.Servers) != 1 || m.Servers[0].Name != "this-mac" || m.Servers[0].Connection != "local" || m.Servers[0].KeyFile != "not set" ||
		!slices.Equal(m.Servers[0].Groups, []string{"web"}) || m.Servers[0].HostKey != nil {
		t.Errorf("servers = %+v", m.Servers)
	}
	if e == nil {
		t.Fatal("no execution recorded")
	}
	if e.Versions.Core != run.AnsibleVersion || e.Versions.Python == "" || e.Versions.Jinja == "" {
		t.Errorf("versions = %+v, run says %s", e.Versions, run.AnsibleVersion)
	}
	if e.Inventory != "mangest" || !slices.Contains(e.SettingsByMangest, "ANSIBLE_HOST_KEY_CHECKING") {
		t.Errorf("execution = %+v", e)
	}
	all := string(ev.Manifest) + string(ev.Execution)
	for _, leak := range []string{"hello-q9", f.data, "=", "artifacts"} {
		if strings.Contains(all, leak) {
			t.Errorf("the evidence holds %q:\n%s", leak, all)
		}
	}
}

// A run stopped before Ansible's process started records that nothing of
// it reached Ansible; one recorded before this version has no evidence,
// and none is made up for it.
func TestEvidenceWhenNothingReachedAnsible(t *testing.T) {
	f := newFixture(t)
	svc, err := New(f.db.DB(), Config{DataDir: f.data, KnownHostsFile: filepath.Join(f.data, "known_hosts"), Source: failingSource{}})
	if err != nil {
		t.Fatal(err)
	}
	run, _ := svc.Start(context.Background(), f.request(t, "playbooks/ping.yml", "", local(4, "this-mac")))
	if run.ID == 0 || run.Status != StatusFailed {
		t.Fatalf("run = %+v", run)
	}
	if ev, _, e := evidenceOf(t, svc, run.ID); e != nil || ev.Execution != nil {
		t.Errorf("execution = %s, want none: Ansible never started", ev.Execution)
	}
	if _, err := f.db.DB().Exec(`DELETE FROM run_evidence WHERE run_id = ?`, run.ID); err != nil {
		t.Fatal(err)
	}
	ev, err := svc.Evidence(context.Background(), run.ID)
	if err != nil || ev.Recorded || ev.Manifest != nil {
		t.Errorf("evidence of a run from before = %+v, %v, want not recorded", ev, err)
	}
	if _, err := svc.Evidence(context.Background(), 999); err != ErrNotFound {
		t.Errorf("evidence of no run: %v", err)
	}
}

// A schedule's start must name its schedule, and an approved start its
// approval: the run is refused before it is recorded otherwise.
func TestEvidenceNeedsWhatTheTriggerNames(t *testing.T) {
	f := newFixture(t)
	for _, p := range []Provenance{{Trigger: TriggerSchedule}, {Trigger: TriggerApproval}} {
		req := f.request(t, "playbooks/ping.yml", "", local(4, "this-mac"))
		req.Provenance = &p
		if _, err := f.svc.Start(context.Background(), req); err == nil {
			t.Errorf("a %s start with nothing named was recorded", p.Trigger)
		}
	}
	var n int
	if err := f.db.DB().QueryRow(`SELECT count(*) FROM runs`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d runs recorded, %v", n, err)
	}
}
