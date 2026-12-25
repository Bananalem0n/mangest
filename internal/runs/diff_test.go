package runs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const diffPlaybook = `- name: Change a file
  hosts: all
  gather_facts: false
  tasks:
    - name: Write a file
      ansible.builtin.copy:
        content: "a line only a diff shows\n"
        dest: "{{ mangest_artifacts_dir }}/diff.txt"
`

// Acceptance: Ansible gets --diff only when show_diff is true, in a
// dry run too, however the repository's ansible.cfg asks for diffs.
// The changed line is what --diff prints, and only it.
func TestShowDiff(t *testing.T) {
	t.Parallel()
	f := newFixtureFrom(t, func(dir string) error {
		cfg := filepath.Join(dir, "ansible.cfg")
		b, err := os.ReadFile(cfg)
		if err != nil {
			return err
		}
		if err := writeFile(cfg, string(b)+"\n[diff]\nalways = True\n"); err != nil {
			return err
		}
		return writeFile(filepath.Join(dir, "playbooks", "diff.yml"), diffPlaybook)
	})
	const changed = "+a line only a diff shows"
	for _, tc := range []struct {
		name             string
		dryRun, showDiff bool
	}{
		{"a dry run", true, false},
		{"a dry run with show_diff", true, true},
		{"a run", false, false},
		{"a run with show_diff", false, true},
	} {
		req := f.request(t, "playbooks/diff.yml", "", local(1, "this-mac"))
		req.DryRun, req.ShowDiff = tc.dryRun, tc.showDiff
		run := f.run(t, req)
		wantOutcome(t, run, StatusSucceeded, "", 0)
		if run.ShowDiff != tc.showDiff || run.DryRun != tc.dryRun {
			t.Errorf("%s: show_diff %v, dry_run %v", tc.name, run.ShowDiff, run.DryRun)
		}
		stored, err := f.svc.Get(t.Context(), run.ID)
		if err != nil || stored.ShowDiff != tc.showDiff {
			t.Errorf("%s: stored show_diff %v, %v", tc.name, stored.ShowDiff, err)
		}
		if out := f.output(t, run.ID); strings.Contains(out, changed) != tc.showDiff {
			t.Errorf("%s: the output shows the changed line: %v, want %v\n%s", tc.name, !tc.showDiff, tc.showDiff, out)
		}
	}
}
