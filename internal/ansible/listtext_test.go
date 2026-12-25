package ansible

import (
	"path/filepath"
	"strings"
	"testing"
)

// Acceptance (part): Ansible's text for a file it cannot read holds no
// value of the file, however short, whether a password or any other
// variable, even where Ansible quotes the file. The text still says what
// Ansible found wrong.
func TestListInventoryKeepsTheFileOutOfAnsibleText(t *testing.T) {
	needAnsible(t, "ansible-inventory")
	// Made up, and short: no length or name rule may let them through.
	const password, other = "zq7", "xv4"
	files := map[string]string{
		"bad.ini":      "[web]\nweb-1 ansible_password=" + password + " dummy_note=" + other + " " + other + "\n",
		"quote.ini":    "[web]\nweb-1 ansible_password=\"" + password + " dummy_note=" + other + "\n",
		"children.ini": "[web:children]\n" + password + " " + other + "\n",
		"section.ini":  "[" + other + ":" + password + "]\nweb-1\n",
		"vars.ini":     "[web:vars]\nansible_password " + password + "\ndummy_note " + other + "\n",
		"range.ini":    "[web]\n" + other + "-[1:" + password + "]\n",
		"children.yml": "all:\n  children:\n    " + password + ": " + other + "\n",
		"list.yml":     "all:\n  hosts:\n    - " + password + "\n    - " + other + "\n",
		"broken.yml":   "all:\n  hosts:\n    web-1:\n      ansible_password: " + password + "\n      dummy_note: " + other + "\n     bad: [\n",
		"tab.yml":      "all:\n  hosts:\n    web-1:\n\tansible_password: " + password + "\n",
		"plugin.yml":   "plugin: ansible.builtin.constructed\nansible_password: " + password + "\ndummy_note: " + other + "\n",
	}
	dir := listDir(t, files)
	for name := range files {
		_, err := listFile(t, dir, name)
		le := listErrorKind(t, err)
		if le.Kind != ListFailed || le.Output == "" {
			t.Errorf("%s: %+v, want ListFailed with Ansible's text", name, le)
			continue
		}
		for _, s := range []string{password, other, dir} {
			if strings.Contains(le.Output, s) || strings.Contains(err.Error(), s) {
				t.Errorf("%s: %q is in Ansible's text or the error:\n%s", name, s, le.Output)
			}
		}
		if !strings.Contains(le.Output, "Completely failed to parse inventory source "+name) {
			t.Errorf("%s: Ansible's text lost its own message:\n%s", name, le.Output)
		}
	}

	_, err := listFile(t, dir, "bad.ini")
	want := `[WARNING]: Failed to parse inventory with 'ansible_collections.ansible.builtin.plugins.inventory.ini' plugin: Failed to parse inventory: Expected key=value host variable assignment, got: …

Failed to parse inventory with 'ansible_collections.ansible.builtin.plugins.inventory.ini' plugin.

<<< caused by >>>

Failed to parse inventory: Expected key=value host variable assignment, got: …
Origin: bad.ini

[ERROR]: Completely failed to parse inventory source bad.ini

(… stands for text of the file, which mangest does not show.)`
	got := listErrorKind(t, err).Output
	// The older CLI has no cause chain or Origin frame.
	if strings.Contains(got, "\nERROR! Completely failed to parse inventory source bad.ini\n") {
		if !strings.HasPrefix(got, "Expected key=value host variable assignment, got: …\n") {
			t.Errorf("bad.ini: missing redacted assignment error: %q", got)
		}
	} else if got != want {
		t.Errorf("bad.ini: Ansible's text\n%s\nwant\n%s", got, want)
	}
}

func TestListOutputCore216(t *testing.T) {
	call := ListCall{Dir: "/srv/fixtures/example/inventory/checkout", File: "bad.ini"}
	const stderr = `[WARNING]:  * Failed to parse /srv/fixtures/example/inventory/checkout/bad.ini
with ini plugin: /srv/fixtures/example/inventory/checkout/bad.ini:2: Error
parsing host definition 'web-1 dummy="example': No closing quotation
[WARNING]: Unable to parse /srv/fixtures/example/inventory/checkout/bad.ini as
an inventory source
[WARNING]: No inventory was parsed, only implicit localhost is available`
	const want = `Error parsing host definition '…': …
[WARNING]: Unable to parse bad.ini as an inventory source
[WARNING]: No inventory was parsed, only implicit localhost is available

(… stands for text of the file, which mangest does not show.)`
	if got := listOutput(stderr, call); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestListOutputCore216Strict(t *testing.T) {
	call := ListCall{Dir: "/srv/fixtures/checkout/aaaaaaaaaaaaaaaaaaaaaaaaaa", File: "inventories/bad.ini"}
	const stderr = `[WARNING]:  * Failed to parse
/srv/fixtures/checkout/aaaaaaaaaaaaaaaaaaaaaaaaaa/inventories/bad.ini with
ansible_collections.ansible.builtin.plugins.inventory.ini plugin:
/srv/fixtures/checkout/aaaaaaaaaaaaaaaaaaaaaaaaaa/inventories/bad.ini:2: Error
parsing host definition 'web-1 dummy="example': No closing quotation
ERROR! Completely failed to parse inventory source /srv/fixtures/checkout/aaaaaaaaaaaaaaaaaaaaaaaaaa/inventories/bad.ini`
	const want = `Error parsing host definition '…': …
ERROR! Completely failed to parse inventory source inventories/bad.ini

(… stands for text of the file, which mangest does not show.)`
	if got := listOutput(stderr, call); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	assignment := strings.Replace(stderr, `Error
parsing host definition 'web-1 dummy="example': No closing quotation`,
		"Expected\nkey=value host variable assignment, got: example", 1)
	wantAssignment := strings.Replace(want, "Error parsing host definition '…': …", "Expected key=value host variable assignment, got: …", 1)
	if got := listOutput(assignment, call); got != wantAssignment {
		t.Errorf("got %q, want %q", got, wantAssignment)
	}
	unknown := strings.Replace(stderr, "ansible_collections.ansible.builtin", "ansible_collections.example.other", 1)
	if got := listOutput(unknown, call); strings.Contains(got, "Error parsing host definition") || strings.Contains(got, "example") {
		t.Errorf("unexpected plugin diagnostic: %q", got)
	}
}

// The text is rebuilt from Ansible's own messages: a line that is none of
// them is left out, and a part that quotes the file becomes "…".
func TestListOutput(t *testing.T) {
	dir := t.TempDir()
	call := ListCall{Dir: dir, File: "inventories/lab.yml"}
	abs := filepath.Join(dir, "inventories", "lab.yml")
	long := "Expected group name, got: " + strings.Repeat("s", maxDiagnosticLine)
	stderr := strings.Join([]string{
		"[WARNING]: Failed to parse inventory with 'ansible_collections.ansible.builtin.plugins.inventory.yaml' plugin: YAML parsing failed: While parsing a block mapping did not find expected key.",
		"",
		"YAML parsing failed: Found character 'q' that cannot start any token.",
		"Origin: " + abs + ":3:5",
		"",
		"1 all:",
		"2   hosts:",
		"3     web-1: {ansible_password: zq7}",
		"      ^ column 5",
		"",
		"Origin: /etc/hosts:1:1",
		"Origin: <inventory plugin 'ansible_collections.ansible.builtin.plugins.inventory.yaml' with source '" + abs + "'>",
		"Origin: <inventory plugin 'ansible_collections.ansible.builtin.plugins.inventory.script' with source '" + abs + "'>",
		`Invalid "hosts" entry for "zq7" group, requires a dictionary, found "<class 'list'>" instead.`,
		`Invalid "secrets" entry for "zq7" group, requires a dictionary, found "<class 'list'>" instead.`,
		"[WARNING]: [WARNING]: [WARNING]: Parsed empty YAML file",
		"[WARNING]: [WARNING]: [WARNING]: [WARNING]: Parsed empty YAML file",
		"zq7 xv4",
		long,
		"[ERROR]: Completely failed to parse inventory source " + abs,
		"",
	}, "\n")
	want := `[WARNING]: Failed to parse inventory with 'ansible_collections.ansible.builtin.plugins.inventory.yaml' plugin: YAML parsing failed: While parsing a block mapping did not find expected key.

YAML parsing failed: …
Origin: inventories/lab.yml:3:5

Origin: <inventory plugin 'ansible_collections.ansible.builtin.plugins.inventory.yaml' with source 'inventories/lab.yml'>
Invalid "hosts" entry for "…" group, requires a dictionary, found "…" instead.
[WARNING]: [WARNING]: [WARNING]: Parsed empty YAML file
[ERROR]: Completely failed to parse inventory source inventories/lab.yml

(… stands for text of the file, which mangest does not show. mangest left out 10 lines of Ansible's text that it does not recognise, since they may quote the file.)`
	if got := listOutput(stderr, call); got != want {
		t.Errorf("output\n%s\nwant\n%s", got, want)
	}

	if got := listOutput("", call); got != "" {
		t.Errorf("no text gave %q", got)
	}
	if got := listOutput("ansible_password zq7\n", call); got != "(mangest left out 1 line of Ansible's text that it does not recognise, since it may quote the file.)" {
		t.Errorf("one unknown line gave %q", got)
	}
}
