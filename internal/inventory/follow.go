package inventory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"mangest/internal/audit"
	"mangest/internal/credentials"
	"mangest/internal/servers"
	"mangest/internal/store"
)

// Errors of the calls on followed files.
var (
	// ErrSourceNotFound: inventory_source_not_found.
	ErrSourceNotFound = errors.New("inventory: no such followed file in the project")
	// ErrFollowed: inventory_followed.
	ErrFollowed = errors.New("inventory: the project already follows the file")
	// ErrRepositoryNotFound: repository_not_found.
	ErrRepositoryNotFound = errors.New("inventory: no such repository in the project")
)

// The values of FollowedFile.Status.
const (
	StatusRead       = "read"
	StatusUnreadable = "unreadable"
)

// FollowedFile is an inventory file a project follows: the contract's
// inventory source object.
type FollowedFile struct {
	ID                 int64               `json:"id"`
	ProjectID          int64               `json:"project_id"`
	RepositoryID       int64               `json:"repository_id"`
	Path               string              `json:"path"`
	Environment        servers.Environment `json:"environment"`
	SSHUser            string              `json:"ssh_user"`
	SSHKeyPath         string              `json:"ssh_key_path"`
	SSHCredentialID    *int64              `json:"ssh_credential_id"`
	BecomeCredentialID *int64              `json:"become_credential_id"`
	UsesSudo           bool                `json:"uses_sudo"`
	Status             string              `json:"status"`
	Error              string              `json:"error"`
	ReadCommit         string              `json:"read_commit"`
	ReadAt             *time.Time          `json:"read_at"`
	ServerCount        int                 `json:"server_count"`
	Skipped            []Skipped           `json:"skipped"`
	CreatedAt          time.Time           `json:"created_at"`
}

// FollowInput is the body of POST …/inventory-sources.
type FollowInput struct {
	RepositoryID       int64
	Path               string
	EnvironmentID      int64
	SSHUser            string
	SSHKeyPath         string
	SSHCredentialID    *int64
	BecomeCredentialID *int64
	UsesSudo           bool
}

// FileChange is a change to the settings of a followed file. A nil field
// stays as it is.
type FileChange struct {
	EnvironmentID      *int64
	SSHUser            *string
	SSHKeyPath         *string
	SSHCredentialID    servers.Optional[int64]
	BecomeCredentialID servers.Optional[int64]
	UsesSudo           *bool
}

// Changes is what reading one followed file again changed: an entry of a
// sync's inventory_changes.
type Changes struct {
	SourceID int64    `json:"source_id"`
	Path     string   `json:"path"`
	Status   string   `json:"status"`
	Added    []string `json:"added"`
	Updated  []string `json:"updated"`
	Removed  []string `json:"removed"`
}

// locks holds one lock per repository, so the files of a repository are
// read and their servers changed by one call at a time. Two reads of the
// same file at once would otherwise each see the other's work half done.
type locks struct {
	mu sync.Mutex
	m  map[int64]*keyLock
}

type keyLock struct {
	ch    chan struct{}
	users int
}

// lock takes the lock of key, or gives up when ctx ends.
func (l *locks) lock(ctx context.Context, key int64) (func(), error) {
	l.mu.Lock()
	k := l.m[key]
	if k == nil {
		k = &keyLock{ch: make(chan struct{}, 1)}
		l.m[key] = k
	}
	k.users++
	l.mu.Unlock()
	release := func() {
		l.mu.Lock()
		k.users--
		if k.users == 0 {
			delete(l.m, key)
		}
		l.mu.Unlock()
	}
	select {
	case k.ch <- struct{}{}:
		return func() { <-k.ch; release() }, nil
	case <-ctx.Done():
		release()
		return nil, context.Cause(ctx)
	}
}

const sourceColumns = `i.id, i.project_id, i.repository_id, i.path, e.id, e.name, e.protected,
	i.ssh_user, i.ssh_key_path, i.ssh_credential_id, i.become_credential_id, i.uses_sudo, i.status, i.error, i.read_commit, i.read_at, i.skipped_json,
	i.created_at, (SELECT COUNT(*) FROM servers s WHERE s.inventory_source_id = i.id AND s.in_inventory = 1)`

const sourceFrom = ` FROM inventory_sources i JOIN environments e ON e.id = i.environment_id`

type rowScanner interface{ Scan(dest ...any) error }

func scanSource(row rowScanner) (FollowedFile, error) {
	var (
		f                   FollowedFile
		readAt              sql.NullString
		sshCred, becomeCred sql.NullInt64
		skipped, created    string
	)
	if err := row.Scan(&f.ID, &f.ProjectID, &f.RepositoryID, &f.Path, &f.Environment.ID, &f.Environment.Name,
		&f.Environment.Protected, &f.SSHUser, &f.SSHKeyPath, &sshCred, &becomeCred, &f.UsesSudo, &f.Status, &f.Error, &f.ReadCommit,
		&readAt, &skipped, &created, &f.ServerCount); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return FollowedFile{}, ErrSourceNotFound
		}
		return FollowedFile{}, fmt.Errorf("read followed file: %w", err)
	}
	if sshCred.Valid {
		v := sshCred.Int64
		f.SSHCredentialID = &v
	}
	if becomeCred.Valid {
		v := becomeCred.Int64
		f.BecomeCredentialID = &v
	}
	if err := json.Unmarshal([]byte(skipped), &f.Skipped); err != nil {
		return FollowedFile{}, fmt.Errorf("followed file %d: skipped: %w", f.ID, err)
	}
	if f.Skipped == nil {
		f.Skipped = []Skipped{}
	}
	var err error
	if f.CreatedAt, err = time.Parse(time.RFC3339, created); err != nil {
		return FollowedFile{}, fmt.Errorf("followed file %d: created_at: %w", f.ID, err)
	}
	if readAt.Valid {
		t, err := time.Parse(time.RFC3339, readAt.String)
		if err != nil {
			return FollowedFile{}, fmt.Errorf("followed file %d: read_at: %w", f.ID, err)
		}
		t = t.UTC()
		f.ReadAt = &t
	}
	f.CreatedAt = f.CreatedAt.UTC()
	return f, nil
}

// List returns the files project follows, ordered by id.
func (s *Service) List(ctx context.Context, project int64) ([]FollowedFile, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+sourceColumns+sourceFrom+` WHERE i.project_id = ? ORDER BY i.id`, project)
	if err != nil {
		return nil, fmt.Errorf("list followed files: %w", err)
	}
	defer rows.Close()
	out := []FollowedFile{}
	for rows.Next() {
		f, err := scanSource(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list followed files: %w", err)
	}
	return out, nil
}

// Get returns a file project follows, or ErrSourceNotFound.
func (s *Service) Get(ctx context.Context, project, id int64) (FollowedFile, error) {
	return getSource(ctx, s.db, project, id)
}

type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func getSource(ctx context.Context, q rowQuerier, project, id int64) (FollowedFile, error) {
	return scanSource(q.QueryRowContext(ctx, `SELECT `+sourceColumns+sourceFrom+` WHERE i.project_id = ? AND i.id = ?`,
		project, id))
}

// checkSettings checks the settings a person gives a followed file.
func checkSettings(user, key string) error {
	if fe := servers.CheckFileUser(user); fe != nil {
		return fe
	}
	if fe := servers.CheckFileKeyPath(key); fe != nil {
		return fe
	}
	return nil
}

// Follow starts following the file in.Path of a repository of project:
// it reads the file, and adds a server for each host it may take. When
// the file is not an inventory file of the repository (ErrNotFound), is
// unreadable (*UnreadableError) or already followed (ErrFollowed), nothing
// is left behind. The new servers are tested in the background.
func (s *Service) Follow(ctx context.Context, project int64, in FollowInput) (FollowedFile, error) {
	if in.RepositoryID < 1 {
		return FollowedFile{}, &servers.FieldError{Field: "repository_id", Message: "repository_id must be the id of one of the project's repositories."}
	}
	if in.EnvironmentID < 1 {
		return FollowedFile{}, &servers.FieldError{Field: "environment_id", Message: "environment_id must be the id of one of the project's environments."}
	}
	if err := checkSettings(in.SSHUser, in.SSHKeyPath); err != nil {
		return FollowedFile{}, err
	}
	if err := s.validateCreds(ctx, project, in.SSHCredentialID, in.BecomeCredentialID); err != nil {
		return FollowedFile{}, err
	}
	if err := s.repositoryIn(ctx, project, in.RepositoryID); err != nil {
		return FollowedFile{}, err
	}
	if _, err := environmentIn(ctx, s.db, project, in.EnvironmentID); err != nil {
		return FollowedFile{}, err
	}
	unlock, err := s.locks.lock(ctx, in.RepositoryID)
	if err != nil {
		return FollowedFile{}, err
	}
	defer unlock()
	if err := s.notFollowed(ctx, in.RepositoryID, in.Path); err != nil {
		return FollowedFile{}, err
	}
	file, err := s.Read(ctx, in.RepositoryID, in.Path)
	if err != nil {
		return FollowedFile{}, err
	}

	now := s.now().UTC().Truncate(time.Second)
	var (
		out   FollowedFile
		tests []int64
	)
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := environmentIn(ctx, tx, project, in.EnvironmentID); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO inventory_sources
			(project_id, repository_id, path, environment_id, ssh_user, ssh_key_path, ssh_credential_id, become_credential_id, uses_sudo, created_by, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, project, in.RepositoryID, in.Path, in.EnvironmentID, in.SSHUser,
			in.SSHKeyPath, nullID(in.SSHCredentialID), nullID(in.BecomeCredentialID), in.UsesSudo, creatorID(ctx), now.Format(time.RFC3339))
		if isUniqueViolation(err) {
			return ErrFollowed
		}
		if err != nil {
			return fmt.Errorf("follow the file: %w", err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			return fmt.Errorf("follow the file: %w", err)
		}
		if err := audit.Record(ctx, tx, audit.Event{ProjectID: project, Action: "inventory_source.followed",
			SubjectType: "inventory_source", SubjectID: id, SubjectName: in.Path, At: now}); err != nil {
			return err
		}
		set := servers.FileSettings{SourceID: id, ProjectID: project, EnvironmentID: in.EnvironmentID,
			SSHUser: in.SSHUser, SSHKeyPath: in.SSHKeyPath, SSHCredentialID: in.SSHCredentialID,
			BecomeCredentialID: in.BecomeCredentialID, UsesSudo: in.UsesSudo}
		ch, err := s.apply(ctx, tx, set, in.RepositoryID, in.Path, file, now)
		if err != nil {
			return err
		}
		tests = ch.Test
		out, err = getSource(ctx, tx, project, id)
		return err
	})
	if err != nil {
		return FollowedFile{}, err
	}
	s.servers.TestLater(project, tests...)
	return out, nil
}

// Change changes the settings of a file project follows. Every server the
// file lists takes the new settings and is tested again. Only a read
// changes which hosts are servers, so a change adds none, removes none and
// leaves skipped, status, error and the read as they are. The values the
// settings do not replace come from the file as its last good read found
// it, at read_commit, so a change does not need the file to be readable
// now. Each change is made to the settings as they are when it holds the
// repository's lock, so two changes of different fields both stay.
func (s *Service) Change(ctx context.Context, project, id int64, ch FileChange) (FollowedFile, error) {
	if ch.EnvironmentID != nil && *ch.EnvironmentID < 1 {
		return FollowedFile{}, &servers.FieldError{Field: "environment_id", Message: "environment_id must be the id of one of the project's environments."}
	}
	// The values not sent are the file's own, checked when they were set.
	if err := checkSettings(valueOr(ch.SSHUser, ""), valueOr(ch.SSHKeyPath, "")); err != nil {
		return FollowedFile{}, err
	}
	if ch.EnvironmentID != nil {
		if _, err := environmentIn(ctx, s.db, project, *ch.EnvironmentID); err != nil {
			return FollowedFile{}, err
		}
	}
	f, err := s.Get(ctx, project, id)
	if err != nil {
		return FollowedFile{}, err
	}
	unlock, err := s.locks.lock(ctx, f.RepositoryID)
	if err != nil {
		return FollowedFile{}, err
	}
	defer unlock()
	// Only a read changes read_commit, and every read holds the lock.
	f, err = s.Get(ctx, project, id)
	if err != nil {
		return FollowedFile{}, err
	}
	file, err := s.readAt(ctx, s.source, f.RepositoryID, f.Path, f.ReadCommit)
	if err != nil {
		return FollowedFile{}, err
	}

	now := s.now().UTC().Truncate(time.Second)
	var (
		out   FollowedFile
		tests []int64
	)
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		cur, err := getSource(ctx, tx, project, id)
		if err != nil {
			return err
		}
		set := servers.FileSettings{SourceID: id, ProjectID: project, EnvironmentID: valueOr(ch.EnvironmentID, cur.Environment.ID),
			SSHUser: valueOr(ch.SSHUser, cur.SSHUser), SSHKeyPath: valueOr(ch.SSHKeyPath, cur.SSHKeyPath),
			SSHCredentialID: cur.SSHCredentialID, BecomeCredentialID: cur.BecomeCredentialID,
			UsesSudo: valueOr(ch.UsesSudo, cur.UsesSudo)}
		if ch.SSHCredentialID.Sent {
			if ch.SSHCredentialID.Null || ch.SSHCredentialID.Value == 0 {
				set.SSHCredentialID = nil
			} else if ch.SSHCredentialID.Value < 1 {
				return &servers.FieldError{Field: "ssh_credential_id", Message: "ssh_credential_id must be a positive credential id."}
			} else {
				if err := s.validateCreds(ctx, project, &ch.SSHCredentialID.Value, nil); err != nil {
					return err
				}
				v := ch.SSHCredentialID.Value
				set.SSHCredentialID = &v
			}
		}
		if ch.BecomeCredentialID.Sent {
			if ch.BecomeCredentialID.Null || ch.BecomeCredentialID.Value == 0 {
				set.BecomeCredentialID = nil
			} else if ch.BecomeCredentialID.Value < 1 {
				return &servers.FieldError{Field: "become_credential_id", Message: "become_credential_id must be a positive credential id."}
			} else {
				if err := s.validateCreds(ctx, project, nil, &ch.BecomeCredentialID.Value); err != nil {
					return err
				}
				v := ch.BecomeCredentialID.Value
				set.BecomeCredentialID = &v
			}
		}
		if _, err := environmentIn(ctx, tx, project, set.EnvironmentID); err != nil {
			return err
		}
		diff := audit.Changes{}
		diff.Note("environment_id", cur.Environment.ID, set.EnvironmentID)
		diff.Note("ssh_user", cur.SSHUser, set.SSHUser)
		diff.Note("ssh_key_path", cur.SSHKeyPath, set.SSHKeyPath)
		if !equalInt64Ptr(cur.SSHCredentialID, set.SSHCredentialID) {
			diff["ssh_credential_id"] = [2]any{int64OrNil(cur.SSHCredentialID), int64OrNil(set.SSHCredentialID)}
		}
		if !equalInt64Ptr(cur.BecomeCredentialID, set.BecomeCredentialID) {
			diff["become_credential_id"] = [2]any{int64OrNil(cur.BecomeCredentialID), int64OrNil(set.BecomeCredentialID)}
		}
		diff.Note("uses_sudo", cur.UsesSudo, set.UsesSudo)
		if _, err := tx.ExecContext(ctx, `UPDATE inventory_sources SET environment_id = ?, ssh_user = ?,
			ssh_key_path = ?, ssh_credential_id = ?, become_credential_id = ?, uses_sudo = ? WHERE id = ?`,
			set.EnvironmentID, set.SSHUser, set.SSHKeyPath, nullID(set.SSHCredentialID), nullID(set.BecomeCredentialID),
			set.UsesSudo, id); err != nil {
			return fmt.Errorf("change the followed file: %w", err)
		}
		if len(diff) > 0 {
			if err := audit.Record(ctx, tx, audit.Event{ProjectID: project, Action: "inventory_source.updated",
				SubjectType: "inventory_source", SubjectID: id, SubjectName: cur.Path, Changes: diff, At: now}); err != nil {
				return err
			}
		}
		hosts, _, err := planHosts(ctx, tx, project, cur.RepositoryID, cur.Path, file)
		if err != nil {
			return err
		}
		res, err := s.servers.ApplySettings(ctx, tx, set, hosts)
		if err != nil {
			return err
		}
		tests = res.Test
		out, err = getSource(ctx, tx, project, id)
		return err
	})
	if err != nil {
		return FollowedFile{}, err
	}
	s.servers.TestLater(project, tests...)
	return out, nil
}

// valueOr is *p, or or when p is nil.
func valueOr[T any](p *T, or T) T {
	if p == nil {
		return or
	}
	return *p
}

// ReadAgain reads a file project follows again in the checkout as it is,
// and makes its servers match. A file that cannot be read is recorded as
// unreadable, and its servers stay as they are.
func (s *Service) ReadAgain(ctx context.Context, project, id int64) (FollowedFile, error) {
	f, err := s.Get(ctx, project, id)
	if err != nil {
		return FollowedFile{}, err
	}
	unlock, err := s.locks.lock(ctx, f.RepositoryID)
	if err != nil {
		return FollowedFile{}, err
	}
	defer unlock()
	if _, err := s.readSource(ctx, s.source, project, id); err != nil {
		return FollowedFile{}, err
	}
	return s.Get(ctx, project, id)
}

// AfterSync reads every followed file of repository id again, after a
// good sync, and makes their servers match. Its changes are mangest's own.
// It answers one entry per file, ordered by the file's id.
func (s *Service) AfterSync(ctx context.Context, id int64) ([]Changes, error) {
	// The sync is done: reading its files is no longer the caller's to
	// stop half way. Each read has its own time limit.
	ctx = audit.WithActor(context.WithoutCancel(ctx), audit.Mangest)
	unlock, err := s.locks.lock(ctx, id)
	if err != nil {
		return nil, err
	}
	defer unlock()
	return s.afterSync(ctx, id, s.source)
}

// HoldFiles waits for the lock under which repository id's followed files
// are read, or for ctx to end, and holds it until the returned function is
// called. Every reader takes it before the repository's own lock, which
// reading through Source takes. Starting a run does the same: it holds
// this, then pins the repository (repos.Pin), syncs and reads the files
// again with AfterSyncHeld, so the two locks are always taken in one order.
func (s *Service) HoldFiles(ctx context.Context, id int64) (func(), error) {
	return s.locks.lock(ctx, id)
}

// AfterSyncHeld is AfterSync for a caller that holds HoldFiles for
// repository id. It reads the files through src, such as the repos.Pin the
// caller synced with, which reading through Source would wait for.
func (s *Service) AfterSyncHeld(ctx context.Context, id int64, src Source) ([]Changes, error) {
	return s.afterSync(audit.WithActor(context.WithoutCancel(ctx), audit.Mangest), id, src)
}

// afterSync is AfterSync once the lock is held.
func (s *Service) afterSync(ctx context.Context, id int64, src Source) ([]Changes, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, project_id FROM inventory_sources WHERE repository_id = ? ORDER BY id`, id)
	if err != nil {
		return nil, fmt.Errorf("list the repository's followed files: %w", err)
	}
	type ref struct{ id, project int64 }
	var refs []ref
	for rows.Next() {
		var r ref
		if err := rows.Scan(&r.id, &r.project); err != nil {
			rows.Close()
			return nil, fmt.Errorf("list the repository's followed files: %w", err)
		}
		refs = append(refs, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("list the repository's followed files: %w", err)
	}
	rows.Close()

	out := []Changes{}
	for _, r := range refs {
		ch, err := s.readSource(ctx, src, r.project, r.id)
		if errors.Is(err, ErrSourceNotFound) {
			// No longer followed since the list was read.
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, ch)
	}
	return out, nil
}

// readSource reads a followed file again in the checkout as it is, through
// src, and makes its servers match, or records it as unreadable. The
// caller holds the repository's lock.
func (s *Service) readSource(ctx context.Context, src Source, project, id int64) (Changes, error) {
	f, err := s.Get(ctx, project, id)
	if err != nil {
		return Changes{}, err
	}
	file, rerr := s.readFollowed(ctx, src, f.RepositoryID, f.Path)
	var ue *UnreadableError
	if rerr != nil && !errors.As(rerr, &ue) {
		return Changes{}, rerr
	}

	now := s.now().UTC().Truncate(time.Second)
	out := Changes{SourceID: id, Path: f.Path, Added: []string{}, Updated: []string{}, Removed: []string{}}
	var tests, keysLost []int64
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		cur, err := getSource(ctx, tx, project, id)
		if err != nil {
			return err
		}
		if ue != nil {
			out.Status = StatusUnreadable
			_, err := tx.ExecContext(ctx, `UPDATE inventory_sources SET status = ?, error = ? WHERE id = ?`,
				StatusUnreadable, ue.Message, id)
			if err != nil {
				return fmt.Errorf("record the failed read: %w", err)
			}
			return nil
		}
		set := servers.FileSettings{SourceID: id, ProjectID: project, EnvironmentID: cur.Environment.ID,
			SSHUser: cur.SSHUser, SSHKeyPath: cur.SSHKeyPath, SSHCredentialID: cur.SSHCredentialID,
			BecomeCredentialID: cur.BecomeCredentialID, UsesSudo: cur.UsesSudo}
		ch, err := s.apply(ctx, tx, set, cur.RepositoryID, cur.Path, file, now)
		if err != nil {
			return err
		}
		out.Status = StatusRead
		out.Added, out.Updated, out.Removed, tests, keysLost = ch.Added, ch.Updated, ch.Removed, ch.Test, ch.KeysLost
		return nil
	})
	if err != nil {
		return Changes{}, err
	}
	if err := s.servers.DropHostKeys(ctx, project, keysLost...); err != nil {
		return Changes{}, err
	}
	s.servers.TestLater(project, tests...)
	return out, nil
}

// readFollowed reads a followed file in the checkout as it is. A file the
// repository no longer has is unreadable, not ErrNotFound: it is still
// followed.
func (s *Service) readFollowed(ctx context.Context, src Source, repo int64, path string) (File, error) {
	sc, err := src.Scan(ctx, repo)
	if err != nil {
		return File{}, err
	}
	if !slices.Contains(sc.Inventories, path) {
		return File{}, &UnreadableError{Message: fmt.Sprintf(
			"%s is no longer an inventory file of the repository at commit %.12s. Put it back, or stop following it.", path, sc.Commit)}
	}
	return s.readAt(ctx, src, repo, path, sc.Commit)
}

// apply makes the servers of a followed file match file, in tx, and records
// the read on the followed file: the hosts it skipped, its commit and when.
func (s *Service) apply(ctx context.Context, tx *sql.Tx, set servers.FileSettings, repo int64, path string,
	file File, now time.Time) (servers.FileChanges, error) {
	hosts, skipped, err := planHosts(ctx, tx, set.ProjectID, repo, path, file)
	if err != nil {
		return servers.FileChanges{}, err
	}
	ch, err := s.servers.ApplyFile(ctx, tx, set, hosts)
	if err != nil {
		return servers.FileChanges{}, err
	}
	skippedJSON, err := json.Marshal(skipped)
	if err != nil {
		return servers.FileChanges{}, fmt.Errorf("record the skipped hosts: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE inventory_sources SET status = ?, error = '',
		read_commit = ?, read_at = ?, skipped_json = ? WHERE id = ?`, StatusRead, file.Commit,
		now.Format(time.RFC3339), string(skippedJSON), set.SourceID); err != nil {
		return servers.FileChanges{}, fmt.Errorf("record the read: %w", err)
	}
	return ch, nil
}

// planHosts applies the contract's rules to the hosts of file, in tx, with
// the names of project's servers from elsewhere skipped.
func planHosts(ctx context.Context, tx *sql.Tx, project, repo int64, path string, file File) ([]servers.FileHost, []Skipped, error) {
	taken, err := takenNames(ctx, tx, project, repo, path)
	if err != nil {
		return nil, nil, err
	}
	hosts, skipped := Plan(file.Hosts, func(name string) bool { return taken[name] })
	out := make([]servers.FileHost, len(hosts))
	for i, h := range hosts {
		out[i] = servers.FileHost{Name: h.Name, Address: h.Address, SSHPort: h.SSHPort, SSHUser: h.SSHUser,
			Connection: h.Connection, Groups: h.Groups}
	}
	return out, skipped, nil
}

// Unfollow stops following a file of project, and removes its servers.
// Past runs keep their results, with the servers' names. A
// *servers.BusyError means one of the servers is in a running run.
func (s *Service) Unfollow(ctx context.Context, project, id int64) error {
	f, err := s.Get(ctx, project, id)
	if err != nil {
		return err
	}
	unlock, err := s.locks.lock(ctx, f.RepositoryID)
	if err != nil {
		return err
	}
	defer unlock()
	now := s.now().UTC().Truncate(time.Second)
	var gone []int64
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		cur, err := getSource(ctx, tx, project, id)
		if err != nil {
			return err
		}
		removed, err := servers.RemoveFile(ctx, tx, id)
		if err != nil {
			return err
		}
		for _, srv := range removed {
			gone = append(gone, srv.ID)
		}
		for _, srv := range removed {
			if err := audit.Record(ctx, tx, audit.Event{ProjectID: project, Action: "server.removed",
				SubjectType: "server", SubjectID: srv.ID, SubjectName: srv.Name, At: now}); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM inventory_sources WHERE id = ?`, id); err != nil {
			return fmt.Errorf("stop following the file: %w", err)
		}
		return audit.Record(ctx, tx, audit.Event{ProjectID: project, Action: "inventory_source.unfollowed",
			SubjectType: "inventory_source", SubjectID: id, SubjectName: cur.Path, At: now})
	})
	if err != nil {
		return err
	}
	// The servers are gone; so are their host key files.
	return s.servers.DropHostKeys(ctx, project, gone...)
}

// repositoryIn checks that repository id is one of project's.
func (s *Service) repositoryIn(ctx context.Context, project, id int64) error {
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM repositories WHERE project_id = ? AND id = ?`, project, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrRepositoryNotFound
	}
	if err != nil {
		return fmt.Errorf("find repository: %w", err)
	}
	return nil
}

// notFollowed returns ErrFollowed when the file is already followed.
func (s *Service) notFollowed(ctx context.Context, repo int64, path string) error {
	var followed bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM inventory_sources
		WHERE repository_id = ? AND path = ?)`, repo, path).Scan(&followed); err != nil {
		return fmt.Errorf("find followed file: %w", err)
	}
	if followed {
		return ErrFollowed
	}
	return nil
}

// environmentIn returns environment id of project, or
// servers.ErrEnvironmentNotFound.
func environmentIn(ctx context.Context, q rowQuerier, project, id int64) (servers.Environment, error) {
	var env servers.Environment
	err := q.QueryRowContext(ctx, `SELECT id, name, protected FROM environments WHERE project_id = ? AND id = ?`,
		project, id).Scan(&env.ID, &env.Name, &env.Protected)
	if errors.Is(err, sql.ErrNoRows) {
		return servers.Environment{}, servers.ErrEnvironmentNotFound
	}
	if err != nil {
		return servers.Environment{}, fmt.Errorf("find environment: %w", err)
	}
	return env, nil
}

// inTx runs fn in a transaction, which the store begins with the write
// lock, and commits it when fn returns nil.
func (s *Service) inTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	if err := fn(tx); err != nil {
		if rbErr := tx.Rollback(); rbErr != nil {
			return errors.Join(err, fmt.Errorf("rollback: %w", rbErr))
		}
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// creatorID is the person acting, or the first admin when mangest acts by
// itself, as for a repository.
func creatorID(ctx context.Context) int64 {
	if id := audit.ActorOf(ctx).UserID; id != 0 {
		return id
	}
	return store.AdminUserID
}

func (s *Service) validateCreds(ctx context.Context, project int64, sshCredID, becomeCredID *int64) error {
	if sshCredID == nil && becomeCredID == nil {
		return nil
	}
	if s.creds == nil {
		return errors.New("inventory: credentials service is not configured")
	}
	if sshCredID != nil {
		if *sshCredID < 1 {
			return &servers.FieldError{Field: "ssh_credential_id", Message: "ssh_credential_id must be a positive credential id."}
		}
		if _, err := s.creds.ValidateRef(ctx, project, *sshCredID, credentials.KindSSHKey); err != nil {
			return err
		}
	}
	if becomeCredID != nil {
		if *becomeCredID < 1 {
			return &servers.FieldError{Field: "become_credential_id", Message: "become_credential_id must be a positive credential id."}
		}
		if _, err := s.creds.ValidateRef(ctx, project, *becomeCredID, credentials.KindBecomePassword); err != nil {
			return err
		}
	}
	return nil
}

func nullID(v *int64) any {
	if v == nil || *v == 0 {
		return nil
	}
	return *v
}

func equalInt64Ptr(a, b *int64) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func int64OrNil(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

// isUniqueViolation reports whether err is SQLite's UNIQUE constraint
// failure.
func isUniqueViolation(err error) bool {
	var se *sqlite.Error
	return errors.As(err, &se) && se.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE
}
