package inventory

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mangest/internal/ansible"
	"mangest/internal/ansible/ansibletest"
	"mangest/internal/sandbox"
	"mangest/internal/servers"
	"mangest/internal/targets"
)

func TestRepositoryReadUnits(t *testing.T) {
	for _, mode := range []sandbox.Mode{sandbox.ModeRequired, sandbox.ModeAuto} {
		t.Run(string(mode), func(t *testing.T) { readFixture(t, mode, &readBackend{}) })
	}
}

type readBackend struct {
	mu           sync.Mutex
	data         string
	seen, active map[string]bool
	calls        map[string]int
	deny         bool
}

func (b *readBackend) runner(data string) *sandbox.Reads {
	b.data = data
	b.seen = map[string]bool{}
	b.active = map[string]bool{}
	b.calls = map[string]int{}
	return &sandbox.Reads{DataDir: data, Manager: &sandbox.Systemd{GroupID: os.Getgid(), Control: b.control}}
}
func (b *readBackend) control(ctx context.Context, args ...string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	id := strings.TrimSuffix(strings.TrimPrefix(args[len(args)-1], "mangest-run@"), ".service")
	if !strings.HasPrefix(id, "0") {
		return "", errors.New("read used task namespace")
	}
	dir := filepath.Join(b.data, "runs", id)
	switch args[0] {
	case "show":
		if b.active[id] {
			return "ActiveState=active\nSubState=exited\nResult=success\nExecMainCode=1\nExecMainStatus=0\nInvocationID=" + strings.Repeat("1", 32), nil
		}
		return "ActiveState=inactive\nSubState=dead\nResult=success\nExecMainCode=0\nExecMainStatus=0\nInvocationID=", nil
	case "stop":
		delete(b.active, id)
		return "", nil
	case "start":
		if b.seen[id] || b.deny {
			return "", errors.New("denied")
		}
		b.seen[id] = true
		b.active[id] = true
	default:
		return "", errors.New("unexpected control")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "spec.json"))
	if err != nil {
		return "", err
	}
	var spec struct {
		Read struct {
			Op, File, Play string
			Other          bool
		}
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		return "", err
	}
	s := spec.Read
	b.calls[s.Op]++
	file := "src/" + s.File
	if s.Other {
		file = "ro/other/" + s.File
	} else if s.File == "" {
		file = "ro/inventory.json"
	}
	if _, err := os.Stat(filepath.Join(dir, file)); err != nil {
		return "", err
	}
	var out string
	switch s.Op {
	case "inventory":
		out = `{"_meta":{"hostvars":{"localbox":{"ansible_connection":"local"}}},"ungrouped":{"hosts":["localbox"]}}`
	case "targets":
		out = "  play #1 (all): demo\tTAGS: []\n    hosts (1):\n      localbox\n"
	case "ping", "setup":
		limit, err := os.ReadFile(filepath.Join(dir, "ro", "limit"))
		if err != nil || string(limit) != "localbox\n" {
			return "", errors.New("bad limit")
		}
		out = `{"plays":[{"tasks":[{"hosts":{"localbox":{"ping":"pong","ansible_facts":{"ansible_distribution":"UnitOS"}}}}]}]}`
	default:
		return "", errors.New("unexpected specification")
	}
	return "", os.WriteFile(filepath.Join(dir, "out.fifo"), []byte(out), 0600)
}
func (b *readBackend) count(op string) int { b.mu.Lock(); defer b.mu.Unlock(); return b.calls[op] }
func (b *readBackend) check(t *testing.T, src *readProbe, inv *Service, srvs *servers.Service, listing *targets.Service) {
	ctx := t.Context()
	marker := filepath.Join(b.data, "direct")
	for _, name := range []string{"ansible", "ansible-playbook", "ansible-inventory"} {
		ansibletest.StandIn(t, name, "#!/bin/sh\ntouch "+ansibletest.Quote(marker)+"\nexit 1\n")
	}
	if got, err := inv.Preview(ctx, 1, 1, "hosts.ini"); err != nil || len(got.Hosts) != 1 {
		t.Fatal(got, err)
	}
	if got, err := inv.AfterSync(ctx, 1); err != nil || len(got) != 1 || got[0].Status != StatusRead {
		t.Fatal(got, err)
	}
	if _, err := inv.AfterSyncHeld(ctx, 1, src); err != nil {
		t.Fatal(err)
	}
	if _, err := inv.ReadAgain(ctx, 1, 1); err != nil || b.count("inventory") != 4 {
		t.Fatal(err, b.count("inventory"))
	}
	if got, err := srvs.Retest(ctx, 1, 1); err != nil || got.Status != servers.ServerReady || got.Facts == nil || got.Facts.System != "UnitOS" {
		t.Fatal(got, err)
	}
	if _, err := srvs.CollectFacts(ctx, 1, 1); err != nil {
		t.Fatal(err)
	}
	n := b.count("setup")
	srvs.TestLater(1, 1)
	deadline := time.Now().Add(3 * time.Second)
	for b.count("setup") == n && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if b.count("setup") == n || b.count("ping") < 2 {
		t.Fatal("no queued units")
	}
	for _, input := range []targets.Inventory{{RepositoryID: 1, Commit: "next", Path: "hosts.ini"}, {RepositoryID: 2, Commit: "old", Path: "hosts.ini"}, {Hosts: []ansible.Host{{Name: "localbox", Connection: "local"}}}} {
		got, err := listing.Targeted(ctx, 1, "next", "play.yml", input)
		if err != nil || !got["localbox"] {
			t.Fatal(got, err)
		}
	}
	if _, err := listing.Targeted(ctx, 1, "next", "play.yml", targets.Inventory{Hosts: []ansible.Host{{Name: "blocked", Connection: "ssh", KeyFile: "/path/not-used"}}}); !errors.Is(err, sandbox.ErrReadCredentials) {
		t.Fatalf("keyed target: %v", err)
	}
	if b.count("targets") != 3 {
		t.Fatal("missing target units")
	}
	b.mu.Lock()
	b.deny = true
	b.mu.Unlock()
	if _, err := inv.Preview(ctx, 1, 1, "hosts.ini"); !errors.Is(err, sandbox.ErrReadIsolation) {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("direct fallback")
	}
	if err := srvs.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(filepath.Join(b.data, "runs")); err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
}
