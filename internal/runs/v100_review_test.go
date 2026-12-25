package runs

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"mangest/internal/credentials"
	"mangest/internal/secrets"
	"mangest/internal/store"
)

func generateTestSSHKey(t *testing.T) (fullPEM string, bodyLine string) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	fullPEM = string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	for _, line := range strings.Split(fullPEM, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" && !strings.HasPrefix(trimmed, "-----") {
			bodyLine = trimmed
			break
		}
	}
	if bodyLine == "" {
		t.Fatal("failed to extract base64 body line from PEM")
	}
	return fullPEM, bodyLine
}

func TestV100VaultVariablesRedactedInFileAndManualRuns(t *testing.T) {
	t.Parallel()
	vaultBin, err := exec.LookPath("ansible-vault")
	if err != nil {
		t.Skip("ansible-vault not installed")
	}
	const vaultPass = "my-vault-pass-9876"
	const vaultSecret = "decrypted-vault-db-secret-4242"

	passFile := filepath.Join(t.TempDir(), "vp")
	if err := os.WriteFile(passFile, []byte(vaultPass), 0o600); err != nil {
		t.Fatal(err)
	}

	f := newFixtureFrom(t, func(dir string) error {
		if err := writeFile(filepath.Join(dir, "inventories/local.ini"), "local-1 ansible_connection=local\n"); err != nil {
			return err
		}
		vaultYML := filepath.Join(dir, "playbooks/group_vars/all/vault.yml")
		if err := writeFile(vaultYML, "db_password: "+vaultSecret+"\n"); err != nil {
			return err
		}
		cmd := exec.Command(vaultBin, "encrypt", "--vault-password-file", passFile, vaultYML)
		if out, err := cmd.CombinedOutput(); err != nil {
			return errors.New("ansible-vault encrypt: " + string(out))
		}
		return writeFile(filepath.Join(dir, "playbooks/print-vault.yml"), `- name: Print decrypted vault variable
  hosts: all
  gather_facts: false
  tasks:
    - name: Verify vault decryption
      ansible.builtin.assert:
        that:
          - db_password | length > 10
    - name: Print secret
      ansible.builtin.debug:
        msg: "db is {{ db_password }}"
`)
	})

	ctx := context.Background()
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	credSvc, err := credentials.New(f.db.DB(), key)
	if err != nil {
		t.Fatal(err)
	}
	vpCred, err := credSvc.Create(ctx, store.DefaultProjectID, "repo-vault", credentials.KindVaultPassword, vaultPass)
	if err != nil {
		t.Fatal(err)
	}

	svc, err := New(f.db.DB(), Config{
		DataDir:        f.data,
		KnownHostsFile: filepath.Join(f.data, "known_hosts"),
		Source:         f.repos,
		Credentials:    credSvc,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.wg.Wait)
	f.svc = svc

	// 1. Followed inventory file run with vault credential.
	fileReq := f.request(t, "playbooks/print-vault.yml", `{}`, local(1, "local-1"))
	fileReq.File = &File{Path: "inventories/local.ini"}
	fileReq.SecretFields = map[string]int64{"vault_pw": vpCred.ID}
	fileRun := f.run(t, fileReq)
	wantOutcome(t, fileRun, StatusSucceeded, "", 0)
	fileOut := f.output(t, fileRun.ID)
	if strings.Contains(fileOut, vaultSecret) || strings.Contains(fileOut, vaultPass) {
		t.Fatalf("followed-file run leaked vault secret in output:\n%s", fileOut)
	}
	if !strings.Contains(fileOut, Mask) {
		t.Errorf("followed-file output did not contain %s:\n%s", Mask, fileOut)
	}

	// 2. Manual-server run with vault credential.
	manualReq := f.request(t, "playbooks/print-vault.yml", `{}`, local(2, "this-mac"))
	manualReq.SecretFields = map[string]int64{"vault_pw": vpCred.ID}
	manualRun := f.run(t, manualReq)
	wantOutcome(t, manualRun, StatusSucceeded, "", 0)
	manualOut := f.output(t, manualRun.ID)
	if strings.Contains(manualOut, vaultSecret) || strings.Contains(manualOut, vaultPass) {
		t.Fatalf("manual-server run leaked vault secret in output:\n%s", manualOut)
	}
	if !strings.Contains(manualOut, Mask) {
		t.Errorf("manual-server output did not contain %s:\n%s", Mask, manualOut)
	}
}

func TestV100SecretsDirCleanedOnEarlyPrepareFailureAndSSHKeyLineRedacted(t *testing.T) {
	t.Parallel()
	pemKey, keyLine := generateTestSSHKey(t)

	f := newFixtureFrom(t, func(dir string) error {
		return writeFile(filepath.Join(dir, "playbooks/echo-line.yml"), `- name: Print leaked line
  hosts: all
  gather_facts: false
  tasks:
    - name: Echo argument
      ansible.builtin.debug:
        msg: "line={{ leaked_line }}"
`)
	})

	ctx := context.Background()
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	credSvc, err := credentials.New(f.db.DB(), key)
	if err != nil {
		t.Fatal(err)
	}
	sshCred, err := credSvc.Create(ctx, store.DefaultProjectID, "srv-ssh", credentials.KindSSHKey, pemKey)
	if err != nil {
		t.Fatal(err)
	}
	secCred, err := credSvc.Create(ctx, store.DefaultProjectID, "api-tok", credentials.KindSecret, "top-secret-token-888")
	if err != nil {
		t.Fatal(err)
	}

	// Early export failure must remove .secrets/ immediately.
	failSvc, err := New(f.db.DB(), Config{
		DataDir:        f.data,
		KnownHostsFile: filepath.Join(f.data, "known_hosts"),
		Source:         failingSource{},
		Credentials:    credSvc,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(failSvc.wg.Wait)

	srv := local(3, "local-3")
	srv.SSHCredentialID = &sshCred.ID
	badReq := f.request(t, "playbooks/ping.yml", `{}`, srv)
	badReq.SecretFields = map[string]int64{"api_token": secCred.ID}
	badRun, err := failSvc.Start(ctx, badReq)
	if err == nil {
		t.Fatal("expected Start with failingSource to fail")
	}
	if _, statErr := os.Lstat(filepath.Join(failSvc.Dir(badRun.ID), ".secrets")); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf(".secrets directory still exists on disk after failed prepare: %v", statErr)
	}

	// Single-line body excerpt of an attached SSH key must also be masked in output.
	okSvc, err := New(f.db.DB(), Config{
		DataDir:        f.data,
		KnownHostsFile: filepath.Join(f.data, "known_hosts"),
		Source:         f.repos,
		Credentials:    credSvc,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(okSvc.wg.Wait)
	f.svc = okSvc

	srv2 := local(4, "local-4")
	srv2.SSHCredentialID = &sshCred.ID
	lineReq := f.request(t, "playbooks/echo-line.yml", `{"leaked_line":"`+keyLine+`"}`, srv2)
	okRun := f.run(t, lineReq)
	wantOutcome(t, okRun, StatusSucceeded, "", 0)
	out := f.output(t, okRun.ID)
	if strings.Contains(out, keyLine) {
		t.Fatalf("SSH key body line leaked in output:\n%s", out)
	}
	if !strings.Contains(out, Mask) {
		t.Errorf("expected %s in output:\n%s", Mask, out)
	}
}

func TestV110PerServerBecomeCredentialsInManualRun(t *testing.T) {
	t.Parallel()
	const pwA = "sudo-alpha-pass-111"
	const pwB = "sudo-bravo-pass-222"

	f := newFixtureFrom(t, func(dir string) error {
		return writeFile(filepath.Join(dir, "playbooks/check-become.yml"), `- name: Verify per-host become passwords
  hosts: all
  gather_facts: false
  tasks:
    - name: Record per-host become password hash/length without leaking to artifacts
      ansible.builtin.copy:
        content: "has={{ ansible_become_password is defined }} len={{ (ansible_become_password | default('')) | length }} sha={{ (ansible_become_password | default('none')) | hash('sha256') }}\n"
        dest: "{{ mangest_artifacts_dir }}/{{ inventory_hostname }}.txt"
    - name: Print become password to verify log redaction
      ansible.builtin.debug:
        msg: "pw={{ ansible_become_password | default('none') }}"
`)
	})

	ctx := context.Background()
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	credSvc, err := credentials.New(f.db.DB(), key)
	if err != nil {
		t.Fatal(err)
	}
	credA, err := credSvc.Create(ctx, store.DefaultProjectID, "sudo-a", credentials.KindBecomePassword, pwA)
	if err != nil {
		t.Fatal(err)
	}
	credB, err := credSvc.Create(ctx, store.DefaultProjectID, "sudo-b", credentials.KindBecomePassword, pwB)
	if err != nil {
		t.Fatal(err)
	}

	svc, err := New(f.db.DB(), Config{
		DataDir:        f.data,
		KnownHostsFile: filepath.Join(f.data, "known_hosts"),
		Source:         f.repos,
		Credentials:    credSvc,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.wg.Wait)
	f.svc = svc

	srvA := local(5, "srv-a")
	srvA.BecomeCredentialID = &credA.ID
	srvB := local(6, "srv-b")
	srvB.BecomeCredentialID = &credB.ID
	srvC := local(7, "srv-c")

	req := f.request(t, "playbooks/check-become.yml", `{}`, srvA, srvB, srvC)
	run := f.run(t, req)
	wantOutcome(t, run, StatusSucceeded, "", 0)

	// Verify each host received its own distinct password (and srv-c received none).
	readArt := func(name string) string {
		b, err := os.ReadFile(filepath.Join(svc.ArtifactsDir(run.ID), name))
		if err != nil {
			t.Fatalf("read artifact %s: %v", name, err)
		}
		return strings.TrimSpace(string(b))
	}
	artA := readArt("srv-a.txt")
	artB := readArt("srv-b.txt")
	artC := readArt("srv-c.txt")
	if !strings.HasPrefix(artA, "has=True len=19 ") || !strings.HasPrefix(artB, "has=True len=19 ") || artA == artB {
		t.Fatalf("srv-a (%q) and srv-b (%q) did not receive distinct per-host become passwords", artA, artB)
	}
	if !strings.HasPrefix(artC, "has=False len=0 ") {
		t.Fatalf("srv-c unexpectedly received a become password: %q", artC)
	}

	// Verify both passwords were redacted in run output and neither inventory.json nor .secrets holds them.
	out := f.output(t, run.ID)
	if strings.Contains(out, pwA) || strings.Contains(out, pwB) {
		t.Fatalf("become password leaked in output:\n%s", out)
	}
	if !strings.Contains(out, "pw="+Mask) {
		t.Errorf("expected pw=%s in output:\n%s", Mask, out)
	}
	invBytes, err := os.ReadFile(filepath.Join(svc.Dir(run.ID), "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(invBytes), pwA) || strings.Contains(string(invBytes), pwB) || strings.Contains(string(invBytes), "become") {
		t.Fatalf("inventory.json contains become secret material: %s", invBytes)
	}
	if _, err := os.Lstat(filepath.Join(svc.Dir(run.ID), ".secrets")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf(".secrets still exists after run completion: %v", err)
	}
}
