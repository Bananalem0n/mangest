package ansible

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
)

func realTasks(text string) []string {
	var r RealTasks
	for line := range strings.Lines(text) {
		r.Line(strings.TrimSuffix(line, "\n"))
	}
	return r.Names()
}

// The recordings are real dry runs (testdata/checkmode/README.md).
func TestRealTasksRecorded(t *testing.T) {
	for _, tc := range []struct {
		name string
		want []string
	}{
		{"dry-run", []string{
			// A role's task is named "role : task", as Ansible prints it.
			"r : Role forced",
			"Forced task",
			// Its name ends in "[CHECK MODE]", but the marker comes after
			// the name's closing bracket, and this banner has none there.
			"Sneaky [CHECK MODE]",
			"Two line\nname",
			// "Templated" is missing: Ansible marked it dry and it wrote
			// its file. UntrustedCheckMode is what warns of it.
			"Included forced",
			// Skipped on every host, but its banner says it would have
			// run for real; reading only banners errs towards listing it.
			"Skipped forced",
			"Forced handler",
			"Free forced",
		}},
		// "Odd ] [CHECK MODE" ran for real, and its banner is the one a dry
		// task named "Odd" prints: the output cannot tell them apart, so
		// it is read as dry.
		{"two-hosts", []string{"In a forced play", "In a forced block", "Looped forced"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := realTasks(recording(t, filepath.Join("..", "checkmode", tc.name)))
			if !slices.Equal(got, tc.want) {
				t.Errorf("RealTasks = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRealTasks(t *testing.T) {
	stars := " " + strings.Repeat("*", 20)
	for _, tc := range []struct {
		name string
		text string
		want []string
	}{
		{"nothing ran for real", "PLAY [p] [CHECK MODE]" + stars + "\nTASK [a] [CHECK MODE]" + stars + "\nok: [h]\n", []string{}},
		{"no output", "", []string{}},
		{"each once, in the order first seen",
			"TASK [b]" + stars + "\nTASK [a]" + stars + "\nTASK [b]" + stars + "\nRUNNING HANDLER [b]" + stars + "\n",
			[]string{"b", "a"}},
		{"a name ending in the marker, run for real", "TASK [x [CHECK MODE]]" + stars + "\n", []string{"x [CHECK MODE]"}},
		{"a name ending in the marker, run dry", "TASK [x [CHECK MODE]] [CHECK MODE]" + stars + "\n", []string{}},
		{"a name with brackets and stars", "TASK [a] ***]" + stars + "\n", []string{"a] ***"}},
		{"three stars at least", "TASK [" + strings.Repeat("n", 90) + "] ***\n", []string{strings.Repeat("n", 90)}},
		{"a line of a long name ending in stars",
			"TASK [first ***\nsecond]" + stars + "\nok: [h]\n", []string{"first ***\nsecond"}},
		{"colour and carriage returns", "\x1b[0;33mTASK [c]" + stars + "\x1b[0m\r\n", []string{"c"}},
		// Output that only looks like the start of a banner never hides the
		// next banner.
		{"an unfinished banner", "TASK [lost\nok: [h]\nPLAY RECAP" + stars + "\nTASK [d]" + stars + "\n", []string{"d"}},
		{"not at the start of the line", "  TASK [e]" + stars + "\nmsg: TASK [f]" + stars + "\n", []string{}},
		{"no stars", "TASK [g]\n", []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := realTasks(tc.text)
			if got == nil || !slices.Equal(got, tc.want) {
				t.Errorf("RealTasks = %#v, want %q", got, tc.want)
			}
		})
	}
}

// An unfinished banner is given up once it is longer than any banner
// mangest reads.
func TestRealTasksGivesUpALongBanner(t *testing.T) {
	var r RealTasks
	r.Line("TASK [never ends")
	line := strings.Repeat("x", 1024)
	for range maxBanner / len(line) {
		r.Line(line)
	}
	if r.banner.Len() != 0 || r.inside {
		t.Errorf("the banner was kept past %d bytes", maxBanner)
	}
	r.Line("y] ***")
	if got := r.Names(); len(got) != 0 {
		t.Errorf("RealTasks = %q, want none", got)
	}
}

// The check_mode values Ansible can mark dry while the task runs for real:
// local Ansible 2.21 printed " [CHECK MODE]" for each flagged form
// below and still ran the task. Every file here is valid YAML, so each is
// read as YAML: parsedLines must not fail, or the test would pass on the
// text fallback instead.
func TestUntrustedLines(t *testing.T) {
	for _, tc := range []struct {
		name string
		yaml string
		want []int
	}{
		// Templates.
		{"templated", "- name: Templated\n  check_mode: \"{{ dry | default(false) }}\"\n  ansible.builtin.debug: {msg: x}\n", []int{2}},
		{"in a flow mapping", "- {name: Flow, check_mode: \"{{ x }}\", ansible.builtin.debug: {msg: y}}\n", []int{1}},
		{"folded", "- name: Folded\n  check_mode: >-\n    {{ x }}\n", []int{2}},
		{"on the line below", "- name: Below\n  check_mode:\n    \"{{ y }}\"\n", []int{2}},
		{"quoted over two lines", "- name: Two lines\n  check_mode: \"{{\n    y }}\"\n", []int{2}},
		{"a quote that goes on at a smaller indent", "- hosts: all\n  tasks:\n    - name: q\n      check_mode: \"true and\n    {{ x }}\"\n", []int{4}},
		{"quoted key", "- name: Quoted key\n  \"check_mode\": '{{ w }}'\n", []int{2}},
		{"key written with escapes", `- "check\x5fmode": '{{ w }}'` + "\n", []int{1}},
		// An explicit key.
		{"explicit key", "- name: Write proof\n  ansible.builtin.copy:\n    content: proof\n    dest: '{{ mangest_artifacts_dir }}/proof.txt'\n" +
			"  ? check_mode\n  : '{{ false }}'\n", []int{5}},
		{"a statement", "- check_mode: \"{% if dry %}true{% endif %}\"\n", []int{1}},
		{"a Jinja comment, which renders as false", "- check_mode: \"{# off #}\"\n", []int{1}},
		{"written with escapes", `- check_mode: "\x7b\x7b false }}"` + "\n", []int{1}},
		{"through an alias", "- vars: {t: &t \"{{ x }}\"}\n- check_mode: *t\n", []int{2}},
		{"in a later document", "- check_mode: true\n---\n- check_mode: \"{{ x }}\"\n", []int{3}},
		{"line endings CRLF", "- name: c\r\n  check_mode: \"{{ c }}\"\r\n", []int{2}},
		// In a flow mapping indentation does not count, so the
		// value can sit below its key at the key's indent, or less.
		{"below its key in a flow mapping", `- hosts: localhost
  gather_facts: false
  tasks:
    - {name: Write in check mode,
       check_mode:
       "{{ false }}",
       ansible.builtin.copy: {content: ran, dest: "{{ proof_path }}"}}
`, []int{5}},
		{"less indented, after a comment", "- {name: Value less indented,\n     check_mode:\n   # a comment between them\n   '{{ false }}'}\n", []int{2}},
		// A tag on a line of its own.
		{"after a tag on its own line", `- hosts: all
  gather_facts: false
  tasks:
    - {name: Dry-run fixture,
       check_mode:
       !!str
       "{{ false }}",
       ansible.builtin.copy: {content: harmless, dest: "{{ mangest_artifacts_dir }}/proof.txt"}}
`, []int{5}},
		{"after a tag on its line", "- {name: Tagged value, check_mode:\n   !!str \"{{ false }}\"}\n", []int{1}},
		// Text that Ansible converts to false: as text it reads as dry.
		{"false in quotes", "- check_mode: \"false\" # a comment\n", []int{1}},
		{"no in quotes", "- check_mode: 'no'\n", []int{1}},
		{"n, which YAML 1.1 leaves as text", "- check_mode: n\n", []int{1}},
		{"F, the same", "- check_mode: F\n", []int{1}},
		{"tagged as text", "- check_mode: !!str false\n", []int{1}},
		{"spaces and capitals", "- check_mode: ' Off '\n", []int{1}},
		// Values mangest cannot read.
		{"encrypted", "- check_mode: !vault |\n    $ANSIBLE_VAULT;1.1;AES256\n    3030\n", []int{1}},
		{"encoded", "- check_mode: !!binary ZmFsc2U=\n", []int{1}},

		// A template next to the value is not in it.
		{"a template in a comment", "- check_mode: true # Do not replace this with \"{{ preview }}\".\n", nil},
		{"a template in a later entry",
			`- {name: Stay dry, check_mode: true, ansible.builtin.copy: {content: harmless, dest: "{{ mangest_artifacts_dir }}/proof.txt"}}` + "\n", nil},
		{"commented out", "- name: c\n  # check_mode: \"{{ commented }}\"\n  check_mode: false\n", nil},
		// Booleans and numbers have the marker exactly when the task runs
		// dry, and so does text that converts to true.
		{"booleans and numbers", "- check_mode: false\n- check_mode: no\n- check_mode: OFF\n- check_mode: 0\n" +
			"- check_mode: true\n- check_mode: \"yes\"\n- check_mode: !!bool 'false'\n- check_mode: !!int '0'\n", nil},
		{"a boolean under an explicit key", "- ? check_mode\n  : true\n- ?\n    check_mode\n  : false\n", nil},
		{"no value", "- name: Next key is not the value\n  check_mode:\n  vars:\n    z: \"{{ z }}\"\n", nil},
		{"no value in a flow mapping", "- {name: n, check_mode:\n   , ansible.builtin.debug: {msg: \"{{ not check_mode }}\"}}\n" +
			"- {name: m, check_mode:\n   }\n", nil},
		{"other keys", "- my_check_mode: \"{{ a }}\"\n  ansible_check_mode: 'no'\n  when: not ansible_check_mode\n", nil},
		// Ansible stops these tasks before they run: the value is not a
		// boolean.
		{"text that is not a boolean", "- check_mode: 'it''s\n    false'\n  ansible.builtin.debug: {msg: \"{{ not check_mode }}\"}\n", nil},
		{"a list or a mapping", "- check_mode: [\"{{ false }}\"]\n- check_mode: {a: \"{{ false }}\"}\n", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parsedLines(strings.NewReader(tc.yaml))
			if err != nil {
				t.Fatalf("parsedLines: %v", err)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("parsedLines = %v, want %v", got, tc.want)
			}
		})
	}
}

// A file mangest cannot read as YAML is read as text: every line that
// mentions check_mode where it could be a key counts, whatever its value,
// and so does the key of an explicit entry, on the line of its "?" or the
// next.
func TestUntrustedLinesOfText(t *testing.T) {
	broken := "- name: broken\n  check_mode: true\n  x: [unclosed\n  # check_mode: \"{{ c }}\"\n" +
		"  when: not ansible_check_mode\n- {\"check_mode\":false}\n" +
		"- ? check_mode\n  : '{{ e }}'\n- ?\n    check_mode\n  : '{{ f }}'\n- my_check_mode_x: 1\n"
	if _, err := parsedLines(strings.NewReader(broken)); err == nil {
		t.Fatal("the broken file reads as YAML, so this test no longer reads it as text")
	}
	path := filepath.Join(t.TempDir(), "broken.yml")
	if err := os.WriteFile(path, []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := untrustedLines(path)
	if want := []int{2, 6, 7, 10}; err != nil || !slices.Equal(got, want) {
		t.Errorf("untrustedLines = %v, %v; want %v", got, err, want)
	}
}

// A file bigger than 4 MiB, past which an earlier version read
// a file as text, is read as YAML all the same. The cases are
// an included file, where Ansible ran the task with the templated explicit
// key for real and kept the one with check_mode: true dry, and the same
// task after the padding, which the file must be read past to find.
func TestUntrustedLinesOfABigFile(t *testing.T) {
	const task = "- name: Write proof\n  ansible.builtin.copy:\n    content: proof\n    dest: '{{ mangest_artifacts_dir }}/proof.txt'\n"
	const templated = "  ? check_mode\n  : '{{ false }}'\n"
	padding := "# " + strings.Repeat("p", 4<<20) + "\n"
	for _, tc := range []struct {
		name, text string
		want       []int
	}{
		{"templated", task + templated + padding, []int{5}},
		{"true", task + "  check_mode: true\n" + padding, nil},
		{"templated after the padding", padding + task + templated, []int{6}},
	} {
		path := filepath.Join(t.TempDir(), "payload.yml")
		if err := os.WriteFile(path, []byte(tc.text), 0o644); err != nil {
			t.Fatal(err)
		}
		got, err := untrustedLines(path)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s: untrustedLines = %v, %v; want %v", tc.name, got, err, tc.want)
		}
	}
}

// Only a file that holds the word check_mode, or a backslash that can
// spell it in an escape, is parsed. The word is found wherever the reads
// split it.
func TestMayHoldCheckMode(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		want       bool
	}{
		{"the word", "- name: x\n  check_mode: true\n", true},
		{"a backslash", `- "check\x5fmode": true` + "\n", true},
		{"neither", "- ansible.builtin.debug: {msg: check mode}\n", false},
		{"nothing", "", false},
	} {
		for _, r := range []io.Reader{strings.NewReader(tc.text), iotest.OneByteReader(strings.NewReader(tc.text))} {
			if got, err := mayHoldCheckMode(r); err != nil || got != tc.want {
				t.Errorf("%s: mayHoldCheckMode = %v, %v; want %v", tc.name, got, err, tc.want)
			}
		}
	}
	for at := 64<<10 - len(keyWord); at <= 64<<10; at++ {
		text := strings.Repeat("p", at) + string(keyWord) + strings.Repeat("p", 64<<10)
		if got, err := mayHoldCheckMode(strings.NewReader(text)); err != nil || !got {
			t.Errorf("the word at byte %d: mayHoldCheckMode = %v, %v; want true", at, got, err)
		}
	}
	if got, err := mayHoldCheckMode(strings.NewReader(strings.Repeat("- {a: 1}\n", 100<<10))); err != nil || got {
		t.Errorf("a big file of neither: mayHoldCheckMode = %v, %v; want false", got, err)
	}
	broken := errors.New("broken disk")
	if _, err := mayHoldCheckMode(iotest.ErrReader(broken)); !errors.Is(err, broken) {
		t.Errorf("mayHoldCheckMode of a failing reader = %v, want %v", err, broken)
	}
}

func TestUntrustedCheckMode(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"site.yml":                "- name: a\n  check_mode: \"{{ a }}\"\n- name: b\n  check_mode: true\n- name: c\n  check_mode: 'no'\n",
		"roles/r/tasks/main.yaml": "- name: In a role\n  check_mode: '{{ r }}'\n",
		"Upper.YML":               "- check_mode: \"{{ u }}\"\n",
		"escaped.yml":             `- "check\x5fmode": "{{ e }}"` + "\n",
		"notes.txt":               "check_mode: \"{{ not yaml }}\"\n",
		"group_vars/all.yml":      "my_check_mode: \"{{ not a key }}\"\n",
		".git/hooks/x.yml":        "check_mode: \"{{ git }}\"\n",
		"inner/.git/x.yml":        "check_mode: \"{{ nested git }}\"\n",
	}
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// A link is not followed, so nothing outside root is read.
	outside := filepath.Join(t.TempDir(), "outside.yml")
	if err := os.WriteFile(outside, []byte("check_mode: \"{{ outside }}\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "link.yml")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(outside), filepath.Join(root, "linked-dir")); err != nil {
		t.Fatal(err)
	}

	got, err := UntrustedCheckMode(root)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Upper.YML:1", "escaped.yml:1", "roles/r/tasks/main.yaml:2", "site.yml:2", "site.yml:6"}
	if !slices.Equal(got, want) {
		t.Errorf("UntrustedCheckMode = %q, want %q", got, want)
	}
}

func TestUntrustedCheckModeFindsNone(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "site.yml"), []byte("- hosts: all\n  check_mode: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := UntrustedCheckMode(root)
	if err != nil || got != nil {
		t.Errorf("UntrustedCheckMode = %q, %v; want none", got, err)
	}
	got, err = UntrustedCheckMode(filepath.Join(root, "missing"))
	if err != nil || got != nil {
		t.Errorf("UntrustedCheckMode of a missing folder = %q, %v; want none", got, err)
	}
}
