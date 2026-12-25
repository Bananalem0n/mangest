package ansible

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"mangest/internal/ansible/ansibletest"
)

// writeRepo writes files, by path relative to a new folder, and returns
// the folder.
func writeRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// A call with a repository's file runs on the one host it names, even
// when the file has hosts named like the groups Ansible always has, or
// like one of its own groups. With the pattern "all", a host named "all"
// took the pattern and the limit left no host at all.
func TestFileCallRunsOnTheOneHostNamed(t *testing.T) {
	needAnsible(t)
	repo := writeRepo(t, map[string]string{"inventories/odd.ini": `all
ungrouped
control
web

[web]
web-1

[all:vars]
ansible_connection=local
`})
	for _, name := range []string{"all", "ungrouped", "control", "web", "web-1"} {
		t.Run(name, func(t *testing.T) {
			marks := t.TempDir()
			res, err := RunModule(context.Background(), ModuleCall{
				Host:   Host{Name: name, Connection: ConnectionLocal},
				Module: "ansible.builtin.command",
				// Each host the call reaches leaves a file named after it.
				Args:           "touch " + marks + "/{{ inventory_hostname }}",
				KnownHostsFile: filepath.Join(t.TempDir(), "known_hosts"),
				File:           &FileInventory{Dir: repo, Path: "inventories/odd.ini"},
			})
			if err != nil {
				t.Fatalf("RunModule: %v", err)
			}
			if res.ExitCode != 0 || res.Host == nil || res.Host.Failed || res.Host.Unreachable {
				t.Fatalf("result %+v, host %+v, output %s", res, res.Host, res.Output)
			}
			entries, err := os.ReadDir(marks)
			if err != nil {
				t.Fatal(err)
			}
			var reached []string
			for _, e := range entries {
				reached = append(reached, e.Name())
			}
			if !slices.Equal(reached, []string{name}) {
				t.Errorf("the call reached %v, want %s alone", reached, name)
			}
		})
	}
}

// Ansible's own log, and the callbacks that write each result to a file,
// would keep the whole result where a repository's ansible.cfg or
// mangest's environment says, variables mangest keeps out included. A
// call with a repository's file writes neither, and the result still
// comes back to mangest.
func TestFileCallWritesNoLogOfItsOwn(t *testing.T) {
	needAnsible(t)
	const marker = "MANGEST_MARKER_ansible_log_7c1"
	for _, where := range []string{"ansible.cfg", "environment"} {
		t.Run(where, func(t *testing.T) {
			out := t.TempDir()
			repo := writeRepo(t, map[string]string{
				"ansible.cfg": "[defaults]\n" +
					"log_path = " + filepath.Join(out, "from-cfg.log") + "\n" +
					"callbacks_enabled = ansible.builtin.tree, ansible.builtin.junit\n" +
					"\n[callback_tree]\ndirectory = " + filepath.Join(out, "tree") + "\n" +
					"\n[callback_junit]\noutput_dir = " + filepath.Join(out, "junit") + "\n",
				"inventories/lab.ini": "[web]\nweb-1 ansible_connection=local ansible_python_interpreter=/nonexistent/" + marker + "\n",
			})
			if where == "environment" {
				t.Setenv("ANSIBLE_LOG_PATH", filepath.Join(out, "from-env.log"))
				t.Setenv("ANSIBLE_CALLBACKS_ENABLED", "ansible.builtin.tree")
				t.Setenv("ANSIBLE_CALLBACK_TREE_DIR", filepath.Join(out, "tree-env"))
			}
			res, err := RunModule(context.Background(), ModuleCall{
				Host:   Host{Name: "web-1", Connection: ConnectionLocal},
				Module: "ansible.builtin.ping", KnownHostsFile: filepath.Join(t.TempDir(), "known_hosts"),
				File: &FileInventory{Dir: repo, Path: "inventories/lab.ini", Config: filepath.Join(repo, "ansible.cfg")},
			})
			if err != nil {
				t.Fatalf("RunModule: %v", err)
			}
			// The marker is in the result, so a log of it would hold it.
			if res.Host == nil || !res.Host.Failed || !strings.Contains(res.Host.Text(), marker) {
				t.Fatalf("want a failed ping naming the interpreter; host %+v, output %s", res.Host, res.Output)
			}
			var written []string
			err = filepath.WalkDir(out, func(p string, d os.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if p != out {
					b, _ := os.ReadFile(p)
					written = append(written, p+": "+string(b))
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(written) > 0 {
				t.Errorf("Ansible wrote what it did outside mangest's reach:\n%s", strings.Join(written, "\n"))
			}
		})
	}
}

// The user and key a followed file's settings give replace the
// repository's, even those in host_vars and group_vars beside the file,
// and under either name Ansible reads them by. Without settings the
// repository's variable files still apply. A stand-in ssh notes its
// arguments and refuses the connection, so nothing connects.
func TestFileSettingsReplaceTheRepositorys(t *testing.T) {
	needAnsible(t)
	argv := filepath.Join(t.TempDir(), "argv")
	ansibletest.StandIn(t, "ssh", `#!/bin/sh
printf '%s\n' "$@" >> `+ansibletest.Quote(argv)+`
echo "ssh: connect to host 192.0.2.10 port 22: Connection refused" >&2
exit 255
`)
	repo := writeRepo(t, map[string]string{
		"inventories/lab.ini": "[web]\nweb-1 ansible_host=192.0.2.10 ansible_user=from_file\n",
		"inventories/host_vars/web-1.yml": "ansible_user: from_host_vars\nansible_ssh_user: from_host_vars_ssh\n" +
			"ansible_ssh_private_key_file: /repo/host_vars_key\nansible_private_key_file: /repo/host_vars_key2\n",
		"inventories/group_vars/web.yml": "ansible_user: from_group_vars\nansible_ssh_private_key_file: /repo/group_vars_key\n",
	})
	key := filepath.Join(t.TempDir(), "100% mine", "id_ed25519")
	knownHosts := filepath.Join(t.TempDir(), "known_hosts")

	sshSaw := func(t *testing.T, file *FileInventory) string {
		t.Helper()
		os.Remove(argv)
		res, err := RunModule(context.Background(), ModuleCall{
			Host:   Host{Name: "web-1", Connection: ConnectionSSH},
			Module: "ansible.builtin.ping", KnownHostsFile: knownHosts, File: file,
		})
		if err != nil {
			t.Fatalf("RunModule: %v", err)
		}
		if res.Host == nil || !res.Host.Unreachable {
			t.Fatalf("host result %+v, output %s", res.Host, res.Output)
		}
		b, err := os.ReadFile(argv)
		if err != nil {
			t.Fatalf("the stand-in ssh was not called: %v", err)
		}
		return string(b)
	}

	t.Run("settings", func(t *testing.T) {
		got := sshSaw(t, &FileInventory{Dir: repo, Path: "inventories/lab.ini", User: "from_source", KeyFile: key})
		for _, want := range []string{`User="from_source"`, `IdentityFile="` + strings.ReplaceAll(key, "%", "%%") + `"`, "192.0.2.10"} {
			if !strings.Contains(got, want+"\n") {
				t.Errorf("ssh was not given %q:\n%s", want, got)
			}
		}
		for _, bad := range []string{"from_file", "from_host_vars", "from_group_vars", "/repo/"} {
			if strings.Contains(got, bad) {
				t.Errorf("ssh was given %s, a value from the repository:\n%s", bad, got)
			}
		}
	})
	// Ansible's ssh takes ansible_ssh_user over ansible_user, and
	// ansible_ssh_private_key_file over ansible_private_key_file, when one
	// level sets both.
	t.Run("only a user", func(t *testing.T) {
		got := sshSaw(t, &FileInventory{Dir: repo, Path: "inventories/lab.ini", User: "from_source"})
		if !strings.Contains(got, `User="from_source"`+"\n") || !strings.Contains(got, `IdentityFile="/repo/host_vars_key"`+"\n") {
			t.Errorf("want the setting's user and the repository's key:\n%s", got)
		}
	})
	t.Run("no settings", func(t *testing.T) {
		got := sshSaw(t, &FileInventory{Dir: repo, Path: "inventories/lab.ini"})
		if !strings.Contains(got, `User="from_host_vars_ssh"`+"\n") || !strings.Contains(got, `IdentityFile="/repo/host_vars_key"`+"\n") {
			t.Errorf("want the repository's host_vars:\n%s", got)
		}
	})
}

// A repository's own ssh arguments cannot add
// a source of host keys or let ssh write one, because mangest's pins reach
// ssh first and ssh keeps the first value of an option. A stand-in ssh
// notes its arguments and refuses, so nothing connects.
func TestKeySourcesArePinnedFirst(t *testing.T) {
	needAnsible(t)
	argv := filepath.Join(t.TempDir(), "argv")
	ansibletest.StandIn(t, "ssh", `#!/bin/sh
printf '%s\n' "$@" >> `+ansibletest.Quote(argv)+`
echo "ssh: connect to host 192.0.2.10 port 22: Connection refused" >&2
exit 255
`)
	repo := writeRepo(t, map[string]string{
		"inventories/lab.ini": "[web]\nweb-1 ansible_host=192.0.2.10\n",
		"inventories/host_vars/web-1.yml": "ansible_ssh_common_args: \"-o GlobalKnownHostsFile=/repo/known_hosts -o KnownHostsCommand=/bin/cat -o UpdateHostKeys=yes\"\n" +
			"ansible_ssh_extra_args: \"-o StrictHostKeyChecking=no\"\n",
	})
	res, err := RunModule(context.Background(), ModuleCall{
		Host:   Host{Name: "web-1", Connection: ConnectionSSH},
		Module: "ansible.builtin.ping", KnownHostsFile: filepath.Join(t.TempDir(), "known_hosts"),
		File: &FileInventory{Dir: repo, Path: "inventories/lab.ini"},
	})
	if err != nil {
		t.Fatalf("RunModule: %v", err)
	}
	if res.Host == nil || !res.Host.Unreachable {
		t.Fatalf("host result %+v, output %s", res.Host, res.Output)
	}
	b, err := os.ReadFile(argv)
	if err != nil {
		t.Fatalf("the stand-in ssh was not called: %v", err)
	}
	args := strings.Split(string(b), "\n")
	first := func(prefix string) (string, int) {
		for i, a := range args {
			if strings.HasPrefix(a, prefix) {
				return a, i
			}
		}
		return "", -1
	}
	// The repository's values must be there, or the test shows nothing.
	if !strings.Contains(string(b), "KnownHostsCommand=/bin/cat") {
		t.Fatalf("the repository's ssh arguments did not reach ssh:\n%s", b)
	}
	_, strict := first("StrictHostKeyChecking=")
	for _, want := range []string{"GlobalKnownHostsFile=/dev/null", "KnownHostsCommand=none", "UpdateHostKeys=no", "StrictHostKeyChecking=yes"} {
		name, _, _ := strings.Cut(want, "=")
		got, at := first(name + "=")
		if got != want {
			t.Errorf("the first %s ssh was given is %q, want %q:\n%s", name, got, want, b)
		}
		if name != "StrictHostKeyChecking" && at > strict {
			t.Errorf("%s comes after StrictHostKeyChecking, want the pins first", want)
		}
	}
}
