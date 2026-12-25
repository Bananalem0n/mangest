//go:build unix

package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"mangest/internal/ansible"
)

// readExited is a unit whose run-exec ended with status 0.
const readExited = "ActiveState=active\nSubState=exited\nResult=success\nExecMainCode=1\nExecMainStatus=0\nInvocationID=" +
	"0123456789abcdef0123456789abcdef\n"

// The key reaches the unit only as the LoadCredential source of its own
// scratch instance, leading zeroes kept, with the generated host, the
// server's one host key and an empty checkout; the source is gone as soon
// as the unit starts, and on every failure.
func TestReadSSHModuleCredentialLifecycle(t *testing.T) {
	for _, fail := range []string{"", "start", "stop"} {
		t.Run("fail="+fail, func(t *testing.T) {
			data := t.TempDir()
			const key = "-----BEGIN OPENSSH PRIVATE KEY-----\nsynthetic test text, not a key\n-----END OPENSSH PRIVATE KEY-----\n"
			known := []byte("[192.0.2.10]:2222 ssh-ed25519 " + readSSHHostKey + "\n")
			var inst string
			var started, stopped, gone bool
			m := &Systemd{GroupID: os.Getgid()}
			m.Control = func(_ context.Context, args ...string) (string, error) {
				name := strings.TrimSuffix(strings.TrimPrefix(args[len(args)-1], "mangest-run@"), ".service")
				if inst == "" {
					inst = name
				}
				if name != inst || !strings.HasPrefix(inst, "00") || !readInstance(inst) {
					t.Fatalf("unit %q, want the read's own instance", args[len(args)-1])
				}
				dir := filepath.Join(data, "runs", inst)
				switch args[0] {
				case "show":
					if started && !stopped {
						if _, err := os.Lstat(filepath.Join(dir, ".secrets")); !errors.Is(err, os.ErrNotExist) {
							t.Errorf("the key source is still there once the unit started: %v", err)
						}
						gone = true
						return readExited, nil
					}
					return inactive, nil
				case "start":
					started = true
					checkReadSSHStaged(t, dir, inst, key, known)
					if fail == "start" {
						return "", errors.New("start denied")
					}
					writeReadFIFO(t, filepath.Join(dir, "out.fifo"), `{"plays": [{"tasks": [{"hosts": {"web-1": {"ping": "pong"}}}]}]}`)
					return "", nil
				case "stop":
					stopped = true
					if fail == "stop" {
						return "", errors.New("stop denied")
					}
					return "", nil
				}
				t.Fatal(args)
				return "", nil
			}
			reads := &Reads{DataDir: data, Manager: m}
			call := ansible.ModuleCall{Host: ansible.Host{Name: "web-1", Connection: ansible.ConnectionSSH, Address: "192.0.2.10", User: "deploy", Port: 2222},
				Module: "ansible.builtin.ping"}
			res, err := reads.SSHModule(t.Context(), call, key, known)
			if !started {
				t.Fatal("the unit never started")
			}
			dir := filepath.Join(data, "runs", inst)
			for _, p := range []string{filepath.Join(dir, ".secrets"), filepath.Join(dir, "1", ".secrets")} {
				if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s is left: %v", p, err)
				}
			}
			switch fail {
			case "":
				if err != nil || res.ExitCode != 0 || res.Host == nil || res.Host.Ping != "pong" || res.Output != "" || !gone {
					t.Fatalf("%+v %v, polled after start %v", res, err, gone)
				}
				if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("scratch left: %v", err)
				}
			case "start":
				if !errors.Is(err, ErrReadIsolation) || errors.Is(err, ErrUnconfirmed) {
					t.Fatal(err)
				}
				if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("scratch left: %v", err)
				}
			case "stop":
				if !errors.Is(err, ErrUnconfirmed) {
					t.Fatal(err)
				}
				if _, err := os.Lstat(dir); err != nil {
					t.Errorf("an unconfirmed stop must keep the rest of the scratch: %v", err)
				}
			}
		})
	}
}

func checkReadSSHStaged(t *testing.T, dir, inst, key string, known []byte) {
	t.Helper()
	keyPath := "/run/credentials/mangest-run@" + inst + ".service/run_ssh"
	entries, err := os.ReadDir(filepath.Join(dir, ".secrets"))
	if err != nil || len(entries) != 1 || entries[0].Name() != "ssh" {
		t.Fatalf("credential source %v: %v", entries, err)
	}
	info, err := os.Lstat(filepath.Join(dir, ".secrets", "ssh"))
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		t.Fatalf("credential source file %v: %v", info, err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, ".secrets", "ssh")); err != nil || string(b) != key {
		t.Fatalf("credential source %q: %v", b, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "spec.json"))
	if err != nil {
		t.Fatal(err)
	}
	var spec Spec
	if err := json.Unmarshal(raw, &spec); err != nil || spec.Read == nil || spec.Read.Op != "ssh_ping" || spec.Read.Instance != inst || spec.Config {
		t.Fatalf("spec %s: %v", raw, err)
	}
	argv, _, err := decodeSpec(raw)
	if err != nil || !slices.Contains(argv, keyPath) || !slices.Contains(argv, "/work/ro/inventory.json") {
		t.Fatalf("argv %q: %v", argv, err)
	}
	if src, err := os.ReadDir(filepath.Join(dir, "src")); err != nil || len(src) != 0 {
		t.Fatalf("checkout of an ssh check holds %v: %v", src, err)
	}
	if info, err := os.Lstat(filepath.Join(dir, "ro", "known_hosts")); err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0640 {
		t.Fatalf("known_hosts %v: %v", info, err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "ro", "known_hosts")); err != nil || string(b) != string(known) {
		t.Fatalf("known_hosts %q: %v", b, err)
	}
	if info, err := os.Lstat(filepath.Join(dir, "ro", "ansible.cfg")); err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0640 || info.Size() != 0 {
		t.Fatalf("ansible.cfg %v: %v", info, err)
	}
	if info, err := os.Lstat(filepath.Join(dir, "ro", "inventory.json")); err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0640 {
		t.Fatalf("inventory.json %v: %v", info, err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "ro", "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	var inv map[string]map[string]json.RawMessage
	var hosts map[string]map[string]any
	if err := json.Unmarshal(b, &inv); err != nil || len(inv) != 1 || len(inv["all"]) != 1 {
		t.Fatalf("inventory %s: %v", b, err)
	}
	if err := json.Unmarshal(inv["all"]["hosts"], &hosts); err != nil || len(hosts) != 1 {
		t.Fatalf("inventory %s: %v", b, err)
	}
	v := hosts["web-1"]
	if v["ansible_connection"] != "ssh" || v["ansible_host"] != "192.0.2.10" || v["ansible_user"] != "deploy" ||
		v["ansible_port"] != float64(2222) || v["ansible_ssh_private_key_file"] != keyPath || len(v) != 6 {
		t.Fatalf("generated host %v", v)
	}
}

func writeReadFIFO(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestReadSSHKeyscanCredentialFreeCheckoutFreeAndFiltered(t *testing.T) {
	for _, tc := range []struct {
		name     string
		port     int
		fifo     string
		exitCode string
		wantErr  bool
		wantLine string
	}{
		{
			name:     "valid key filters comments and noise",
			port:     2222,
			fifo:     "# 192.0.2.10:2222 SSH-2.0-OpenSSH_9.0\nSECRET_BANNER_NOISE\n[192.0.2.10]:2222 ssh-ed25519 " + readSSHHostKey + "\n",
			exitCode: "0",
			wantLine: "[192.0.2.10]:2222 ssh-ed25519 " + readSSHHostKey,
		},
		{
			name: "filters mismatched host and unbracketed or wrong port",
			port: 2222,
			fifo: "192.0.2.10 ssh-ed25519 " + readSSHHostKey + "\n" +
				"192.0.2.11 ssh-ed25519 " + readSSHHostKey + "\n" +
				"[192.0.2.10]:2200 ssh-ed25519 " + readSSHHostKey + "\n" +
				"[192.0.2.10]:2222 ssh-ed25519 " + readSSHHostKey + "\n",
			exitCode: "0",
			wantLine: "[192.0.2.10]:2222 ssh-ed25519 " + readSSHHostKey,
		},
		{
			name:     "port 22 binds unbracketed host",
			port:     22,
			fifo:     "[192.0.2.10]:22 ssh-ed25519 " + readSSHHostKey + "\n192.0.2.10 ssh-ed25519 " + readSSHHostKey + "\n",
			exitCode: "0",
			wantLine: "192.0.2.10 ssh-ed25519 " + readSSHHostKey,
		},
		{
			name:     "nonzero exit exposes no raw output",
			port:     2222,
			fifo:     "SECRET_STDERR_LEAK\n",
			exitCode: "1",
			wantErr:  true,
		},
		{
			name:     "nonzero exit fails closed even with partial valid key",
			port:     2222,
			fifo:     "[192.0.2.10]:2222 ssh-ed25519 " + readSSHHostKey + "\n",
			exitCode: "1",
			wantErr:  true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := t.TempDir()
			var inst string
			var started, stopped bool
			m := &Systemd{GroupID: os.Getgid()}
			m.Control = func(_ context.Context, args ...string) (string, error) {
				name := strings.TrimSuffix(strings.TrimPrefix(args[len(args)-1], "mangest-run@"), ".service")
				if inst == "" {
					inst = name
				}
				dir := filepath.Join(data, "runs", inst)
				switch args[0] {
				case "show":
					if started && !stopped {
						return "ActiveState=active\nSubState=exited\nResult=success\nExecMainCode=1\nExecMainStatus=" + tc.exitCode + "\nInvocationID=0123456789abcdef0123456789abcdef\n", nil
					}
					return inactive, nil
				case "start":
					started = true
					if entries, err := os.ReadDir(filepath.Join(dir, ".secrets")); err != nil || len(entries) != 0 {
						t.Fatalf("keyscan got credentials %v: %v", entries, err)
					}
					if src, err := os.ReadDir(filepath.Join(dir, "src")); err != nil || len(src) != 0 {
						t.Fatalf("keyscan got checkout %v: %v", src, err)
					}
					writeReadFIFO(t, filepath.Join(dir, "out.fifo"), tc.fifo)
					return "", nil
				case "stop":
					stopped = true
					return "", nil
				}
				return "", nil
			}
			reads := &Reads{DataDir: data, Manager: m}
			lines, err := reads.SSHKeyscan(t.Context(), "192.0.2.10", tc.port)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				if strings.Contains(err.Error(), "SECRET_STDERR_LEAK") {
					t.Fatalf("error exposed raw output: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(lines) != 1 || lines[0] != tc.wantLine {
				t.Fatalf("got %q, want [%q]", lines, tc.wantLine)
			}
		})
	}
}
