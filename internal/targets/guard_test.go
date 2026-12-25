package targets

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestGuard: a template in a play keyword Ansible evaluates while listing
// hosts, in the playbook or one it imports, stops the question; templates
// in tasks and vars do not.
func TestGuard(t *testing.T) {
	const lookup = `"{{ lookup('pipe', 'touch x') }}"`
	play := func(extra string) string {
		return "- name: p\n  hosts: all\n  gather_facts: false\n" + extra + "  tasks:\n    - debug: msg=\"{{ anything }}\"\n"
	}
	for _, c := range []struct {
		name, playbook, keyword string
		files                   map[string]string
	}{
		{"tasks and vars only", "pb.yml", "", map[string]string{"pb.yml": play("  vars:\n    x: " + lookup + "\n  roles:\n    - common\n  pre_tasks:\n    - debug: msg=" + lookup + "\n  handlers:\n    - debug: msg=" + lookup + "\n")}},
		{"vars_files", "pb.yml", "vars_files", map[string]string{"pb.yml": play("  vars_files:\n    - " + lookup + "\n")}},
		{"vars_prompt default", "pb.yml", "vars_prompt", map[string]string{"pb.yml": play("  vars_prompt:\n    - name: v\n      prompt: p\n      default: " + lookup + "\n")}},
		{"serial", "pb.yml", "serial", map[string]string{"pb.yml": play("  serial: " + lookup + "\n")}},
		{"strategy", "pb.yml", "strategy", map[string]string{"pb.yml": play("  strategy: " + lookup + "\n")}},
		{"an unmeasured keyword", "pb.yml", "environment", map[string]string{"pb.yml": play("  environment:\n    X: " + lookup + "\n")}},
		{"a comment template", "pb.yml", "order", map[string]string{"pb.yml": play("  order: \"{# x #}sorted\"\n")}},
		{"hosts", "pb.yml", "hosts", map[string]string{"pb.yml": "- name: p\n  hosts: \"{{ target }}\"\n  tasks: []\n"}},
		{"a templated import", "pb.yml", "import_playbook", map[string]string{"pb.yml": "- import_playbook: \"{{ which }}.yml\"\n"}},
		{"a keyword in an imported playbook", "site.yml", "serial", map[string]string{
			"site.yml": "- import_playbook: plays/inner.yml\n", "plays/inner.yml": "- import_playbook: deep.yml\n", "plays/deep.yml": play("  serial: " + lookup + "\n")}},
		{"a clean import", "site.yml", "", map[string]string{"site.yml": "- ansible.builtin.import_playbook: plays/inner.yml\n", "plays/inner.yml": play("")}},
		{"an import that imports itself", "pb.yml", "", map[string]string{"pb.yml": "- import_playbook: pb.yml\n"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, c.files)
			err := guard(dir, c.playbook)
			var te *TemplatedError
			switch {
			case c.keyword == "" && err != nil:
				t.Fatalf("refused: %v", err)
			case c.keyword != "" && (!errors.As(err, &te) || te.Keyword != c.keyword):
				t.Fatalf("got %v, want a refusal for %s", err, c.keyword)
			}
		})
	}
	for _, c := range []struct {
		name, playbook string
		files          map[string]string
	}{
		{"not YAML", "pb.yml", map[string]string{"pb.yml": "- name: [\n"}},
		{"not a list of plays", "pb.yml", map[string]string{"pb.yml": "name: x\n"}},
		{"an import leaving the repository", "pb.yml", map[string]string{"pb.yml": "- import_playbook: ../outside.yml\n"}},
		{"an import that is missing", "pb.yml", map[string]string{"pb.yml": "- import_playbook: nope.yml\n"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, c.files)
			var te *TemplatedError
			if err := guard(dir, c.playbook); !errors.As(err, &te) || te.Keyword != "" {
				t.Fatalf("got %v, want unreadable", err)
			}
		})
	}
}
