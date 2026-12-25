package servers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"time"

	"mangest/internal/audit"
)

// FileHost is a host a followed file lists, as mangest takes it
// (docs/api-slice-2.md, "Servers": the rule for origin inventory).
type FileHost struct {
	Name       string
	Address    string
	SSHPort    int
	SSHUser    string
	Connection string
	Groups     []string
}

// FileSettings are a followed file's settings, which every server from it
// takes.
type FileSettings struct {
	SourceID      int64
	ProjectID     int64
	EnvironmentID int64
	// SSHUser, when set, replaces the user the file gives each host.
	SSHUser            string
	SSHKeyPath         string
	SSHCredentialID    *int64
	BecomeCredentialID *int64
	UsesSudo           bool
}

// FileChanges is what ApplyFile changed. The names are sorted.
type FileChanges struct {
	Added   []string
	Updated []string
	Removed []string
	// Test lists the servers that need a connection test, in no order.
	Test []int64
	// KeysLost lists the servers whose host key the change cleared. The
	// caller drops their files (Service.DropHostKeys) once the
	// transaction is committed.
	KeysLost []int64
}

// fileServer is a server of a followed file as ApplyFile compares it.
type fileServer struct {
	id          int64
	name        string
	in          bool
	environment int64
	connection  string
	address     string
	user        string
	port        int
	key         string
	sshCred     *int64
	becomeCred  *int64
	sudo        bool
	groups      []string
}

// notTestedJSON is the test of a server whose test has not finished.
const notTestedJSON = `{}`

// ApplyFile makes the servers of the followed file set.SourceID match
// hosts, in tx, by the contract's table ("What a read changes"): a new host
// is added, a changed one updated, a gone one marked as no longer in the
// file, and one that is back takes its old server again. Each changed
// server gets one event, by mangest. A server that needs a test is marked
// not_tested and listed in Test; one whose groups alone changed is not.
// hosts must hold no name of a server from elsewhere. A server no longer
// in the file keeps the values it had.
func (s *Service) ApplyFile(ctx context.Context, tx *sql.Tx, set FileSettings, hosts []FileHost) (FileChanges, error) {
	return s.applyFile(ctx, tx, set, hosts, false)
}

// ApplySettings gives the followed file's new settings to every server the
// file lists, in tx, and marks each for a test again, with one event per
// server whose values changed, by mangest. hosts is the file as its last
// good read found it, for the values the settings do not replace. Only a
// read decides which hosts are servers: a host with no server in the file,
// one skipped by that read, is left without one even if it could have one
// now, no server is added, and none is marked as no longer in the file.
func (s *Service) ApplySettings(ctx context.Context, tx *sql.Tx, set FileSettings, hosts []FileHost) (FileChanges, error) {
	return s.applyFile(ctx, tx, set, hosts, true)
}

// applyFile is ApplyFile, or with settingsOnly ApplySettings.
func (s *Service) applyFile(ctx context.Context, tx *sql.Tx, set FileSettings, hosts []FileHost, settingsOnly bool) (FileChanges, error) {
	ctx = audit.WithActor(ctx, audit.Mangest)
	now := s.now().UTC().Truncate(time.Second)
	changes := FileChanges{Added: []string{}, Updated: []string{}, Removed: []string{}}

	existing, err := fileServers(ctx, tx, set.SourceID)
	if err != nil {
		return FileChanges{}, err
	}
	listed := map[string]bool{}
	for _, h := range hosts {
		if settingsOnly && !existing[h.Name].in {
			continue
		}
		listed[h.Name] = true
		want := fileServer{name: h.Name, in: true, environment: set.EnvironmentID, connection: h.Connection,
			address: h.Address, user: h.SSHUser, port: h.SSHPort, key: set.SSHKeyPath,
			sshCred: set.SSHCredentialID, becomeCred: set.BecomeCredentialID, sudo: set.UsesSudo,
			groups: slices.Sorted(slices.Values(h.Groups))}
		if set.SSHUser != "" {
			want.user = set.SSHUser
		}
		have, ok := existing[h.Name]
		if !ok {
			id, err := insertFromFile(ctx, tx, set, want, now)
			if err != nil {
				return FileChanges{}, err
			}
			changes.Added = append(changes.Added, h.Name)
			changes.Test = append(changes.Test, id)
			continue
		}
		want.id = have.id
		diff := audit.Changes{}
		diff.Note("in_inventory", have.in, true)
		diff.Note("environment_id", have.environment, want.environment)
		diff.Note("connection", have.connection, want.connection)
		diff.Note("address", have.address, want.address)
		diff.Note("ssh_user", have.user, want.user)
		diff.Note("ssh_port", have.port, want.port)
		diff.Note("ssh_key_path", have.key, want.key)
		if !equalInt64Ptr(have.sshCred, want.sshCred) {
			diff["ssh_credential_id"] = [2]any{int64OrNil(have.sshCred), int64OrNil(want.sshCred)}
		}
		if !equalInt64Ptr(have.becomeCred, want.becomeCred) {
			diff["become_credential_id"] = [2]any{int64OrNil(have.becomeCred), int64OrNil(want.becomeCred)}
		}
		diff.Note("uses_sudo", have.sudo, want.sudo)
		groupsChanged := !slices.Equal(have.groups, want.groups)
		if groupsChanged {
			diff["groups"] = [2]any{have.groups, want.groups}
		}
		retest := settingsOnly || len(diff) > 0 && !(len(diff) == 1 && groupsChanged)
		if len(diff) == 0 && !retest {
			continue
		}
		if err := updateFromFile(ctx, tx, want, groupsChanged, retest); err != nil {
			return FileChanges{}, err
		}
		lost, err := loseHostKey(ctx, tx, set.ProjectID, have.id, h.Name,
			keyPlace{have.connection, have.address, have.port}, keyPlace{want.connection, want.address, want.port}, now)
		if err != nil {
			return FileChanges{}, err
		}
		if lost {
			changes.KeysLost = append(changes.KeysLost, have.id)
		}
		if retest {
			changes.Test = append(changes.Test, have.id)
		}
		if len(diff) == 0 {
			// Only a test again, for settings that are the same.
			continue
		}
		if err := audit.Record(ctx, tx, audit.Event{ProjectID: set.ProjectID, Action: "server.updated",
			SubjectType: "server", SubjectID: have.id, SubjectName: h.Name, Changes: diff, At: now}); err != nil {
			return FileChanges{}, err
		}
		if have.in {
			changes.Updated = append(changes.Updated, h.Name)
		} else {
			changes.Added = append(changes.Added, h.Name)
		}
	}
	for _, have := range existing {
		if settingsOnly || !have.in || listed[have.name] {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE servers SET in_inventory = 0, left_inventory_at = ? WHERE id = ?`,
			now.Format(time.RFC3339), have.id); err != nil {
			return FileChanges{}, fmt.Errorf("mark server %s as out of the file: %w", have.name, err)
		}
		if err := audit.Record(ctx, tx, audit.Event{ProjectID: set.ProjectID, Action: "server.left_inventory",
			SubjectType: "server", SubjectID: have.id, SubjectName: have.name,
			Changes: audit.Changes{"in_inventory": {true, false}}, At: now}); err != nil {
			return FileChanges{}, err
		}
		changes.Removed = append(changes.Removed, have.name)
	}
	sort.Strings(changes.Added)
	sort.Strings(changes.Updated)
	sort.Strings(changes.Removed)
	return changes, nil
}

// fileServers reads the servers of a followed file, by name.
func fileServers(ctx context.Context, tx *sql.Tx, source int64) (map[string]fileServer, error) {
	rows, err := tx.QueryContext(ctx, `SELECT s.id, s.name, s.in_inventory, s.environment_id, s.connection,
		s.address, s.ssh_user, s.ssh_port, s.ssh_key_path, s.ssh_credential_id, s.become_credential_id, s.uses_sudo,
		(SELECT json_group_array(g.name) FROM server_groups g WHERE g.server_id = s.id)
		FROM servers s WHERE s.inventory_source_id = ? ORDER BY s.id`, source)
	if err != nil {
		return nil, fmt.Errorf("read the file's servers: %w", err)
	}
	defer rows.Close()
	out := map[string]fileServer{}
	for rows.Next() {
		var (
			f                   fileServer
			groups              string
			sshCred, becomeCred sql.NullInt64
		)
		if err := rows.Scan(&f.id, &f.name, &f.in, &f.environment, &f.connection, &f.address, &f.user,
			&f.port, &f.key, &sshCred, &becomeCred, &f.sudo, &groups); err != nil {
			return nil, fmt.Errorf("read the file's servers: %w", err)
		}
		if sshCred.Valid {
			v := sshCred.Int64
			f.sshCred = &v
		}
		if becomeCred.Valid {
			v := becomeCred.Int64
			f.becomeCred = &v
		}
		if err := json.Unmarshal([]byte(groups), &f.groups); err != nil {
			return nil, fmt.Errorf("server %d: groups: %w", f.id, err)
		}
		if f.groups == nil {
			f.groups = []string{}
		}
		sort.Strings(f.groups)
		out[f.name] = f
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the file's servers: %w", err)
	}
	return out, nil
}

// insertFromFile adds a server for a new host, not_tested, with the event
// server.added.
func insertFromFile(ctx context.Context, tx *sql.Tx, set FileSettings, f fileServer, now time.Time) (int64, error) {
	res, err := tx.ExecContext(ctx, `INSERT INTO servers
		(project_id, environment_id, name, origin, inventory_source_id, in_inventory, connection, address,
		 ssh_user, ssh_port, ssh_key_path, ssh_credential_id, become_credential_id, uses_sudo, status, test_json, created_at)
		VALUES (?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		set.ProjectID, f.environment, f.name, OriginInventory, set.SourceID, f.connection, f.address,
		f.user, f.port, f.key, nullID(f.sshCred), nullID(f.becomeCred), f.sudo, ServerNotTested, notTestedJSON, now.Format(time.RFC3339))
	if isUniqueViolation(err) {
		// The caller leaves out every name taken by a server from
		// elsewhere, in the same transaction, so this is a mistake.
		return 0, fmt.Errorf("add server %s from the file: %w", f.name, ErrNameTaken)
	}
	if err != nil {
		return 0, fmt.Errorf("add server %s from the file: %w", f.name, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("add server %s from the file: %w", f.name, err)
	}
	if err := insertGroups(ctx, tx, id, f.groups); err != nil {
		return 0, err
	}
	return id, audit.Record(ctx, tx, audit.Event{ProjectID: set.ProjectID, Action: "server.added",
		SubjectType: "server", SubjectID: id, SubjectName: f.name, At: now})
}

// updateFromFile writes f over its server, back in the file. A server to
// test again loses its old test, which was of other settings.
func updateFromFile(ctx context.Context, tx *sql.Tx, f fileServer, groups, retest bool) error {
	if _, err := tx.ExecContext(ctx, `UPDATE servers SET in_inventory = 1, left_inventory_at = NULL,
		environment_id = ?, connection = ?, address = ?, ssh_user = ?, ssh_port = ?, ssh_key_path = ?, ssh_credential_id = ?, become_credential_id = ?, uses_sudo = ?
		WHERE id = ?`, f.environment, f.connection, f.address, f.user, f.port, f.key, nullID(f.sshCred), nullID(f.becomeCred), f.sudo, f.id); err != nil {
		return fmt.Errorf("update server %s from the file: %w", f.name, err)
	}
	if retest {
		if _, err := tx.ExecContext(ctx, `UPDATE servers SET status = ?, tested_at = NULL, test_json = ? WHERE id = ?`,
			ServerNotTested, notTestedJSON, f.id); err != nil {
			return fmt.Errorf("update server %s from the file: %w", f.name, err)
		}
	}
	if !groups {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM server_groups WHERE server_id = ?`, f.id); err != nil {
		return fmt.Errorf("update the groups of server %s: %w", f.name, err)
	}
	return insertGroups(ctx, tx, f.id, f.groups)
}

func insertGroups(ctx context.Context, tx *sql.Tx, id int64, groups []string) error {
	for _, g := range groups {
		if _, err := tx.ExecContext(ctx, `INSERT INTO server_groups (server_id, name) VALUES (?, ?)`, id, g); err != nil {
			return fmt.Errorf("insert server groups: %w", err)
		}
	}
	return nil
}

// Removed is a server RemoveFile deleted.
type Removed struct {
	ID   int64
	Name string
}

// RemoveFile deletes every server of the followed file source in tx, for
// a file no longer followed. Past runs keep the servers' names. A
// *BusyError means one of them is in a running run, and nothing is
// deleted. It returns the servers deleted, ordered by id.
func RemoveFile(ctx context.Context, tx *sql.Tx, source int64) ([]Removed, error) {
	var (
		id, runID int64
		name      string
	)
	err := tx.QueryRowContext(ctx, `SELECT s.id, s.name, rs.run_id FROM servers s
		JOIN run_servers rs ON rs.server_id = s.id JOIN runs r ON r.id = rs.run_id
		WHERE s.inventory_source_id = ? AND r.status = 'running' ORDER BY rs.run_id, s.id LIMIT 1`, source).
		Scan(&id, &name, &runID)
	switch {
	case err == nil:
		return nil, &BusyError{ID: id, Name: name, RunID: runID}
	case !errors.Is(err, sql.ErrNoRows):
		return nil, fmt.Errorf("remove the file's servers: %w", err)
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, name FROM servers WHERE inventory_source_id = ? ORDER BY id`, source)
	if err != nil {
		return nil, fmt.Errorf("remove the file's servers: %w", err)
	}
	var out []Removed
	for rows.Next() {
		var r Removed
		if err := rows.Scan(&r.ID, &r.Name); err != nil {
			rows.Close()
			return nil, fmt.Errorf("remove the file's servers: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("remove the file's servers: %w", err)
	}
	rows.Close()
	if _, err := tx.ExecContext(ctx, `DELETE FROM servers WHERE inventory_source_id = ?`, source); err != nil {
		return nil, fmt.Errorf("remove the file's servers: %w", err)
	}
	return out, nil
}

// CheckFileUser checks a followed file's ssh_user: "" keeps the file's own
// users, anything else follows the rule for a server added by hand.
func CheckFileUser(u string) *FieldError {
	if u == "" || userPattern.MatchString(u) {
		return nil
	}
	return fieldError("ssh_user", "ssh_user must be \"\" to log in as the file says, or a user name of letters, digits, dots, hyphens and underscores, at most 64 characters, not starting with a dot or hyphen.")
}

// CheckFileKeyPath checks a followed file's ssh_key_path: "" keeps what the
// repository says, anything else follows the slice-1 rule.
func CheckFileKeyPath(p string) *FieldError {
	if p == "" {
		return nil
	}
	return checkKeyPath(p)
}
