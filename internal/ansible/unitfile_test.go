//go:build unix

package ansible

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeUnitFile(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "hosts.yml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestCheckUnitFileAccepts(t *testing.T) {
	body := "---\n# comment\nall:\n  vars:\n    ansible_python_interpreter: auto_silent\n    region: 'eu ''west'''  # note\n  hosts:\n    web-1:\n      ansible_host: 192.0.2.10\n      ansible_port: 2222\n      ansible_user: deploy\n      ansible_connection: ssh\n    10.0.0.5:\n  children:\n    db:\n      hosts:\n        db.example:\n          role: primary\n        web-1:\n    empty:\n"
	names, err := CheckUnitFile(writeUnitFile(t, body), "hosts.yml")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"10.0.0.5", "db.example", "web-1"}; !slices.Equal(names, want) {
		t.Fatal(names)
	}
}

func TestCheckUnitFileRefuses(t *testing.T) {
	const secret = "synthetic-only-value-58213"
	cases := map[string]string{
		"reserved host": "all:\n  hosts:\n    all:\n",
		"group alias":   "all:\n  hosts:\n    db:\n  children:\n    db:\n      hosts:\n        other:\n",
		"secret":        "all:\n  hosts:\n    web-1:\n      db_password: " + secret + "\n",
		"secret group":  "all:\n  vars:\n    api_token: " + secret + "\n  hosts:\n    web-1:\n",
		"key path":      "all:\n  hosts:\n    web-1:\n      ansible_ssh_private_key_file: /keys/id\n",
		"ssh args":      "all:\n  hosts:\n    web-1:\n      ansible_ssh_common_args: -o StrictHostKeyChecking=no\n",
		"host keys":     "all:\n  hosts:\n    web-1:\n      ansible_host_key_checking: false\n",
		"template":      "all:\n  hosts:\n    web-1:\n      note: a{{ lookup('pipe','id') }}\n",
		"vault tag":     "all:\n  hosts:\n    web-1:\n      note: !vault |\n        $ANSIBLE_VAULT;1.1;AES256\n",
		"unsafe tag":    "all:\n  hosts:\n    web-1:\n      note: !unsafe x\n",
		"anchor":        "all:\n  vars:\n    base: &b x\n  hosts:\n    web-1:\n      other: *b\n",
		"flow":          "all:\n  hosts:\n    web-1: {ansible_host: x}\n",
		"flow value":    "all:\n  hosts:\n    web-1:\n      opts: [a, b]\n",
		"nested":        "all:\n  hosts:\n    web-1:\n      opts:\n        db_password: " + secret + "\n",
		"list":          "all:\n  hosts:\n    web-1:\n      opts:\n      - a\n",
		"double quote":  "all:\n  hosts:\n    web-1:\n      note: \"a\\x41\"\n",
		"block scalar":  "all:\n  hosts:\n    web-1:\n      note: |\n        text\n",
		"continued":     "all:\n  hosts:\n    web-1:\n      note: a\n        b\n",
		"open quote":    "all:\n  hosts:\n    web-1:\n      note: 'a\n        b'\n",
		"child of text": "all:\n  hosts:\n    web-1: x\n",
		"bad indent":    "all:\n  hosts:\n    web-1:\n   web-2:\n",
		"indented root": "  all:\n    hosts:\n      web-1:\n",
		"tab":           "all:\n\thosts:\n",
		"duplicate":     "all:\n  hosts:\n    web-1:\n    web-1:\n",
		"bool key":      "all:\n  hosts:\n    yes:\n",
		"numeric key":   "all:\n  hosts:\n    1.5:\n",
		"range":         "all:\n  hosts:\n    web[1:3]:\n",
		"merge":         "all:\n  hosts:\n    web-1:\n      <<: x\n",
		"group key":     "all:\n  hosts:\n    web-1:\n  plugin: x\n",
		"plugin":        "plugin: ansible.builtin.constructed\n",
		"second doc":    "all:\n  hosts:\n    web-1:\n---\nall:\n",
		"line sep":      "all:\n  hosts:\n    web-1:\n      note: a\u2028b: c\n",
		"no host":       "all:\n  vars:\n    region: eu\n",
		"script":        "#!/bin/sh\nall:\n  hosts:\n    web-1:\n",
		"bad var":       "all:\n  hosts:\n    web-1:\n      my-var: x\n",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := CheckUnitFile(writeUnitFile(t, body), "hosts.yml")
			var ue *UnitFileError
			if !errors.As(err, &ue) {
				t.Fatalf("accepted or wrong error: %v", err)
			}
			if strings.Contains(ue.Reason, secret) {
				t.Fatal("reason holds a value from the file")
			}
		})
	}
}

func TestCheckUnitFileLinksAndModes(t *testing.T) {
	dir := writeUnitFile(t, "all:\n  hosts:\n    web-1:\n")
	if err := os.Chmod(filepath.Join(dir, "hosts.yml"), 0o700); err != nil {
		t.Fatal(err)
	}
	var ue *UnitFileError
	if _, err := CheckUnitFile(dir, "hosts.yml"); !errors.As(err, &ue) {
		t.Fatal("executable file accepted", err)
	}
	outside := writeUnitFile(t, "all:\n  hosts:\n    web-1:\n")
	inside := t.TempDir()
	if err := os.Symlink(filepath.Join(outside, "hosts.yml"), filepath.Join(inside, "hosts.yml")); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckUnitFile(inside, "hosts.yml"); err == nil {
		t.Fatal("followed a link outside the folder")
	}
}

func TestVarsFoldersAndTransport(t *testing.T) {
	dir := t.TempDir()
	if found, err := VarsFolders(dir); err != nil || found {
		t.Fatal(found, err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "play", "group_vars"), 0o700); err != nil {
		t.Fatal(err)
	}
	if found, err := VarsFolders(dir); err != nil || found {
		t.Fatal("an empty folder holds no variables", found, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "play", "group_vars", "all.yml"), []byte("$ANSIBLE_VAULT;1.1;AES256\n00\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if found, err := VarsFolders(dir); err != nil || !found {
		t.Fatal("encrypted variables not found", found, err)
	}
	cfg := filepath.Join(dir, "ansible.cfg")
	for body, want := range map[string]bool{
		"[defaults]\nremote_port = 22\n":       false,
		"[defaults]\n# transport = paramiko\n": false,
		"[defaults]\ntransport = paramiko\n":   true,
		"[defaults]\n  Transport: local\n":     true,
	} {
		if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := ConfigSetsTransport(cfg); err != nil || got != want {
			t.Errorf("%q: %v %v", body, got, err)
		}
	}
}
