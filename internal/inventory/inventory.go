// Package inventory reads a repository's inventory files into the hosts
// mangest can take as servers (docs/api-slice-2.md, "Inventory files").
package inventory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"mangest/internal/ansible"
	"mangest/internal/credentials"
	"mangest/internal/repos"
	"mangest/internal/sandbox"
	"mangest/internal/servers"
)

// ErrNotFound means the path is not one of the inventory files the scan
// of the repository found: inventory_not_found.
var ErrNotFound = errors.New("inventory: not an inventory file of the repository")

// UnreadableError means the file cannot be read as a static inventory:
// inventory_unreadable.
type UnreadableError struct {
	// Message is one or two plain sentences.
	Message string
	// Output is Ansible's own messages about the file, with nothing of the
	// file in them (see ansible.ListError), or "" when Ansible was not
	// asked or said nothing.
	Output string
}

func (e *UnreadableError) Error() string { return e.Message }

// Source gives the repository's scan and files. *repos.Service is one.
type Source interface {
	// Scan scans the repository's checkout as it is.
	Scan(ctx context.Context, id int64) (repos.Scan, error)
	// Export writes the repository's files at commit into dest, a folder
	// that does not exist yet.
	Export(ctx context.Context, id int64, commit, dest string) error
}

// Config is what a Service needs besides the database.
type Config struct {
	RunnerIsolation sandbox.Mode
	Reads           *sandbox.Reads

	Source Source
	// Servers keeps the servers a followed file gives, and tests them.
	Servers *servers.Service
	// Timeout bounds one read of a file by Ansible. The program gives it
	// the limit of a connection test, servers.DefaultTestTimeout.
	Timeout time.Duration
	// Now gives the current time. Nil means time.Now.
	Now func() time.Time
	// Credentials validates ssh_key and become_password attachments.
	Credentials *credentials.Service
}

// Service reads inventory files, and keeps the files a project follows.
type Service struct {
	isolation sandbox.Mode
	reads     *sandbox.Reads

	db      *sql.DB
	source  Source
	servers *servers.Service
	timeout time.Duration
	now     func() time.Time
	creds   *credentials.Service
	locks   locks
}

// New returns a Service.
func New(db *sql.DB, cfg Config) (*Service, error) {
	if cfg.Source == nil {
		return nil, errors.New("inventory: no source of repository files")
	}
	if cfg.Servers == nil {
		return nil, errors.New("inventory: no servers service")
	}
	if cfg.Timeout <= 0 {
		return nil, errors.New("inventory: no time limit for reading a file")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Service{isolation: cfg.RunnerIsolation, reads: cfg.Reads,
		db: db, source: cfg.Source, servers: cfg.Servers, timeout: cfg.Timeout, now: cfg.Now, creds: cfg.Credentials,
		locks: locks{m: map[int64]*keyLock{}}}, nil
}

// File is what Ansible read from one inventory file: the hosts with only
// their connection variables.
type File struct {
	Path string
	// Commit is the repository's commit the file was read at.
	Commit string
	Hosts  []ansible.ListedHost
}

// Read reads the inventory file path of repository id, in a copy of the
// repository's files at the commit its checkout holds. Errors: ErrNotFound,
// *UnreadableError, ansible.ErrInventoryNotInstalled, the repos package's
// errors, or the context's cause.
func (s *Service) Read(ctx context.Context, id int64, path string) (File, error) {
	// fs.ValidPath refuses "..", ".", empty parts and a leading "/" before
	// the scan is asked; nothing else of the request's text is trusted
	// either, since only a path equal to one the scan lists is read.
	if !fs.ValidPath(path) || path == "." {
		return File{}, ErrNotFound
	}
	sc, err := s.source.Scan(ctx, id)
	if err != nil {
		return File{}, err
	}
	if !slices.Contains(sc.Inventories, path) {
		return File{}, ErrNotFound
	}
	return s.readAt(ctx, s.source, id, path, sc.Commit)
}

// readAt reads the inventory file path of repository id in a copy of the
// repository's files at commit. The caller has checked path.
func (s *Service) readAt(ctx context.Context, src Source, id int64, path, commit string) (File, error) {
	reads, err := s.reads.Select(s.isolation)
	if err != nil {
		return File{}, err
	}
	tmp, err := os.MkdirTemp("", "mangest-read-*")
	if err != nil {
		return File{}, fmt.Errorf("inventory: read: %w", err)
	}
	defer os.RemoveAll(tmp)
	dir := filepath.Join(tmp, "files")
	// The record's commit, which the scan read; a sync meanwhile does
	// not change what is read.
	if err := src.Export(ctx, id, commit, dir); err != nil {
		return File{}, err
	}
	// A link in the repository can lead outside its files. Ansible gets
	// the file and the repository's ansible.cfg only when each is a file
	// inside this copy, links followed, as for a run.
	if !fileInside(dir, path) {
		return File{}, &UnreadableError{Message: fmt.Sprintf(
			"%s is not a plain file inside the repository at commit %.12s, so mangest does not read it. Make it a file in the repository, not a link that leads outside it.", path, commit)}
	}
	call := ansible.ListCall{Dir: dir, File: path, Timeout: s.timeout}
	if _, err := os.Lstat(filepath.Join(dir, "ansible.cfg")); !errors.Is(err, fs.ErrNotExist) {
		if !fileInside(dir, "ansible.cfg") {
			return File{}, &UnreadableError{Message: fmt.Sprintf(
				"The repository's ansible.cfg at commit %.12s is not a file inside the repository, so mangest does not read the inventory with it. Make ansible.cfg a plain file in the repository, or remove it.", commit)}
		}
		call.Config = filepath.Join(dir, "ansible.cfg")
	}
	list := ansible.ListInventory
	if reads != nil {
		list = reads.Inventory
	}
	hosts, err := list(ctx, call)
	if err != nil {
		return File{}, unreadable(err, path, s.timeout)
	}
	return File{Path: path, Commit: commit, Hosts: hosts}, nil
}

// unreadable turns a failed read into an *UnreadableError; other errors
// pass through.
func unreadable(err error, path string, timeout time.Duration) error {
	var le *ansible.ListError
	if !errors.As(err, &le) {
		return err
	}
	switch le.Kind {
	case ansible.ListTimedOut:
		return &UnreadableError{Message: fmt.Sprintf(
			"Reading %s took longer than %s, so mangest stopped it. Make the file smaller, then try again.", path, timeout), Output: le.Output}
	case ansible.ListTooLarge:
		return &UnreadableError{Message: fmt.Sprintf(
			"%s gives more host details than mangest reads from one file. Split it into smaller files, then try again.", path)}
	case ansible.ListScript:
		return &UnreadableError{Message: fmt.Sprintf(
			"%s is a script: it is executable or starts with \"#!\", and mangest never runs one. If it is an INI or YAML list of hosts, remove its execute permission and any \"#!\" line, then try again.", path)}
	case ansible.ListTooManyHosts:
		return &UnreadableError{Message: fmt.Sprintf(
			"%s lists %d hosts, and mangest reads at most %d from one file. Split it into smaller files, then try again.", path, le.Hosts, ansible.MaxListedHosts)}
	}
	return &UnreadableError{Message: fmt.Sprintf(
		"Ansible could not read %s as a list of hosts. mangest reads only INI and YAML files that list hosts, not scripts or files that ask Ansible to build the list; details.output has Ansible's text.", path), Output: le.Output}
}

// fileInside reports whether name is a regular file inside dir, links
// followed. os.Root refuses a link that leads out of dir.
func fileInside(dir, name string) bool {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer root.Close()
	info, err := root.Stat(filepath.FromSlash(name))
	return err == nil && info.Mode().IsRegular()
}

// Preview is what following a file would give: GET
// …/repositories/{id}/inventory.
type Preview struct {
	Path    string    `json:"path"`
	Hosts   []Host    `json:"hosts"`
	Skipped []Skipped `json:"skipped"`
}

// Preview reads the file and applies the skip rules for project, without
// changing anything. Errors are Read's.
func (s *Service) Preview(ctx context.Context, project, id int64, path string) (Preview, error) {
	f, err := s.Read(ctx, id, path)
	if err != nil {
		return Preview{}, err
	}
	taken, err := takenNames(ctx, s.db, project, id, path)
	if err != nil {
		return Preview{}, err
	}
	hosts, skipped := Plan(f.Hosts, func(name string) bool { return taken[name] })
	return Preview{Path: path, Hosts: hosts, Skipped: skipped}, nil
}

// querier is a database or a transaction.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// takenNames lists the names of project's servers that come from
// somewhere other than the file path of repository id: added by hand, or
// from another followed file.
func takenNames(ctx context.Context, q querier, project, id int64, path string) (map[string]bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT s.name FROM servers s
		LEFT JOIN inventory_sources i ON i.id = s.inventory_source_id
		WHERE s.project_id = ?
		AND NOT (s.origin = 'inventory' AND i.repository_id IS ? AND i.path IS ?)`, project, id, path)
	if err != nil {
		return nil, fmt.Errorf("inventory: list server names: %w", err)
	}
	defer rows.Close()
	taken := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("inventory: list server names: %w", err)
		}
		taken[name] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("inventory: list server names: %w", err)
	}
	return taken, nil
}
