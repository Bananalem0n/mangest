//go:build unix

package servers

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"mangest/internal/ansible"
	"mangest/internal/credentials"
	"mangest/internal/sandbox"
	"mangest/internal/secrets"
	"mangest/internal/store"
)

const isolatedSSHExited = "ActiveState=active\nSubState=exited\nResult=success\nExecMainCode=1\nExecMainStatus=0\nInvocationID=" +
	"0123456789abcdef0123456789abcdef\n"

const isolatedSSHIdle = "ActiveState=inactive\nSubState=dead\nResult=success\nExecMainCode=0\nExecMainStatus=0\nInvocationID=\n"

// isolatedSSHListed is ansible-inventory's answer for a file giving web-1
// as saved.
const isolatedSSHListed = `{"_meta": {"hostvars": {"web-1": {"ansible_host": "192.0.2.10", "ansible_port": 2222, "ansible_user": "deploy"}}},
	"all": {"children": ["ungrouped"]}, "ungrouped": {"hosts": ["web-1"]}}`

// isolatedSSHExport writes a followed file into an export.
type isolatedSSHExport struct{}

func (isolatedSSHExport) Export(_ context.Context, _ int64, _, dest string) error {
	if err := os.MkdirAll(filepath.Join(dest, "inventory"), 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dest, "inventory", "hosts.ini"), []byte("web-1 ansible_host=192.0.2.10 ansible_port=2222 ansible_user=deploy\n"), 0o600)
}

// isolatedSSHUnits stands in for systemd: each read instance is checked
// as it starts, and answers with the output its op is given.
type isolatedSSHUnits struct {
	t       *testing.T
	data    string
	key     string
	known   string
	replies map[string]string
	ops     []string
	started map[string]bool
	stopped map[string]bool
	ssh     map[string]bool
}

func (u *isolatedSSHUnits) control(_ context.Context, args ...string) (string, error) {
	t := u.t
	inst := strings.TrimSuffix(strings.TrimPrefix(args[len(args)-1], "mangest-run@"), ".service")
	if !strings.HasPrefix(inst, "00") || strings.Trim(inst, "0123456789") != "" {
		t.Errorf("unit %q is not a read instance", args[len(args)-1])
		return "", errors.New("not a read instance")
	}
	dir := filepath.Join(u.data, "runs", inst)
	switch args[0] {
	case "show":
		if u.started[inst] && !u.stopped[inst] {
			_, err := os.Lstat(filepath.Join(dir, ".secrets"))
			if u.ssh[inst] && !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the key source is there once %s started: %v", inst, err)
			}
			return isolatedSSHExited, nil
		}
		return isolatedSSHIdle, nil
	case "start":
		u.started[inst] = true
		op := u.check(dir, inst)
		u.ssh[inst] = op != "inventory"
		u.ops = append(u.ops, op)
		f, err := os.OpenFile(filepath.Join(dir, "out.fifo"), os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			return "", err
		}
		_, err = f.WriteString(u.replies[op])
		return "", errors.Join(err, f.Close())
	case "stop":
		u.stopped[inst] = true
		return "", nil
	}
	t.Errorf("unexpected %q", args)
	return "", errors.New("unexpected action")
}

// check verifies what a starting instance was given and returns its op: a
// credential-free read of the exported file, or one ssh check with the
// stored key, the generated host and the server's one host key.
func (u *isolatedSSHUnits) check(dir, inst string) string {
	t := u.t
	raw, err := os.ReadFile(filepath.Join(dir, "spec.json"))
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Read struct {
			Op, File, Instance string
		}
		Config bool
		SSH    bool
	}
	if err := json.Unmarshal(raw, &spec); err != nil || spec.SSH {
		t.Fatalf("spec %s: %v", raw, err)
	}
	secretFiles, err := os.ReadDir(filepath.Join(dir, ".secrets"))
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadDir(filepath.Join(dir, "src"))
	if err != nil {
		t.Fatal(err)
	}
	switch spec.Read.Op {
	case "inventory":
		if len(secretFiles) != 0 || spec.Read.Instance != "" || spec.Read.File != "inventory/hosts.ini" {
			t.Fatalf("inventory read %s with credentials %v", raw, secretFiles)
		}
		if _, err := os.Stat(filepath.Join(dir, "src", "inventory", "hosts.ini")); err != nil {
			t.Fatalf("inventory read without the export: %v", err)
		}
	case "ssh_ping", "ssh_setup", "ssh_sudo":
		keyPath := "/run/credentials/mangest-run@" + inst + ".service/run_ssh"
		if spec.Read.Instance != inst || spec.Read.File != "" || spec.Config || len(src) != 0 {
			t.Fatalf("ssh check %s with checkout %v", raw, src)
		}
		if len(secretFiles) != 1 || secretFiles[0].Name() != "ssh" {
			t.Fatalf("ssh check credentials %v", secretFiles)
		}
		if b, err := os.ReadFile(filepath.Join(dir, ".secrets", "ssh")); err != nil || string(b) != u.key {
			t.Fatalf("ssh check was not given the stored key: %v", err)
		}
		if b, err := os.ReadFile(filepath.Join(dir, "ro", "known_hosts")); err != nil || string(b) != u.known {
			t.Fatalf("known_hosts %q: %v", b, err)
		}
		b, err := os.ReadFile(filepath.Join(dir, "ro", "inventory.json"))
		if err != nil {
			t.Fatal(err)
		}
		var inv map[string]map[string]map[string]map[string]any
		if err := json.Unmarshal(b, &inv); err != nil || len(inv["all"]["hosts"]) != 1 {
			t.Fatalf("inventory %s: %v", b, err)
		}
		v := inv["all"]["hosts"]["web-1"]
		if v["ansible_host"] != "192.0.2.10" || v["ansible_user"] != "deploy" || v["ansible_port"] != float64(2222) ||
			v["ansible_connection"] != "ssh" || v["ansible_ssh_private_key_file"] != keyPath {
			t.Fatalf("generated host %v", v)
		}
	default:
		t.Fatalf("unexpected read %s", raw)
	}
	return spec.Read.Op
}

func isolatedSSHPEM(t *testing.T) string {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

type isolatedSSHFixture struct {
	svc   *Service
	units *isolatedSSHUnits
	srv   Server
	file  fileInputs
	creds *credentials.Service
	data  string
}

func newIsolatedSSHFixture(t *testing.T) *isolatedSSHFixture {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	master, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	creds, err := credentials.New(st.DB(), master)
	if err != nil {
		t.Fatal(err)
	}
	cred, err := creds.Create(ctx, 1, "deploy-key", credentials.KindSSHKey, isolatedSSHPEM(t))
	if err != nil {
		t.Fatal(err)
	}
	_, stored, err := creds.Resolve(ctx, 1, cred.ID, credentials.KindSSHKey)
	if err != nil {
		t.Fatal(err)
	}
	data := t.TempDir()
	known := "[192.0.2.10]:2222 ssh-ed25519 " + keyED + "\n"
	units := &isolatedSSHUnits{t: t, data: data, key: stored, known: known,
		started: map[string]bool{}, stopped: map[string]bool{}, ssh: map[string]bool{},
		replies: map[string]string{
			"inventory": isolatedSSHListed,
			"ssh_ping":  `{"plays": [{"tasks": [{"hosts": {"web-1": {"ping": "pong"}}}]}]}`,
			"ssh_sudo":  `{"plays": [{"tasks": [{"hosts": {"web-1": {"rc": 0, "stdout": "0"}}}]}]}`,
			"ssh_setup": `{"plays": [{"tasks": [{"hosts": {"web-1": {"ansible_facts": {"ansible_distribution": "Ubuntu"}}}}]}]}`,
		}}
	svc := &Service{
		isolation: sandbox.ModeRequired,
		reads:     &sandbox.Reads{DataDir: data, Manager: &sandbox.Systemd{GroupID: os.Getgid(), Control: units.control}},
		tester:    Tester{Timeout: DefaultTestTimeout, Now: time.Now},
		now:       time.Now,
		files:     isolatedSSHExport{},
		dataDir:   dir,
		creds:     creds,
	}
	id := cred.ID
	srv := Server{ID: 3, ProjectID: 1, Name: "web-1", Connection: ConnectionSSH, Address: "192.0.2.10", SSHUser: "deploy", SSHPort: 2222,
		HostKeyTrusted: true, HostKeyState: HostKeyConfirmed, HostKeyFingerprint: fingerprint(keyED), HostKeyType: "ssh-ed25519",
		SSHCredentialID: &id}
	if _, err := writeKeyFile(svc.keyFile(1, 3), known); err != nil {
		t.Fatal(err)
	}
	return &isolatedSSHFixture{svc: svc, units: units, srv: srv, creds: creds, data: data,
		file: fileInputs{repo: 1, path: "inventory/hosts.ini", commit: "0123456789abcdef", sshCred: &id}}
}

// noIsolatedSSHLeft fails when a read left anything in the data folder.
func (x *isolatedSSHFixture) noLeft(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(x.data, "runs"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("reads left %v", entries)
	}
}

func checkNamed(t *testing.T, test Test, name, status string) Check {
	t.Helper()
	for _, c := range test.Checks {
		if c.Name == name {
			if c.Status != status {
				t.Fatalf("%s check %+v, want %s", name, c, status)
			}
			return c
		}
	}
	t.Fatalf("no %s check in %+v", name, test)
	return Check{}
}

func TestIsolatedSSHConnectionTestWithStoredKey(t *testing.T) {
	for _, sudo := range []bool{false, true} {
		x := newIsolatedSSHFixture(t)
		x.srv.UsesSudo = sudo
		test, err := x.svc.testFromFile(t.Context(), x.srv, x.file)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"inventory", "ssh_ping"}
		if sudo {
			want = append(want, "ssh_sudo")
			checkNamed(t, test, CheckSudo, StatusPassed)
		}
		if test.Status != StatusPassed || !slices.Equal(x.units.ops, want) {
			t.Fatalf("sudo %v: %+v after %v, want %v", sudo, test, x.units.ops, want)
		}
		if c := checkNamed(t, test, CheckLogin, StatusPassed); c.Message != "Logged in as deploy." {
			t.Errorf("login %+v", c)
		}
		checkNamed(t, test, CheckPython, StatusPassed)
		x.noLeft(t)
	}
}

func TestIsolatedSSHFactsWithStoredKey(t *testing.T) {
	x := newIsolatedSSHFixture(t)
	facts, problem, err := x.svc.readFacts(t.Context(), testInputs{srv: x.srv, file: &x.file})
	if err != nil || problem != "" || facts.Distribution != "Ubuntu" {
		t.Fatalf("%+v %q %v", facts, problem, err)
	}
	if !slices.Equal(x.units.ops, []string{"inventory", "ssh_setup"}) {
		t.Fatalf("ops %v", x.units.ops)
	}
	x.noLeft(t)
}

// The file is read first, without a credential. A file that no longer gives
// the server as saved stops the test there: no key is staged.
func TestIsolatedSSHFileMustGiveTheSavedHost(t *testing.T) {
	for _, c := range []struct {
		name   string
		listed string
		user   string
	}{
		{"other address", strings.Replace(isolatedSSHListed, "192.0.2.10", "192.0.2.99", 1), ""},
		{"other port", strings.Replace(isolatedSSHListed, "2222", "22", 1), ""},
		{"other user", strings.Replace(isolatedSSHListed, `"deploy"`, `"root"`, 1), ""},
		{"source user overrides", isolatedSSHListed, "admin"},
		{"templated address", strings.Replace(isolatedSSHListed, "192.0.2.10", "{{ lookup('pipe', 'id') }}", 1), ""},
		{"local connection", strings.Replace(isolatedSSHListed, `"ansible_user": "deploy"`, `"ansible_user": "deploy", "ansible_connection": "local"`, 1), ""},
		{"not listed", strings.ReplaceAll(isolatedSSHListed, "web-1", "web-2"), ""},
	} {
		x := newIsolatedSSHFixture(t)
		x.units.replies["inventory"] = c.listed
		x.file.user = c.user
		test, err := x.svc.testFromFile(t.Context(), x.srv, x.file)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		login := checkNamed(t, test, CheckLogin, StatusFailed)
		if !strings.Contains(login.Message, "no longer gives web-1") || test.Status != StatusFailed {
			t.Errorf("%s: %+v", c.name, test)
		}
		if !slices.Equal(x.units.ops, []string{"inventory"}) {
			t.Errorf("%s: ops %v, want only the credential-free read", c.name, x.units.ops)
		}
		x.noLeft(t)
	}
}

// Missing saved fields stop the test before any unit.
func TestIsolatedSSHNeedsSavedFields(t *testing.T) {
	x := newIsolatedSSHFixture(t)
	x.srv.SSHUser = ""
	test, err := x.svc.testFromFile(t.Context(), x.srv, x.file)
	if err != nil {
		t.Fatal(err)
	}
	checkNamed(t, test, CheckLogin, StatusFailed)
	if len(x.units.ops) != 0 {
		t.Fatalf("ops %v", x.units.ops)
	}
	x.noLeft(t)
}

// The key is resolved in the server's own project and only as an ssh key,
// and the host key must be the confirmed one for the present address and
// port. Otherwise nothing logs in and no key is staged.
func TestIsolatedSSHCredentialAndHostKeyChecks(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(*testing.T, *isolatedSSHFixture)
		want  func(error) bool
	}{
		{"other project", func(t *testing.T, x *isolatedSSHFixture) {
			x.srv.ProjectID = 2
			if _, err := writeKeyFile(x.svc.keyFile(2, 3), x.units.known); err != nil {
				t.Fatal(err)
			}
		}, func(err error) bool { return errors.Is(err, credentials.ErrNotFound) }},
		{"unknown credential", func(_ *testing.T, x *isolatedSSHFixture) {
			missing := int64(999)
			x.srv.SSHCredentialID, x.file.sshCred = &missing, &missing
		}, func(err error) bool { return errors.Is(err, credentials.ErrNotFound) }},
		{"sudo password as key", func(t *testing.T, x *isolatedSSHFixture) {
			pass, err := x.creds.Create(context.Background(), 1, "sudo-pass", credentials.KindBecomePassword, "not-a-real-password")
			if err != nil {
				t.Fatal(err)
			}
			x.srv.SSHCredentialID, x.file.sshCred = &pass.ID, &pass.ID
		}, func(err error) bool {
			var kind *credentials.KindMismatchError
			return errors.As(err, &kind)
		}},
		{"key for port 22", func(t *testing.T, x *isolatedSSHFixture) {
			if _, err := writeKeyFile(x.svc.keyFile(1, 3), "192.0.2.10 ssh-ed25519 "+keyED+"\n"); err != nil {
				t.Fatal(err)
			}
		}, isolatedUntrusted},
		{"key not the confirmed one", func(t *testing.T, x *isolatedSSHFixture) {
			if _, err := writeKeyFile(x.svc.keyFile(1, 3), "[192.0.2.10]:2222 ssh-ed25519 "+keyED2+"\n"); err != nil {
				t.Fatal(err)
			}
		}, isolatedUntrusted},
		{"two keys", func(t *testing.T, x *isolatedSSHFixture) {
			if _, err := writeKeyFile(x.svc.keyFile(1, 3), x.units.known+"[192.0.2.10]:2222 ssh-rsa "+keyRSA+"\n"); err != nil {
				t.Fatal(err)
			}
		}, isolatedUntrusted},
		{"key file gone", func(t *testing.T, x *isolatedSSHFixture) {
			if err := os.Remove(x.svc.keyFile(1, 3)); err != nil {
				t.Fatal(err)
			}
		}, isolatedUntrusted},
	} {
		x := newIsolatedSSHFixture(t)
		c.setup(t, x)
		_, err := x.svc.testFromFile(t.Context(), x.srv, x.file)
		if !c.want(err) {
			t.Errorf("%s: %v", c.name, err)
		}
		if !slices.Equal(x.units.ops, []string{"inventory"}) {
			t.Errorf("%s: ops %v, want only the credential-free read", c.name, x.units.ops)
		}
		x.noLeft(t)
	}
}

func isolatedUntrusted(err error) bool {
	var untrusted *UntrustedError
	return errors.As(err, &untrusted)
}

// Whatever a caller asks of the tester, the unit gets the saved host and a
// fixed check, or nothing.
func TestIsolatedSSHTesterCannotWiden(t *testing.T) {
	x := newIsolatedSSHFixture(t)
	reads, err := x.svc.reads.Select(x.svc.isolation)
	if err != nil {
		t.Fatal(err)
	}
	other := ansible.Host{Name: "web-1", Connection: ConnectionSSH, Address: "203.0.113.9", User: "root", Port: 22, KeyFile: "/root/.ssh/id_rsa"}
	err = x.svc.connectIsolatedSSH(t.Context(), reads, x.svc.tester, x.srv, &ansible.FileInventory{}, func(tt Tester, _ Server, _ *ansible.FileInventory) error {
		if _, err := tt.runModule(t.Context(), ansible.ModuleCall{Host: other, Module: "ansible.builtin.command", Args: ansible.SudoCheckArgs, Become: true}); !errors.Is(err, sandbox.ErrReadCredentials) {
			t.Errorf("sudo for a server that does not use it: %v", err)
		}
		if _, err := tt.runModule(t.Context(), ansible.ModuleCall{Host: other, Module: "ansible.builtin.shell", Args: "id"}); !errors.Is(err, sandbox.ErrReadIsolation) {
			t.Errorf("shell: %v", err)
		}
		res, err := tt.runModule(t.Context(), ansible.ModuleCall{Host: other, Module: "ansible.builtin.ping",
			File: &ansible.FileInventory{Dir: "/elsewhere", Path: "hosts"}, KnownHostsFile: "/home/me/.ssh/known_hosts"})
		if err != nil || res.Host == nil || res.Host.Ping != "pong" {
			t.Errorf("ping %+v %v", res, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// check verified the ping got the saved host, not other.
	if !slices.Equal(x.units.ops, []string{"ssh_ping"}) {
		t.Fatalf("ops %v", x.units.ops)
	}
	x.noLeft(t)
}
