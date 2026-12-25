package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"mangest/internal/store"
)

// Exercise the hosting wrapper with the real backup command, not a tar stub.
func TestHostedRecoveryBoundary(t *testing.T) {
	if os.Getenv("MANGEST_BACKUP_HELPER") == "1" {
		os.Exit(run(context.Background(), os.Args[3:], os.Stdout, os.Stderr, noListen(t)))
	}
	ctx := context.Background()
	root := t.TempDir()
	data := filepath.Join(root, "live")
	backups := filepath.Join(root, "backups")
	st, err := store.Open(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	put := func(name, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	put(filepath.Join(backups, "legacy", "keep"), "legacy")
	put(filepath.Join(data, "master.key"), "inert")
	put(filepath.Join(data, "runs/1/.secrets/sentinel"), "inert")
	put(filepath.Join(data, "unrelated"), "inert")
	put(filepath.Join(data, "projects/1/known_hosts.d/3"), "fixture")
	put(filepath.Join(root, "flock"), "#!/bin/sh\nexit 0\n")
	put(filepath.Join(root, "cli"), "#!/bin/sh\nexec \"$TEST_EXE\" -test.run=^TestHostedRecoveryBoundary$ -- \"$@\"\n")
	script, err := os.ReadFile("../../deploy/host/mangest-backup")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(script), "\n")
	for key, val := range map[string]string{"BIN": `"$ROOT/cli"`, "DATA": `"$ROOT/live"`, "BACKUPS": `"$ROOT/backups"`, "export PATH": `"$ROOT:$PATH"`} {
		found := false
		for i, line := range lines {
			if strings.HasPrefix(line, key+"=") {
				lines[i] = key + "=" + val
				found = true
			}
		}
		if !found {
			t.Fatalf("missing fixture substitution: %s", key)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", strings.Join(lines, "\n"))
	cmd.Env = []string{"ROOT=" + root, "TEST_EXE=" + exe, "MANGEST_BACKUP_HELPER=1", "PATH=/usr/bin:/bin", "TMPDIR=" + root}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("wrapper: %v: %s", err, out)
	}
	var archive string
	err = filepath.WalkDir(filepath.Join(backups, "nightly"), func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if d.Name() != "backup.tar" || archive != "" {
			t.Fatalf("unexpected backup entry %s", d.Name())
		}
		archive = path
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	restored := filepath.Join(root, "restored")
	if err := restore(ctx, archive, restored, ""); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(restored, "projects/1/known_hosts.d/3")); err != nil || string(b) != "fixture" {
		t.Fatal("lost host confirmation")
	}
	for _, name := range []string{"master.key", "runs", "unrelated"} {
		if _, err := os.Lstat(filepath.Join(restored, name)); !os.IsNotExist(err) {
			t.Errorf("unexpected restore entry: %s", name)
		}
	}
}
