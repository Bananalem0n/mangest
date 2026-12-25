//go:build unix

package runs

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"mangest/internal/credentials"
	"mangest/internal/sandbox"
	"mangest/internal/secrets"
	"mangest/internal/servers"
)

const (
	fileKeyBody  = "dummy-key-body-only"
	fileCanary   = "synthetic-only-value-58213"
	fileKeyPath  = "/run/credentials/mangest-run@1.service/run_ssh_2"
	fileHostsYML = "all:\n  hosts:\n    web-1:\n      ansible_host: fixture.invalid\n      ansible_user: fixture\n"
	fileListing  = `{"_meta":{"hostvars":{"web-1":{"ansible_host":"fixture.invalid","ansible_user":"fixture"}}},"all":{"children":["ungrouped"]},"ungrouped":{"hosts":["web-1"]}}`
	fileRecap    = "PLAY RECAP *****\nweb-1                      : ok=1    changed=0    unreachable=0    failed=0    skipped=0    rescued=0    ignored=0   \n"
)

// unitFiles is a repository whose files are given by path.
type unitFiles map[string]string

func (src unitFiles) Export(_ context.Context, _ int64, _ string, dest string) error {
	if err := os.Mkdir(dest, 0o700); err != nil {
		return err
	}
	for name, body := range src {
		p := filepath.Join(dest, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			return err
		}
	}
	return nil
}

// fileFixture is a followed file of the run's repository with one SSH
// server that uses the file's stored key and has a confirmed host key.
// PATH holds no program, so any Ansible started on mangest's side fails.
func fileFixture(t *testing.T, hosts string) (*Service, Request) {
	t.Helper()
	s, r := credentialFixture(t, credentials.KindSecret)
	r.SecretFields = nil
	setFileFixture(t, s, &r, hosts)
	t.Setenv("PATH", t.TempDir())
	return s, r
}

func setFileFixture(t *testing.T, s *Service, r *Request, hosts string) {
	t.Helper()
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	if s.creds, err = credentials.New(s.db, key); err != nil {
		t.Fatal(err)
	}
	ct, n, err := key.Seal([]byte(fileKeyBody), secrets.AAD(1, 2, credentials.KindSSHKey))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO credentials(id,project_id,name,kind,ciphertext,nonce,created_at,updated_at) VALUES(2,1,'key fixture','ssh_key',?,?, '2026-12-06T00:00:00Z','2026-12-06T00:00:00Z')`, ct, n); err != nil {
		t.Fatal(err)
	}
	kid := int64(2)
	r.Servers = []servers.Server{{ID: 1, ProjectID: 1, Name: "web-1", Connection: servers.ConnectionSSH, SSHPort: 22, SSHUser: "fixture", Address: "fixture.invalid", HostKeyState: servers.HostKeyConfirmed, SSHCredentialID: &kid}}
	r.File = &File{Path: "inventory/hosts.yml", SSHCredentialID: &kid, User: "fixture"}
	r.Source = unitFiles{"ping.yml": "- hosts: all\n", "inventory/hosts.yml": hosts}
	known := servers.KeyFile(s.dataDir, 1, 1)
	if err := os.MkdirAll(filepath.Dir(known), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(known, []byte("synthetic-only"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// fileBackend stands in for systemd: the runner's uncredentialed read
// instances (names starting with 0) and the run's own instance 1.
type fileBackend struct {
	t       *testing.T
	data    string
	listing string
	denied  bool
	onRun   func(dir string) error

	mu                    sync.Mutex
	started, stopped      map[string]bool
	readStarts, runStarts int
}

func newFileBackend(t *testing.T, s *Service) *fileBackend {
	b := &fileBackend{t: t, data: s.dataDir, listing: fileListing, started: map[string]bool{}, stopped: map[string]bool{}}
	s.systemd = &sandbox.Systemd{GroupID: os.Getgid(), Control: b.control}
	return b
}

func (b *fileBackend) counts() (int, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.readStarts, b.runStarts
}

func (b *fileBackend) control(_ context.Context, args ...string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	instance := strings.TrimSuffix(strings.TrimPrefix(args[len(args)-1], "mangest-run@"), ".service")
	dir := filepath.Join(b.data, "runs", instance)
	switch args[0] {
	case "show":
		if b.started[instance] && !b.stopped[instance] {
			return unitDone, nil
		}
		return unitOff, nil
	case "stop":
		b.stopped[instance] = true
		return "", nil
	case "start":
	default:
		return "", errors.New("unexpected action")
	}
	switch {
	case instance == "1":
		b.runStarts++
		if b.onRun != nil {
			if err := b.onRun(dir); err != nil {
				return "", err
			}
		}
		b.started[instance] = true
		return "", os.WriteFile(filepath.Join(dir, "out.fifo"), []byte("visible "+fileKeyBody+"\n"+fileRecap), 0o600)
	case strings.HasPrefix(instance, "0"):
		b.readStarts++
		if b.denied {
			return "", errors.New("synthetic read refusal")
		}
		var spec struct {
			Read *struct{ Op, File string } `json:"read"`
			SSH  bool                       `json:"ssh"`
		}
		raw, err := os.ReadFile(filepath.Join(dir, "spec.json"))
		if err != nil || json.Unmarshal(raw, &spec) != nil || spec.Read == nil || spec.Read.Op != "inventory" || spec.Read.File != "inventory/hosts.yml" || spec.SSH {
			return "", errors.New("unexpected read specification")
		}
		// Uncredentialed: only the empty plugin folder and the
		// placeholder vault file, and no private credential at all.
		ro, err := os.ReadDir(filepath.Join(dir, "ro"))
		if err != nil || len(ro) != 2 || ro[0].Name() != "no-vault" || ro[1].Name() != "none" {
			return "", errors.New("credential reached the read")
		}
		if private, err := os.ReadDir(filepath.Join(dir, ".secrets")); err != nil || len(private) != 0 {
			return "", errors.New("credential reached the read")
		}
		b.started[instance] = true
		return "", os.WriteFile(filepath.Join(dir, "out.fifo"), []byte(b.listing), 0o600)
	}
	return "", errors.New("unexpected unit")
}

func TestUnitFileDispatch(t *testing.T) {
	s, r := fileFixture(t, fileHostsYML)
	b := newFileBackend(t, s)
	dir := s.Dir(1)
	b.onRun = func(dir string) error {
		var spec sandbox.Spec
		raw, err := os.ReadFile(filepath.Join(dir, "spec.json"))
		if err != nil || json.Unmarshal(raw, &spec) != nil || spec.File != "inventory/hosts.yml" || !spec.SSH || spec.BecomeOverlay {
			return errors.New("unexpected run specification")
		}
		argv, env, err := spec.Call().UnitCommand()
		if err != nil {
			return err
		}
		for _, want := range []string{"/work/src/inventory/hosts.yml", "/work/ro/overlay.yml", "@/work/ro/settings.json", "@/work/ro/limit"} {
			if !slices.Contains(argv, want) {
				t.Error("missing argument", want)
			}
		}
		if slices.Contains(argv, "/work/ro/inventory.json") {
			t.Error("generated inventory used for a followed file")
		}
		for _, want := range []string{"ANSIBLE_HOST_KEY_CHECKING=True", "ANSIBLE_VAULT_PASSWORD_FILE=/work/ro/vault-password", "ANSIBLE_INVENTORY_ENABLED=ansible.builtin.ini,ansible.builtin.yaml"} {
			if !slices.Contains(env, want) {
				t.Error("missing setting", want)
			}
		}
		if j := strings.Join(env, "\n"); !strings.Contains(j, "StrictHostKeyChecking=yes") || !strings.Contains(j, "/work/ro/known_hosts") {
			t.Error("strict known hosts missing")
		}
		for name, want := range map[string]string{"ro/limit": "web-1\n", "ro/overlay.yml": fileKeyPath, "ro/settings.json": fileKeyPath, ".secrets/ssh_2": fileKeyBody} {
			got, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil || !strings.Contains(string(got), want) {
				t.Error("wrong input", name)
			}
		}
		if overlay, _ := os.ReadFile(filepath.Join(dir, "ro/overlay.yml")); !strings.Contains(string(overlay), "ansible_user: !unsafe 'fixture'") {
			t.Error("followed file's user not applied")
		}
		if _, err := os.Stat(filepath.Join(dir, "ro/vault-password")); err != nil {
			t.Error("missing unusable vault password")
		}
		if _, err := os.Lstat(filepath.Join(dir, "ro/inventory.json")); !errors.Is(err, fs.ErrNotExist) {
			t.Error("generated inventory written")
		}
		for _, root := range []string{"ro", "src", "spec.json"} {
			_ = filepath.WalkDir(filepath.Join(dir, root), func(p string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				body, err := os.ReadFile(p)
				if err != nil || strings.Contains(string(body), dir) || strings.Contains(string(body), fileKeyBody) {
					t.Error("unsafe shared input", p)
				}
				return nil
			})
		}
		return nil
	}
	run, err := s.Start(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	run, err = s.Wait(t.Context(), run.ID)
	if err != nil || run.Status != StatusSucceeded {
		t.Fatal(run.Status, run.Message, err)
	}
	if reads, runs := b.counts(); reads != 1 || runs != 1 {
		t.Fatal("dispatch counts", reads, runs)
	}
	if r.File.KeyFile != "" {
		t.Fatal("the request's followed file was changed")
	}
	out, err := os.ReadFile(s.OutputPath(run.ID))
	if err != nil || !strings.Contains(string(out), "visible") || strings.Contains(string(out), fileKeyBody) {
		t.Fatal("unsafe output")
	}
	ev, err := s.Evidence(t.Context(), run.ID)
	if err != nil || ev.Execution == nil || !strings.Contains(string(ev.Manifest), `"key_file":"not set"`) || !strings.Contains(string(ev.Manifest), `"ssh_credential":{"id":2`) ||
		!strings.Contains(string(ev.Execution), `"inventory":"followed_file"`) || strings.Contains(string(ev.Manifest)+string(ev.Execution), fileKeyBody) {
		t.Fatal("unexpected evidence")
	}
	for _, p := range []string{"src", "ro", "spec.json", "out.fifo", ".secrets"} {
		if _, err := os.Lstat(filepath.Join(dir, p)); !errors.Is(err, fs.ErrNotExist) {
			t.Error("left behind", p)
		}
	}
	assertNoReadsLeft(t, s)
}

func TestUnitFileRefusals(t *testing.T) {
	other, kid := int64(3), int64(2)
	cases := []struct {
		name  string
		hosts string
		reads int
		setup func(s *Service, r *Request, b *fileBackend)
	}{
		{"other repository", fileHostsYML, 0, func(_ *Service, r *Request, _ *fileBackend) {
			r.File.RepositoryID, r.File.Commit = 2, strings.Repeat("b", 40)
		}},
		{"file key path", fileHostsYML, 0, func(_ *Service, r *Request, _ *fileBackend) { r.File.KeyFile = "/synthetic/key" }},
		{"server key path", fileHostsYML, 0, func(_ *Service, r *Request, _ *fileBackend) { r.Servers[0].SSHKeyPath = "/synthetic/key" }},
		{"become password", fileHostsYML, 0, func(_ *Service, r *Request, _ *fileBackend) { r.File.BecomeCredentialID = &kid }},
		{"server become password", fileHostsYML, 0, func(_ *Service, r *Request, _ *fileBackend) {
			r.Servers[0].UsesSudo, r.Servers[0].BecomeCredentialID = true, &kid
		}},
		{"other key", fileHostsYML, 0, func(_ *Service, r *Request, _ *fileBackend) { r.Servers[0].SSHCredentialID = &other }},
		{"other user", fileHostsYML, 0, func(_ *Service, r *Request, _ *fileBackend) { r.File.User = "other" }},
		{"other project", fileHostsYML, 0, func(_ *Service, r *Request, _ *fileBackend) { r.Servers[0].ProjectID = 2 }},
		{"no file key", fileHostsYML, 0, func(_ *Service, r *Request, _ *fileBackend) { r.File.SSHCredentialID = nil }},
		{"ini file", fileHostsYML, 0, func(_ *Service, r *Request, _ *fileBackend) { r.File.Path = "inventory/hosts.ini" }},
		{"local server", fileHostsYML, 0, func(_ *Service, r *Request, _ *fileBackend) { r.Servers[0] = local(1, "web-1") }},
		{"changed host key", fileHostsYML, 0, func(_ *Service, r *Request, _ *fileBackend) { r.Servers[0].HostKeyState = servers.HostKeyChanged }},
		{"secret variable", fileHostsYML + "      db_password: " + fileCanary + "\n", 0, nil},
		{"key variable", fileHostsYML + "      ansible_ssh_private_key_file: /synthetic/key\n", 0, nil},
		{"flow mapping", "all:\n  hosts:\n    web-1: {ansible_host: fixture.invalid}\n", 0, nil},
		{"group vars", fileHostsYML, 0, func(_ *Service, r *Request, _ *fileBackend) {
			r.Verify = func(src string) error {
				if err := os.MkdirAll(filepath.Join(src, "inventory", "group_vars"), 0o700); err != nil {
					return err
				}
				return os.WriteFile(filepath.Join(src, "inventory", "group_vars", "all.yml"), []byte("db_password: "+fileCanary+"\n"), 0o600)
			}
		}},
		{"address changed", fileHostsYML, 1, func(_ *Service, _ *Request, b *fileBackend) {
			b.listing = strings.Replace(fileListing, "fixture.invalid", "other.invalid", 1)
		}},
		{"extra host", fileHostsYML, 1, func(_ *Service, _ *Request, b *fileBackend) {
			b.listing = `{"_meta":{"hostvars":{"web-1":{"ansible_host":"fixture.invalid"},"web-2":{}}},"ungrouped":{"hosts":["web-1","web-2"]}}`
		}},
		{"local connection", fileHostsYML + "      ansible_connection: local\n", 1, func(_ *Service, _ *Request, b *fileBackend) {
			b.listing = `{"_meta":{"hostvars":{"web-1":{"ansible_host":"fixture.invalid","ansible_connection":"local"}}},"ungrouped":{"hosts":["web-1"]}}`
		}},
		{"paramiko", fileHostsYML + "      ansible_connection: paramiko\n", 1, func(_ *Service, _ *Request, b *fileBackend) {
			b.listing = `{"_meta":{"hostvars":{"web-1":{"ansible_host":"fixture.invalid","ansible_connection":"paramiko"}}},"ungrouped":{"hosts":["web-1"]}}`
		}},
		{"default transport", fileHostsYML, 1, func(_ *Service, r *Request, _ *fileBackend) {
			r.Verify = func(src string) error {
				return os.WriteFile(filepath.Join(src, "ansible.cfg"), []byte("[defaults]\ntransport = paramiko\n"), 0o600)
			}
		}},
		{"no user", "all:\n  hosts:\n    web-1:\n      ansible_host: fixture.invalid\n", 1, func(_ *Service, r *Request, b *fileBackend) {
			r.File.User, r.Servers[0].SSHUser = "", ""
			b.listing = `{"_meta":{"hostvars":{"web-1":{"ansible_host":"fixture.invalid"}}},"ungrouped":{"hosts":["web-1"]}}`
		}},
		{"read refused", fileHostsYML, 1, func(_ *Service, _ *Request, b *fileBackend) { b.denied = true }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, r := fileFixture(t, tc.hosts)
			b := newFileBackend(t, s)
			if tc.setup != nil {
				tc.setup(s, &r, b)
			}
			run, err := s.Start(t.Context(), r)
			if err == nil {
				t.Fatal("started", run.Status)
			}
			if strings.Contains(err.Error(), fileCanary) || strings.Contains(run.Message, fileCanary) || strings.Contains(err.Error(), fileKeyBody) {
				t.Fatal("refusal shows a secret")
			}
			if reads, runs := b.counts(); reads != tc.reads || runs != 0 {
				t.Fatal("dispatch counts", reads, runs)
			}
			if run.ID != 0 {
				if run.Status != StatusFailed {
					t.Fatal(run.Status)
				}
				ev, err := s.Evidence(t.Context(), run.ID)
				if err != nil || ev.Execution != nil || ev.HandedAt != nil || strings.Contains(string(ev.Manifest), fileCanary) {
					t.Fatal("unexpected evidence")
				}
				for _, p := range []string{".secrets", "spec.json", "out.fifo", "src", "ro"} {
					if _, err := os.Lstat(filepath.Join(s.Dir(run.ID), p)); !errors.Is(err, fs.ErrNotExist) {
						t.Error("left behind", p)
					}
				}
			}
			assertNoReadsLeft(t, s)
		})
	}
}

func assertNoReadsLeft(t *testing.T, s *Service) {
	t.Helper()
	entries, err := os.ReadDir(s.runsDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "0") {
			t.Error("runner read left behind", e.Name())
		}
	}
}
