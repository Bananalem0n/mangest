package runs

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"mangest/internal/repos"
	"mangest/internal/store"
)

// artifactNames lists the files a run left in its artifacts folder.
func (f fixture) artifactNames(t *testing.T, id int64) []string {
	t.Helper()
	entries, err := os.ReadDir(f.svc.ArtifactsDir(id))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// Acceptance: a dry run with a forced task in a role lists it as
// "role : task name", and a task whose name ends in "[CHECK MODE]" and
// that ran for real is listed too. Its banner is
// "TASK [Looks dry [CHECK MODE]] ***": the marker Ansible adds comes after
// the name's closing bracket, and there is none there. The files the tasks
// wrote show which ran for real. The repository's ansible.cfg turns the
// markers off, and hides ok results and with them the banner of a task
// whose results are all ok; mangest's environment turns both back on.
func TestDryRunSaysWhatRanForReal(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	req := f.request(t, "playbooks/not-dry.yml", "", local(1, "this-mac"))
	req.DryRun = true
	run := f.run(t, req)
	wantOutcome(t, run, StatusSucceeded, "", 0)
	wantReal := []string{"forced : Write even in a dry run", "Say ok for real", "Looks dry [CHECK MODE]", "Write even in a dry run"}
	if !slices.Equal(run.RanForReal, wantReal) {
		t.Errorf("ran_for_real %q, want %q", run.RanForReal, wantReal)
	}
	wantNotes := []string{"Not a full dry run: 4 tasks turned dry-run mode off and ran for real, so they may have made changes. They are listed in ran_for_real."}
	if !slices.Equal(run.Notes, wantNotes) {
		t.Errorf("notes %q, want %q", run.Notes, wantNotes)
	}
	if got := f.artifactNames(t, run.ID); !slices.Equal(got, []string{"again.txt", "forced.txt", "looks-dry.txt"}) {
		t.Errorf("artifacts %q, want only the files of the tasks that ran for real", got)
	}
	stored, err := f.svc.Get(context.Background(), run.ID)
	if err != nil || !slices.Equal(stored.RanForReal, wantReal) {
		t.Errorf("stored run: ran_for_real %q, %v", stored.RanForReal, err)
	}

	// Acceptance: a run that is not a dry run has ran_for_real []
	// and no dry-run note.
	real := f.run(t, f.request(t, "playbooks/not-dry.yml", "", local(1, "this-mac")))
	wantOutcome(t, real, StatusSucceeded, "", 0)
	if real.RanForReal == nil || len(real.RanForReal) != 0 || len(real.Notes) != 0 {
		t.Errorf("real run: ran_for_real %#v, notes %q; want [] and none", real.RanForReal, real.Notes)
	}
	if got := f.artifactNames(t, real.ID); len(got) != 5 {
		t.Errorf("real run: artifacts %q, want every task's file", got)
	}
}

const templatedPlaybook = `- name: Decide dry-run mode with a template
  hosts: all
  gather_facts: false
  tasks:
    - name: Write a file unless told to stay dry
      ansible.builtin.copy:
        content: "templated\n"
        dest: "{{ mangest_artifacts_dir }}/templated.txt"
      check_mode: "{{ stay_dry | default(false) }}"
    - {name: Write a file from a flow mapping,
       check_mode:
       "{{ false }}",
       ansible.builtin.copy: {content: "flow\n", dest: "{{ mangest_artifacts_dir }}/flow.txt"}}
    - {name: Write a file after a tag on its own line,
       check_mode:
       !!str
       "{{ false }}",
       ansible.builtin.copy: {content: "tagged\n", dest: "{{ mangest_artifacts_dir }}/tagged.txt"}}
    - name: Write a file though check_mode is the word no in quotes
      check_mode: "no"
      ansible.builtin.copy:
        content: "text\n"
        dest: "{{ mangest_artifacts_dir }}/text.txt"
`

// Acceptance: a dry run of a repository with a templated check_mode
// has a note that starts "mangest cannot tell" and names the file and
// line. Ansible marks every task dry and they write their files all the
// same, which is why the note is needed. In the second task the
// value sits on the line below its key, at the key's indent, which only a
// flow mapping allows; in the third a tag on a line of its
// own comes between them. The fourth is not a template but
// text that converts to false, which Ansible marks dry just the same.
func TestDryRunWarnsOfATemplatedCheckMode(t *testing.T) {
	t.Parallel()
	f := newFixtureFrom(t, func(dir string) error {
		return writeFile(filepath.Join(dir, "playbooks", "templated.yml"), templatedPlaybook)
	})
	req := f.request(t, "playbooks/templated.yml", "", local(1, "this-mac"))
	req.DryRun = true
	run := f.run(t, req)
	wantOutcome(t, run, StatusSucceeded, "", 0)
	if run.RanForReal == nil || len(run.RanForReal) != 0 {
		t.Errorf("ran_for_real %#v, want [] as Ansible's markers say", run.RanForReal)
	}
	if got := f.artifactNames(t, run.ID); !slices.Equal(got, []string{"flow.txt", "tagged.txt", "templated.txt", "text.txt"}) {
		t.Errorf("artifacts %q: a task no longer runs for real, so this test no longer shows why the note is needed", got)
	}
	places := []string{"playbooks/templated.yml:9", "playbooks/templated.yml:11", "playbooks/templated.yml:15",
		"playbooks/templated.yml:20"}
	want := []string{AllDryNote, "mangest cannot tell whether every task ran in dry-run mode: a template or a text value, " +
		"not a plain true or false, decides whether dry-run mode is on at " + strings.Join(places, ", ") +
		", and Ansible can report such a task as dry when it ran for real. Check what those tasks do before you rely on this dry run."}
	if !slices.Equal(run.Notes, want) {
		t.Errorf("notes %q, want %q", run.Notes, want)
	}
}

const staysDryPlaybook = `- name: Stay dry, with templates beside check_mode
  hosts: all
  gather_facts: false
  tasks:
    - name: Stay dry with a template in a comment
      check_mode: true # Do not replace this with "{{ preview }}".
      ansible.builtin.copy:
        content: "comment\n"
        dest: "{{ mangest_artifacts_dir }}/comment.txt"
    - {name: Stay dry with a template in a later entry, check_mode: true, ansible.builtin.copy: {content: harmless, dest: "{{ mangest_artifacts_dir }}/proof.txt"}}
`

// A template in a comment after check_mode, or in a later
// entry of its flow mapping, is not its value. Both tasks stay dry, so the
// notes are exactly the all-dry sentence.
func TestDryRunReadsOnlyTheValueOfCheckMode(t *testing.T) {
	t.Parallel()
	f := newFixtureFrom(t, func(dir string) error {
		return writeFile(filepath.Join(dir, "playbooks", "stays-dry.yml"), staysDryPlaybook)
	})
	req := f.request(t, "playbooks/stays-dry.yml", "", local(1, "this-mac"))
	req.DryRun = true
	run := f.run(t, req)
	wantOutcome(t, run, StatusSucceeded, "", 0)
	if got := f.artifactNames(t, run.ID); len(got) != 0 {
		t.Errorf("artifacts %q: a task ran for real, so this test no longer shows a dry playbook", got)
	}
	if run.RanForReal == nil || len(run.RanForReal) != 0 || !slices.Equal(run.Notes, []string{AllDryNote}) {
		t.Errorf("ran_for_real %#v, notes %q; want [] and only %q", run.RanForReal, run.Notes, AllDryNote)
	}
}

const includeBigPlaybook = `- name: Include a big task file
  hosts: all
  gather_facts: false
  tasks:
    - ansible.builtin.include_tasks: payload.yml
`

// bigPayload is a big task file: one task with check_mode set
// as given, then a comment that takes the file past 4 MiB, the size past
// which an earlier version read a file as text.
func bigPayload(checkMode string) string {
	return "- name: Write proof\n  ansible.builtin.copy:\n    content: proof\n    dest: '{{ mangest_artifacts_dir }}/proof.txt'\n" +
		checkMode + "# " + strings.Repeat("p", 4<<20) + "\n"
}

// A task file the playbook includes is read as YAML whatever
// its size. With a templated value under an explicit key Ansible marks the
// task dry and it writes its file: the note names the key's line. With
// check_mode: true the task stays dry and the notes are exactly the
// all-dry sentence.
func TestDryRunReadsABigIncludedFile(t *testing.T) {
	t.Parallel()
	warning := "mangest cannot tell whether every task ran in dry-run mode: a template or a text value, " +
		"not a plain true or false, decides whether dry-run mode is on at playbooks/payload.yml:5, " +
		"and Ansible can report such a task as dry when it ran for real. Check what those tasks do before you rely on this dry run."
	for _, tc := range []struct {
		name, checkMode string
		artifacts       []string
		notes           []string
	}{
		{"templated", "  ? check_mode\n  : '{{ false }}'\n", []string{"proof.txt"}, []string{AllDryNote, warning}},
		{"true", "  check_mode: true\n", []string{}, []string{AllDryNote}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixtureFrom(t, func(dir string) error {
				if err := writeFile(filepath.Join(dir, "playbooks", "include-big.yml"), includeBigPlaybook); err != nil {
					return err
				}
				return writeFile(filepath.Join(dir, "playbooks", "payload.yml"), bigPayload(tc.checkMode))
			})
			req := f.request(t, "playbooks/include-big.yml", "", local(1, "this-mac"))
			req.DryRun = true
			run := f.run(t, req)
			wantOutcome(t, run, StatusSucceeded, "", 0)
			if got := f.artifactNames(t, run.ID); !slices.Equal(got, tc.artifacts) {
				t.Errorf("artifacts %q, want %q: Ansible no longer runs the task as this test expects", got, tc.artifacts)
			}
			if run.RanForReal == nil || len(run.RanForReal) != 0 || !slices.Equal(run.Notes, tc.notes) {
				t.Errorf("ran_for_real %#v, notes %q; want [] and %q", run.RanForReal, run.Notes, tc.notes)
			}
		})
	}
}

func TestDryRunNotes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		real      []string
		untrusted []string
		want      []string
	}{
		{"all dry", nil, nil, []string{AllDryNote}},
		{"one ran for real", []string{"a"}, nil, []string{
			"Not a full dry run: 1 task turned dry-run mode off and ran for real, so it may have made changes. It is listed in ran_for_real."}},
		{"five places", []string{"a", "b"}, []string{"a.yml:1", "b.yml:2", "c.yml:3", "d.yml:4", "e.yml:5"}, []string{
			"Not a full dry run: 2 tasks turned dry-run mode off and ran for real, so they may have made changes. They are listed in ran_for_real.",
			"mangest cannot tell whether every task ran in dry-run mode: a template or a text value, not a plain true or false, decides whether dry-run mode is on at a.yml:1, b.yml:2, c.yml:3, d.yml:4, e.yml:5, and Ansible can report such a task as dry when it ran for real. Check what those tasks do before you rely on this dry run."}},
		{"more than five places", nil, []string{"a.yml:1", "b.yml:2", "c.yml:3", "d.yml:4", "e.yml:5", "f.yml:6", "g.yml:7"}, []string{
			AllDryNote,
			"mangest cannot tell whether every task ran in dry-run mode: a template or a text value, not a plain true or false, decides whether dry-run mode is on at a.yml:1, b.yml:2, c.yml:3, d.yml:4, e.yml:5 and 2 more places, and Ansible can report such a task as dry when it ran for real. Check what those tasks do before you rely on this dry run."}},
	} {
		if got := dryRunNotes(tc.real, tc.untrusted); !slices.Equal(got, tc.want) {
			t.Errorf("%s: dryRunNotes = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A dry run left running whose log cannot be read is not said to have run
// every task dry: the note says mangest cannot tell.
func TestRecoverDryRunWithAnUnreadableLog(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	res, err := f.db.DB().ExecContext(ctx, `INSERT INTO runs (repository_id, playbook, arguments_json, dry_run,
		tags_json, skip_tags_json, timeout_seconds, status, reason, message, notes_json, commit_hash,
		used_last_commit, ansible_version, started_by, started_at, finished_at, exit_code)
		VALUES (?, 'playbooks/ping.yml', '{}', 1, '[]', '[]', 1800, 'running', NULL, '', '[]', ?, 0, '2.21.0', 'admin',
		'2026-12-06T00:00:00Z', NULL, NULL)`, f.repo.ID, f.scan.Commit)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	elsewhere := filepath.Join(t.TempDir(), "output.log")
	if err := os.WriteFile(elsewhere, []byte("TASK [Elsewhere] ****\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(f.svc.Dir(id), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, f.svc.OutputPath(id)); err != nil {
		t.Fatal(err)
	}
	if ended, err := f.svc.Recover(ctx); err != nil || !slices.Equal(ended, []int64{id}) {
		t.Fatalf("Recover = %v, %v; want [%d]", ended, err, id)
	}
	run, err := f.svc.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(run.Notes, []string{unreadAfterRestartNote}) || run.RanForReal == nil || len(run.RanForReal) != 0 {
		t.Errorf("notes %q, ran_for_real %#v; want only the note that mangest cannot tell", run.Notes, run.RanForReal)
	}
}

// slice1DryRunNote is the note slice 1 stored on every dry run, as the
// slice-1 contract, docs/api.md, gives it.
func slice1DryRunNote(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "api.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, after, ok := strings.Cut(string(b), "A dry run always carries this\nnote: `\"")
	note, _, closed := strings.Cut(after, "\"`")
	if !ok || !closed || !strings.HasPrefix(note, "Dry run:") {
		t.Fatal("docs/api.md no longer gives the dry-run note of slice 1")
	}
	return strings.Join(strings.Fields(note), " ")
}

// slice1Database leaves in data the database slice 1 kept: migrations 0001
// to 0004, recorded as store.Open records them, and three runs, each with
// notes and one server. It returns the ids of a dry run that ended, a run
// that was not a dry run, and a dry run left running.
func slice1Database(t *testing.T, data string) (dry, real, running int64) {
	t.Helper()
	ctx := context.Background()
	db, err := sql.Open("sqlite", filepath.Join(data, store.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(query string, args ...any) sql.Result {
		t.Helper()
		res, err := db.ExecContext(ctx, query, args...)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at TEXT NOT NULL)`)
	files, err := filepath.Glob(filepath.Join("..", "store", "migrations", "000[1-4]_*.sql"))
	if err != nil || len(files) != 4 {
		t.Fatalf("migrations 0001 to 0004: %q, %v", files, err)
	}
	for i, file := range files {
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		exec(string(body))
		exec(`INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, '2026-12-06T00:00:00Z')`,
			i+1, filepath.Base(file))
	}
	old := slice1DryRunNote(t)
	insert := func(dryRun bool, status string, notes ...string) int64 {
		t.Helper()
		notesJSON, err := json.Marshal(notes)
		if err != nil {
			t.Fatal(err)
		}
		var finished, exitCode, result any
		if status != StatusRunning {
			finished, exitCode, result = "2026-12-06T00:01:00Z", 0, ResultChanged
		}
		id, err := exec(`INSERT INTO runs (repository_id, playbook, arguments_json, dry_run, tags_json,
			skip_tags_json, timeout_seconds, status, reason, message, notes_json, commit_hash, used_last_commit,
			ansible_version, started_by, started_at, finished_at, exit_code)
			VALUES (1, 'playbooks/site.yml', '{}', ?, '[]', '[]', 1800, ?, NULL, '', ?, 'abc123', 0, '2.21.0',
			'admin', '2026-12-06T00:00:00Z', ?, ?)`, dryRun, status, string(notesJSON), finished, exitCode).LastInsertId()
		if err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO run_servers (run_id, position, server_id, server_name, status, changed)
			VALUES (?, 0, 1, 'web-1', ?, 1)`, id, result)
		return id
	}
	dry = insert(true, StatusSucceeded, "the run's own note", old, "another note of its own")
	real = insert(false, StatusSucceeded, "the run's own note")
	running = insert(true, StatusRunning, old)
	return dry, real, running
}

// The runs slice 1 recorded, read after migration 0005, keep
// their own notes but lose the note slice 1 stored on every dry run, which
// claimed more than a dry run can show. Slice 1 ran Ansible without the
// markers, so what its dry runs did is not known: the note that takes the
// old one's place says so, and ran_for_real is []. A dry run it left
// running is ended the same way, though its log, which has no markers,
// reads as if every task ran for real.
func TestDryRunsOfAnOlderMangest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	data := t.TempDir()
	dry, real, running := slice1Database(t, data)

	st, err := store.Open(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if a := st.Applied(); len(a) == 0 || a[0] != 5 {
		t.Fatalf("store.Open applied %v, want the migrations from 5 on, on slice 1's database", a)
	}
	rs, err := repos.New(st.DB(), repos.Config{DataDir: data})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := New(st.DB(), Config{DataDir: data, KnownHostsFile: filepath.Join(data, "known_hosts"), Source: rs})
	if err != nil {
		t.Fatal(err)
	}
	if err := writeFile(svc.OutputPath(running), "PLAY [Site] ****\n\nTASK [Write a file] ****\nchanged: [web-1]\n"); err != nil {
		t.Fatal(err)
	}
	if ended, err := svc.Recover(ctx); err != nil || !slices.Equal(ended, []int64{running}) {
		t.Fatalf("Recover = %v, %v; want [%d]", ended, err, running)
	}

	want := map[int64][]string{
		dry:     {"the run's own note", olderDryRunNote, "another note of its own"},
		real:    {"the run's own note"},
		running: {olderDryRunNote},
	}
	check := func(how string, run Run) {
		t.Helper()
		if !slices.Equal(run.Notes, want[run.ID]) {
			t.Errorf("%s run %d: notes %q, want %q", how, run.ID, run.Notes, want[run.ID])
		}
		if run.RanForReal == nil || len(run.RanForReal) != 0 {
			t.Errorf("%s run %d: ran_for_real %#v, want []", how, run.ID, run.RanForReal)
		}
	}
	for id := range want {
		run, err := svc.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		check("Get", run)
	}
	list, err := svc.List(ctx, Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != len(want) {
		t.Fatalf("List gave %d runs, want %d", len(list), len(want))
	}
	for _, run := range list {
		check("List", run)
	}
	if run, err := svc.Get(ctx, running); err != nil || run.Status != StatusFailed || run.Reason == nil ||
		*run.Reason != ReasonRestarted {
		t.Errorf("run left running: %+v, %v; want it failed with reason restarted", run, err)
	}
}

// readLines reads a finished log as output reads Ansible's output as it
// comes.
func TestReadLines(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", maxSummaryLine+1)
	text := "a\r\n\n" + long + "\nb\n" + strings.Repeat("y", maxSummaryLine) + "\nno line ending"
	var got []string
	if err := readLines(strings.NewReader(text), func(line string) { got = append(got, line) }); err != nil {
		t.Fatal(err)
	}
	want := []string{"a\r", "", "b", strings.Repeat("y", maxSummaryLine)}
	if !slices.Equal(got, want) {
		t.Errorf("readLines gave %d lines, want %d: %.40q", len(got), len(want), got)
	}
}
