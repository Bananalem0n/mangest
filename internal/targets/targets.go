// Package targets answers which servers a playbook targets
// (docs/api-slice-3.md, "Which servers the playbook targets"), by asking
// Ansible once for each playbook commit and inventory, and remembering the
// answer in memory.
package targets

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"mangest/internal/ansible"
	"mangest/internal/sandbox"
)

// Exporter writes a repository's files at a commit into a new folder, as
// repos.Service.Export does.
type Exporter interface {
	Export(ctx context.Context, id int64, commit, dest string) error
}

// Inventory is one inventory a project's servers come from: a followed
// file of a repository at a commit, or the servers added by hand.
type Inventory struct {
	// RepositoryID, Commit and Path name a followed file. They are zero for
	// the servers added by hand, whose Hosts are given instead.
	RepositoryID int64
	Commit       string
	Path         string
	Hosts        []ansible.Host
}

// maxRemembered bounds the answers kept. Past it they are all forgotten,
// which costs only a fresh question to Ansible.
const maxRemembered = 512

// Service asks Ansible and remembers its answers.
type Service struct {
	isolation sandbox.Mode
	reads     *sandbox.Reads

	export Exporter
	list   func(context.Context, ansible.ListHostsCall) ([]ansible.PlayHosts, error)

	mu       sync.Mutex
	answered map[string]map[string]bool
	asked    atomic.Int64
}

// New returns a Service that copies repositories with export.
func New(export Exporter) *Service {
	return NewWithIsolation(export, sandbox.ModeAuto)
}

// NewWithIsolation applies the server's isolation setting to playbook listings.
func NewWithIsolation(export Exporter, mode sandbox.Mode) *Service {
	return NewWithReads(export, mode, nil)
}

func NewWithReads(export Exporter, mode sandbox.Mode, reads *sandbox.Reads) *Service {
	return &Service{isolation: mode, reads: reads, export: export, list: ansible.ListHosts, answered: map[string]map[string]bool{}}
}

// Asked is how many times the Service has started Ansible.
func (s *Service) Asked() int64 { return s.asked.Load() }

// key is what an answer is remembered by: the playbook's repository,
// commit and path, and the inventory's repository, commit and path, or a
// hash of the inventory mangest writes for servers added by hand.
func key(repo int64, commit, playbook string, inv Inventory, generated []byte) string {
	if generated != nil {
		sum := sha256.Sum256(generated)
		return fmt.Sprintf("%d\x00%s\x00%s\x00hand\x00%s", repo, commit, playbook, hex.EncodeToString(sum[:]))
	}
	return fmt.Sprintf("%d\x00%s\x00%s\x00file\x00%d\x00%s\x00%s", repo, commit, playbook, inv.RepositoryID, inv.Commit, inv.Path)
}

// Targeted returns the names of the hosts of inv that any play of playbook,
// in repository repo at commit, targets. A *ansible.ListHostsError means
// Ansible could not list them.
func (s *Service) Targeted(ctx context.Context, repo int64, commit, playbook string, inv Inventory) (map[string]bool, error) {
	if !filepath.IsLocal(filepath.FromSlash(playbook)) || (inv.Hosts == nil && !filepath.IsLocal(filepath.FromSlash(inv.Path))) {
		return nil, errors.New("targets: a path leaves its repository")
	}
	reads, err := s.reads.Select(s.isolation)
	if err != nil {
		return nil, err
	}
	if reads != nil {
		for _, host := range inv.Hosts {
			if host.KeyFile != "" {
				return nil, sandbox.ErrReadCredentials
			}
		}
	}
	var generated []byte
	if inv.Hosts != nil {
		if generated, err = ansible.Inventory(inv.Hosts); err != nil {
			return nil, fmt.Errorf("targets: inventory of the servers added by hand: %w", err)
		}
	}
	k := key(repo, commit, playbook, inv, generated)
	s.mu.Lock()
	got, ok := s.answered[k]
	s.mu.Unlock()
	if ok {
		return got, nil
	}

	tmp, err := os.MkdirTemp("", "mangest-targets-")
	if err != nil {
		return nil, fmt.Errorf("targets: %w", err)
	}
	defer os.RemoveAll(tmp)
	src := filepath.Join(tmp, "src")
	if err := s.export.Export(ctx, repo, commit, src); err != nil {
		return nil, fmt.Errorf("targets: copy the playbook's repository: %w", err)
	}
	call := ansible.ListHostsCall{Dir: src, Playbook: filepath.FromSlash(playbook)}
	if !fileInside(src, call.Playbook) {
		return nil, &ansible.ListHostsError{Output: "The playbook is not a file inside its repository."}
	}
	if _, err := os.Lstat(filepath.Join(src, "ansible.cfg")); err == nil {
		if !fileInside(src, "ansible.cfg") {
			return nil, &ansible.ListHostsError{Output: "The repository's ansible.cfg is not a file inside it."}
		}
		call.Config = filepath.Join(src, "ansible.cfg")
	}
	var other string
	if generated != nil {
		if reads == nil {
			call.Inventory = filepath.Join(tmp, "inventory.json")
			if err := os.WriteFile(call.Inventory, generated, 0o600); err != nil {
				return nil, fmt.Errorf("targets: %w", err)
			}
		}
	} else {
		dir := src
		if inv.RepositoryID != repo || inv.Commit != commit {
			dir = filepath.Join(tmp, "inventory")
			other = dir
			if err := s.export.Export(ctx, inv.RepositoryID, inv.Commit, dir); err != nil {
				return nil, fmt.Errorf("targets: copy the inventory's repository: %w", err)
			}
		}
		rel := filepath.FromSlash(inv.Path)
		if !fileInside(dir, rel) {
			return nil, &ansible.ListHostsError{Output: "The inventory file is not a file inside its repository."}
		}
		call.Inventory, call.FromFile = filepath.Join(dir, rel), true
	}
	// Listing hosts evaluates play keywords, so a lookup in one would run
	// here; such a playbook is not handed to Ansible at all.
	if err := guard(src, playbook); err != nil {
		return nil, err
	}
	s.asked.Add(1)
	var plays []ansible.PlayHosts
	if reads != nil {
		plays, err = reads.Targets(ctx, call, inv.Path, other, generated)
	} else {
		plays, err = s.list(ctx, call)
	}
	if err != nil {
		return nil, err
	}
	names := map[string]bool{}
	for _, p := range plays {
		for _, h := range p.Hosts {
			names[h] = true
		}
	}
	s.mu.Lock()
	if len(s.answered) >= maxRemembered {
		s.answered = map[string]map[string]bool{}
	}
	s.answered[k] = names
	s.mu.Unlock()
	return names, nil
}

// fileInside reports whether name, relative to dir, is a plain file whose
// path, links followed, stays inside dir.
func fileInside(dir, name string) bool {
	real, err := filepath.EvalSymlinks(filepath.Join(dir, name))
	if err != nil {
		return false
	}
	base, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(base, real)
	if err != nil || !filepath.IsLocal(rel) {
		return false
	}
	info, err := os.Stat(real)
	return err == nil && info.Mode().IsRegular()
}
