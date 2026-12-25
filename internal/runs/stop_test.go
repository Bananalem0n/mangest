package runs

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"mangest/internal/ansible"
)

// sleepPlaybook runs one task that notes its shell's pid in the marks
// folder, then sleeps far longer than any test waits.
const sleepPlaybook = `- name: Sleep
  hosts: all
  gather_facts: false
  tasks:
    - name: Note the sleeper, then sleep
      ansible.builtin.shell: echo $$ > "{{ marks }}/sleeper"; exec sleep 300
`

func withSleep(dir string) error {
	return writeFile(filepath.Join(dir, "playbooks", "sleep.yml"), sleepPlaybook)
}

// Acceptance: a dry run of playbooks/fetch-file.yml ends succeeded,
// leaves artifacts/ empty, and carries the dry-run note. S1: every task of
// it stays dry, so ran_for_real is [] and the note is exactly the
// contract's sentence.
func TestDryRunFetchesNothing(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	source := filepath.Join(t.TempDir(), "report.txt")
	if err := os.WriteFile(source, []byte("the report\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	req := f.request(t, "playbooks/fetch-file.yml", `{"source_path": "`+source+`"}`, local(1, "this-mac"))
	req.DryRun = true
	run := f.run(t, req)
	wantOutcome(t, run, StatusSucceeded, "", 0)
	const want = "Dry run: every task ran in dry-run mode. Tasks that run commands are skipped in a dry run, so this is a guide, not a guarantee."
	if !run.DryRun || !slices.Equal(run.Notes, []string{want}) {
		t.Errorf("dry run %v, notes %q; want the dry-run note", run.DryRun, run.Notes)
	}
	if run.RanForReal == nil || len(run.RanForReal) != 0 {
		t.Errorf("ran_for_real %#v, want []", run.RanForReal)
	}
	entries, err := os.ReadDir(f.svc.ArtifactsDir(run.ID))
	if err != nil || len(entries) != 0 {
		t.Errorf("artifacts/ holds %v (%v), want it empty", entries, err)
	}
	out := f.output(t, run.ID)
	if !strings.Contains(out, "skipping: [this-mac]") {
		t.Errorf("the fetch task was not skipped in the dry run:\n%s", out)
	}
}

func TestAskToStopOnlyAcceptsActiveRuns(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	accepted := newActive()
	ending := newActive()
	ending.markEnding()
	f.svc.mu.Lock()
	f.svc.active[11] = accepted
	f.svc.active[12] = ending
	f.svc.mu.Unlock()

	got := f.svc.AskToStop([]int64{11, 12, 13})
	if !slices.Equal(got, []int64{11}) {
		t.Fatalf("AskToStop = %v, want [11]", got)
	}
	if owner, ok := accepted.requestStop(ReasonCancelled); !ok || owner != ReasonCancelled {
		t.Fatalf("accepted run was not cancelled: %q, %v", owner, ok)
	}
}

func TestCancelUnknownRun(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if _, err := f.svc.Cancel(context.Background(), 99); !errors.Is(err, ErrNotFound) {
		t.Errorf("Cancel: %v, want ErrNotFound", err)
	}
}

// Acceptance: cancel on a finished run returns run_not_running.
func TestCancelEndedRun(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	run := f.run(t, f.request(t, "playbooks/ping.yml", "", local(1, "this-mac")))
	if _, err := f.svc.Cancel(context.Background(), run.ID); !errors.Is(err, ErrNotRunning) {
		t.Errorf("Cancel: %v, want ErrNotRunning", err)
	}
	got, err := f.svc.Get(context.Background(), run.ID)
	if err != nil || got.Status != StatusSucceeded {
		t.Errorf("after the refused cancel the run is %+v, %v", got, err)
	}
}

// gatedSource gives a run its files only once release is closed, and
// closes exporting when it is asked.
type gatedSource struct {
	src       Source
	exporting chan struct{}
	release   chan struct{}
}

func (g gatedSource) Export(ctx context.Context, id int64, commit, dest string) error {
	close(g.exporting)
	<-g.release
	return g.src.Export(ctx, id, commit, dest)
}

// heldSource tells exporting when a run asks for its files, then waits
// for release, or, if untilStopped, for the copy to be called off. It
// returns err, or else what called the copy off.
type heldSource struct {
	exporting    chan struct{}
	release      chan struct{}
	untilStopped bool
	err          error
}

func (h heldSource) Export(ctx context.Context, id int64, commit, dest string) error {
	close(h.exporting)
	if h.untilStopped {
		<-ctx.Done()
		return context.Cause(ctx)
	}
	<-h.release
	return h.err
}

// A cancel accepted while the run's files are being copied is kept: the
// copy is called off at once, or fails by itself, and either way the run
// ends cancelled, not failed. Acceptance: Start reports the run as it
// is then, cancelled.
func TestCancelWhileCopyingEndsCancelled(t *testing.T) {
	t.Parallel()
	for name, held := range map[string]heldSource{
		"slow copy":   {untilStopped: true},
		"failed copy": {release: make(chan struct{}), err: errors.New("no space left on device")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			held.exporting = make(chan struct{})
			req := f.request(t, "playbooks/ping.yml", "", local(1, "this-mac"))
			req.Source = held
			type result struct {
				run Run
				err error
			}
			started := make(chan result, 1)
			go func() {
				run, err := f.svc.Start(context.Background(), req)
				started <- result{run, err}
			}()
			<-held.exporting
			var id int64
			if err := f.db.DB().QueryRow(`SELECT id FROM runs WHERE status = 'running'`).Scan(&id); err != nil {
				t.Fatal(err)
			}
			cancelled, err := f.svc.Cancel(context.Background(), id)
			if err != nil || cancelled.Status != StatusRunning {
				t.Fatalf("Cancel: %+v, %v; want the run, still running", cancelled, err)
			}
			at := time.Now()
			if held.release != nil {
				close(held.release)
			}
			var res result
			select {
			case res = <-started:
			case <-time.After(10 * time.Second):
				t.Fatal("Start still copying 10 seconds after the run was cancelled")
			}
			if took := time.Since(at); took > 5*time.Second {
				t.Errorf("the copy went on %v after the cancel", took)
			}
			if res.err != nil || res.run.ID != id || res.run.Status != StatusCancelled || res.run.FinishedAt == nil {
				t.Errorf("Start: %+v, %v; want the run as it is once cancelled", res.run, res.err)
			}
			run, err := f.svc.Wait(context.Background(), id)
			if err != nil {
				t.Fatal(err)
			}
			if run.Status != StatusCancelled || run.Reason == nil || *run.Reason != ReasonCancelled ||
				run.Message != cancelledMessage || run.ExitCode != nil || run.FinishedAt == nil {
				t.Errorf("run %+v, want it cancelled with no exit code", run)
			}
			wantResults(t, run, Result{ServerID: 1, ServerName: "this-mac", Status: ResultStopped})
			if _, err := os.Lstat(filepath.Join(f.svc.Dir(id), "src")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("src is still there: %v", err)
			}
		})
	}
}

// A cancel that comes after the time limit or mangest's shutdown has
// already begun to stop the run is not accepted: the run will not end
// cancelled. It is answered once the run is recorded as ended, so a client
// that reads the run then finds it ended.
func TestCancelAfterAnotherStopIsNotAccepted(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{ReasonTimedOut, ReasonRestarted} {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			a := newActive()
			const id = 42
			f.svc.mu.Lock()
			f.svc.active[id] = a
			f.svc.mu.Unlock()
			if owner, ok := a.requestStop(reason); !ok || owner != reason {
				t.Fatalf("requestStop(%s) = %s, %v", reason, owner, ok)
			}
			answered := make(chan error, 1)
			go func() {
				_, err := f.svc.Cancel(context.Background(), id)
				answered <- err
			}()
			select {
			case err := <-answered:
				t.Fatalf("Cancel answered %v before the run ended", err)
			case <-time.After(200 * time.Millisecond):
			}
			f.svc.mu.Lock()
			delete(f.svc.active, id)
			f.svc.mu.Unlock()
			close(a.done)
			if err := <-answered; !errors.Is(err, ErrNotRunning) {
				t.Errorf("Cancel = %v, want ErrNotRunning", err)
			}
			if got := a.markEnding(); got != reason {
				t.Errorf("the run ends for %q, want %q", got, reason)
			}
		})
	}
}

// A run cancelled while it is prepared ends cancelled without starting
// Ansible. Acceptance: Start reports the run as it is then,
// cancelled, with no error.
func TestCancelBeforeAnsibleStarts(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	gate := gatedSource{src: f.repos, exporting: make(chan struct{}), release: make(chan struct{})}
	req := f.request(t, "playbooks/ping.yml", "", local(1, "this-mac"))
	req.Source = gate
	type result struct {
		run Run
		err error
	}
	started := make(chan result, 1)
	go func() {
		run, err := f.svc.Start(context.Background(), req)
		started <- result{run, err}
	}()
	<-gate.exporting
	var id int64
	if err := f.db.DB().QueryRow(`SELECT id FROM runs WHERE status = 'running'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	cancelled, err := f.svc.Cancel(context.Background(), id)
	if err != nil || cancelled.Status != StatusRunning {
		t.Errorf("Cancel: %+v, %v; want the run, still running", cancelled, err)
	}
	close(gate.release)
	res := <-started
	if res.err != nil || res.run.ID != id || res.run.Status != StatusCancelled || res.run.FinishedAt == nil {
		t.Errorf("Start: %+v, %v; want the run as it is once cancelled", res.run, res.err)
	}
	run, err := f.svc.Wait(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != StatusCancelled || run.Reason == nil || *run.Reason != ReasonCancelled ||
		run.Message != cancelledMessage || run.ExitCode != nil || run.FinishedAt == nil {
		t.Errorf("run %+v, want it cancelled with no exit code", run)
	}
	wantResults(t, run, Result{ServerID: 1, ServerName: "this-mac", Status: ResultStopped})
	// The copy is called off, so the run stops before its log is made.
	if b, err := os.ReadFile(f.svc.OutputPath(id)); !errors.Is(err, fs.ErrNotExist) && len(b) > 0 {
		t.Errorf("Ansible ran: %q (%v)", b, err)
	}
	if _, err := os.Lstat(filepath.Join(f.svc.Dir(id), "src")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("src is still there: %v", err)
	}
}

// Acceptance, in part: after mangest stopped mid-run, the run is failed
// with "mangest restarted" and its server accepts a new run. S1: a dry run
// left running says what its log shows ran for real, and warns of the
// templated check_mode its copy of the repository holds.
func TestRecoverEndsRunsLeftRunning(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	// This mangest stores no dry-run note until a dry run ends.
	res, err := f.db.DB().ExecContext(ctx, `INSERT INTO runs (repository_id, playbook, arguments_json, dry_run,
		tags_json, skip_tags_json, timeout_seconds, status, reason, message, notes_json, commit_hash,
		used_last_commit, ansible_version, started_by, started_at, finished_at, exit_code)
		VALUES (?, 'playbooks/ping.yml', '{}', 1, '[]', '[]', 1800, 'running', NULL, '', ?, ?, 0, '2.21.0', 'admin',
		'2026-12-06T00:00:00Z', NULL, NULL)`, f.repo.ID, `["the run's own note"]`, f.scan.Commit)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	for i, srv := range []int64{2, 3} {
		if _, err := f.db.DB().ExecContext(ctx, `INSERT INTO run_servers (run_id, position, server_id, server_name)
			VALUES (?, ?, ?, ?)`, id, i, srv, "left-"+string(rune('a'+i))); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeFile(filepath.Join(f.svc.Dir(id), "src", "site.yml"), "- name: left\n  check_mode: \"{{ x }}\"\n"); err != nil {
		t.Fatal(err)
	}
	// Cut off in the middle of a banner, which is not read.
	if err := writeFile(f.svc.OutputPath(id), "TASK [r : Forced] ****\nok: [left-a]\n\nTASK [Dry] [CHECK MODE] ****\nTASK [Cut off] **"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Start(ctx, f.request(t, "playbooks/ping.yml", "", local(2, "this-mac"))); err == nil {
		t.Fatal("a server in a run left running was not busy")
	}

	ended, err := f.svc.Recover(ctx)
	if err != nil || !slices.Equal(ended, []int64{id}) {
		t.Fatalf("Recover = %v, %v; want [%d]", ended, err, id)
	}
	run, err := f.svc.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != StatusFailed || run.Reason == nil || *run.Reason != ReasonRestarted ||
		run.Message != "mangest restarted" || run.ExitCode != nil || run.FinishedAt == nil {
		t.Errorf("run %+v, want it failed with reason restarted", run)
	}
	wantNotes := []string{
		"Not a full dry run: 1 task turned dry-run mode off and ran for real, so it may have made changes. It is listed in ran_for_real.",
		"mangest cannot tell whether every task ran in dry-run mode: a template or a text value, not a plain true or false, decides whether dry-run mode is on at site.yml:2, and Ansible can report such a task as dry when it ran for real. Check what those tasks do before you rely on this dry run.",
		"the run's own note",
	}
	if !slices.Equal(run.Notes, wantNotes) {
		t.Errorf("notes %q, want %q", run.Notes, wantNotes)
	}
	if !slices.Equal(run.RanForReal, []string{"r : Forced"}) {
		t.Errorf("ran_for_real %q, want the task the log shows", run.RanForReal)
	}
	wantResults(t, run, Result{ServerID: 2, ServerName: "left-a", Status: ResultStopped},
		Result{ServerID: 3, ServerName: "left-b", Status: ResultStopped})
	if _, err := os.Lstat(filepath.Join(f.svc.Dir(id), "src")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("src is still there: %v", err)
	}

	next := f.run(t, f.request(t, "playbooks/ping.yml", "", local(2, "this-mac")))
	wantOutcome(t, next, StatusSucceeded, "", 0)
	if again, err := f.svc.Recover(ctx); err != nil || len(again) != 0 {
		t.Errorf("Recover again = %v, %v; want nothing", again, err)
	}
}

// leftRunning records a run that is not a dry run as running on servers 2
// and 3, as a mangest that stopped mid-run leaves it, and returns its id.
func leftRunning(t *testing.T, f *fixture) int64 {
	t.Helper()
	ctx := context.Background()
	res, err := f.db.DB().ExecContext(ctx, `INSERT INTO runs (repository_id, playbook, arguments_json, dry_run,
		tags_json, skip_tags_json, timeout_seconds, status, reason, message, notes_json, commit_hash,
		used_last_commit, ansible_version, started_by, started_at, finished_at, exit_code)
		VALUES (?, 'playbooks/ping.yml', '{}', 0, '[]', '[]', 1800, 'running', NULL, '', '[]', ?, 0, '2.21.0', 'admin',
		'2026-12-06T00:00:00Z', NULL, NULL)`, f.repo.ID, f.scan.Commit)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	for i, srv := range []int64{2, 3} {
		if _, err := f.db.DB().ExecContext(ctx, `INSERT INTO run_servers (run_id, position, server_id, server_name)
			VALUES (?, ?, ?, ?)`, id, i, srv, "left-"+string(rune('a'+i))); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

// writeLeftSecrets writes what launch decrypts into run id's .secrets
// folder, as a run cut off by an abrupt stop leaves it, and returns the
// folder.
func writeLeftSecrets(t *testing.T, f *fixture, id int64) string {
	t.Helper()
	secrets := filepath.Join(f.svc.Dir(id), ".secrets")
	for _, name := range []string{"ssh_0", "become_pass", "vault_pass", "become_hosts.yml", "secret_args.json"} {
		if err := writeFile(filepath.Join(secrets, name), "s3cret"); err != nil {
			t.Fatal(err)
		}
	}
	return secrets
}

// wantNoSecrets fails the test if the .secrets folder is still there.
func wantNoSecrets(t *testing.T, secrets string) {
	t.Helper()
	if _, err := os.Lstat(secrets); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s is still there after the run ended: %v", secrets, err)
	}
}

// The secrets a run left decrypted in its folder when mangest
// stopped abruptly are deleted when the next mangest ends the run.
func TestRecoverDeletesTheSecretsOfARunLeftRunning(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	id := leftRunning(t, &f)
	secrets := writeLeftSecrets(t, &f, id)
	run := recovered(t, &f, id)
	wantNoSecrets(t, secrets)
	if len(run.Notes) != 0 {
		t.Errorf("notes %q, want none", run.Notes)
	}
}

// recovered runs Recover, which must end run id, and returns the run.
func recovered(t *testing.T, f *fixture, id int64) Run {
	t.Helper()
	ctx := context.Background()
	ended, err := f.svc.Recover(ctx)
	if err != nil || !slices.Equal(ended, []int64{id}) {
		t.Fatalf("Recover = %v, %v; want [%d]", ended, err, id)
	}
	run, err := f.svc.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != StatusFailed || run.Reason == nil || *run.Reason != ReasonRestarted || run.Message != "mangest restarted" {
		t.Errorf("run %+v, want it failed with reason restarted", run)
	}
	return run
}

// A restart cuts a run off after Ansible's summary named a server: that
// server keeps its result, and only the others are stopped
// (docs/api-slice-2.md, "Runs").
func TestRecoverKeepsWhatTheSummaryNamed(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	// A run with no saved summary, as one an older mangest started or one
	// cut off while Ansible printed the summary: its log is read.
	id := leftRunning(t, &f)
	if err := writeFile(f.svc.OutputPath(id), "PLAY RECAP *********\n"+
		"left-a                     : ok=2    changed=1    unreachable=0    failed=0    skipped=0    rescued=0    ignored=0   \n"+
		"left-b                     : ok=1    changed=0    unrea"); err != nil {
		t.Fatal(err)
	}
	wantResults(t, recovered(t, &f, id),
		Result{ServerID: 2, ServerName: "left-a", Status: ResultChanged, Counts: ansible.Counts{OK: 2, Changed: 1}},
		Result{ServerID: 3, ServerName: "left-b", Status: ResultStopped})

	// A run whose summary was whole: what the output read before the
	// inventory's secret values were hidden is saved, so a value such as
	// "failed" hidden in the log does not change what the restart reads.
	id = leftRunning(t, &f)
	if err := os.MkdirAll(f.svc.Dir(id), 0o700); err != nil {
		t.Fatal(err)
	}
	log, err := os.OpenFile(f.svc.OutputPath(id), os.O_WRONLY|os.O_CREATE|os.O_EXCL|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	o := &output{log: log, grew: &signal{}, values: newValueHider([]string{"failed", "left-b"}),
		dir: f.svc.Dir(id), names: []string{"left-a", "left-b"}}
	if _, err := o.Write([]byte("PLAY RECAP *********\n" +
		"left-a                     : ok=1    changed=0    unreachable=0    failed=1    skipped=0    rescued=0    ignored=0   \n" +
		"left-b                     : ok=3    changed=0    unreachable=0    failed=0    skipped=2    rescued=0    ignored=0   \n" +
		"\n")); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(o.close(), o.summaryErr); err != nil {
		t.Fatal(err)
	}
	logged, err := os.ReadFile(f.svc.OutputPath(id))
	if err != nil || strings.Contains(string(logged), "failed=") || strings.Contains(string(logged), "left-b") {
		t.Fatalf("output.log does not hide the values (%v):\n%s", err, logged)
	}
	saved, err := os.ReadFile(filepath.Join(f.svc.Dir(id), summaryFile))
	if err != nil || strings.Contains(string(saved), "left-") {
		t.Errorf("summary %s (%v), want positions and counts only", saved, err)
	}
	wantResults(t, recovered(t, &f, id),
		Result{ServerID: 2, ServerName: "left-a", Status: ResultFailed, Counts: ansible.Counts{OK: 1, Failed: 1}},
		Result{ServerID: 3, ServerName: "left-b", Status: ResultOK, Counts: ansible.Counts{OK: 3, Skipped: 2}})
}

// Shutdown with nothing running returns at once, and no run starts after.
func TestShutdownRefusesNewRuns(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := f.svc.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Start(ctx, f.request(t, "playbooks/ping.yml", "", local(1, "this-mac"))); !errors.Is(err, ErrStopping) {
		t.Errorf("Start after Shutdown: %v, want ErrStopping", err)
	}
	var n int
	if err := f.db.DB().QueryRow(`SELECT COUNT(*) FROM runs`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d runs recorded (%v), want none", n, err)
	}
}
