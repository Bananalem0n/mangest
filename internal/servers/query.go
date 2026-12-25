package servers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// querier is a database or a transaction.
type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// environment returns the environment id of project, or the project's
// first by position when id is 0. Errors: ErrEnvironmentNotFound,
// ErrNoEnvironment.
func environment(ctx context.Context, q querier, project, id int64) (Environment, error) {
	var (
		env Environment
		err error
	)
	if id == 0 {
		err = q.QueryRowContext(ctx, `SELECT id, name, protected FROM environments WHERE project_id = ?
			ORDER BY position, id LIMIT 1`, project).Scan(&env.ID, &env.Name, &env.Protected)
		if errors.Is(err, sql.ErrNoRows) {
			return Environment{}, ErrNoEnvironment
		}
	} else {
		err = q.QueryRowContext(ctx, `SELECT id, name, protected FROM environments WHERE project_id = ? AND id = ?`,
			project, id).Scan(&env.ID, &env.Name, &env.Protected)
		if errors.Is(err, sql.ErrNoRows) {
			return Environment{}, ErrEnvironmentNotFound
		}
	}
	if err != nil {
		return Environment{}, fmt.Errorf("find environment: %w", err)
	}
	return env, nil
}

// Filter narrows List. A zero field matches every server.
type Filter struct {
	// Status is one of Statuses.
	Status        string
	EnvironmentID int64
	// Group matches a server that is in the group.
	Group string
	// Origin is OriginManual or OriginInventory.
	Origin      string
	InInventory *bool
}

// List returns the servers of project that match every field of f,
// ordered by id.
func (s *Service) List(ctx context.Context, project int64, f Filter) ([]Server, error) {
	where := []string{"s.project_id = ?"}
	args := []any{project}
	if f.Status != "" {
		where, args = append(where, "s.status = ?"), append(args, f.Status)
	}
	if f.EnvironmentID != 0 {
		where, args = append(where, "s.environment_id = ?"), append(args, f.EnvironmentID)
	}
	if f.Group != "" {
		where = append(where, "EXISTS (SELECT 1 FROM server_groups g WHERE g.server_id = s.id AND g.name = ?)")
		args = append(args, f.Group)
	}
	if f.Origin != "" {
		where, args = append(where, "s.origin = ?"), append(args, f.Origin)
	}
	if f.InInventory != nil {
		where, args = append(where, "s.in_inventory = ?"), append(args, *f.InInventory)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+columns+` FROM `+tables+`
		WHERE `+strings.Join(where, " AND ")+` ORDER BY s.id`, args...)
	if err != nil {
		return nil, fmt.Errorf("list servers: %w", err)
	}
	defer rows.Close()
	out := []Server{}
	for rows.Next() {
		srv, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, srv)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list servers: %w", err)
	}
	return out, nil
}

// Get returns one server of project, or ErrNotFound.
func (s *Service) Get(ctx context.Context, project, id int64) (Server, error) {
	return get(ctx, s.db, project, id)
}

func get(ctx context.Context, q querier, project, id int64) (Server, error) {
	srv, err := scan(q.QueryRowContext(ctx, `SELECT `+columns+` FROM `+tables+` WHERE s.project_id = ? AND s.id = ?`,
		project, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Server{}, ErrNotFound
	}
	return srv, err
}

// tables joins a server, "s", to its environment, "e".
const tables = `servers s JOIN environments e ON e.project_id = s.project_id AND e.id = s.environment_id`

// columns reads a server from tables. groups is a JSON list built from
// server_groups.
const columns = `s.id, s.project_id, s.name, s.connection, s.address, s.ssh_user, s.ssh_port, s.ssh_key_path,
	(SELECT json_group_array(g.name) FROM server_groups g WHERE g.server_id = s.id),
	s.uses_sudo, s.created_at, s.test_json,
	e.id, e.name, e.protected, s.origin, s.inventory_source_id, s.in_inventory, s.left_inventory_at, s.status,
	s.ssh_credential_id, s.become_credential_id, s.host_key_trusted, s.host_key_fingerprint,
	s.host_key_type, s.host_key_address, s.host_key_port, s.facts_json,
	s.host_key_confirmed_at, COALESCE((SELECT u.display_name FROM users u WHERE u.id = s.host_key_confirmed_by), ''),
	s.host_key_changed_type, s.host_key_changed_fingerprint, s.host_key_changed_at, s.host_key_kept_at IS NOT NULL`

type scanner interface{ Scan(dest ...any) error }

func scan(row scanner) (Server, error) {
	var (
		srv                       Server
		groups, created, testJSON string
		source, sshCred, becCred  sql.NullInt64
		left, facts               sql.NullString
		trusted                   bool
		confirmedAt, changedAt    sql.NullString
	)
	err := row.Scan(&srv.ID, &srv.ProjectID, &srv.Name, &srv.Connection, &srv.Address, &srv.SSHUser, &srv.SSHPort,
		&srv.SSHKeyPath, &groups, &srv.UsesSudo, &created, &testJSON,
		&srv.Environment.ID, &srv.Environment.Name, &srv.Environment.Protected,
		&srv.Origin, &source, &srv.InInventory, &left, &srv.Status,
		&sshCred, &becCred, &trusted, &srv.HostKeyFingerprint,
		&srv.HostKeyType, &srv.keyAddress, &srv.keyPort, &facts,
		&confirmedAt, &srv.HostKeyConfirmedBy, &srv.HostKeyChangedType, &srv.HostKeyChangedFingerprint, &changedAt, &srv.keyKept)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Server{}, err
		}
		return Server{}, fmt.Errorf("read server: %w", err)
	}
	if sshCred.Valid {
		v := sshCred.Int64
		srv.SSHCredentialID = &v
	}
	if becCred.Valid {
		v := becCred.Int64
		srv.BecomeCredentialID = &v
	}
	srv.HostKeyState = keyState(srv, trusted)
	srv.HostKeyTrusted = srv.HostKeyState == HostKeyConfirmed
	if srv.HostKeyState == HostKeyNone {
		srv.HostKeyFingerprint, srv.HostKeyType = "", ""
	}
	if err := readKeyTimes(&srv, confirmedAt, changedAt); err != nil {
		return Server{}, err
	}
	if err := json.Unmarshal([]byte(groups), &srv.Groups); err != nil {
		return Server{}, fmt.Errorf("server %d: groups: %w", srv.ID, err)
	}
	if srv.Groups == nil {
		srv.Groups = []string{}
	}
	sort.Strings(srv.Groups)
	if srv.CreatedAt, err = time.Parse(time.RFC3339, created); err != nil {
		return Server{}, fmt.Errorf("server %d: created_at: %w", srv.ID, err)
	}
	if err := json.Unmarshal([]byte(testJSON), &srv.Test); err != nil {
		return Server{}, fmt.Errorf("server %d: test: %w", srv.ID, err)
	}
	if srv.Test.Checks == nil {
		srv.Test.Checks = []Check{}
	}
	if facts.Valid {
		srv.Facts = &Facts{}
		if err := json.Unmarshal([]byte(facts.String), srv.Facts); err != nil {
			return Server{}, fmt.Errorf("server %d: facts: %w", srv.ID, err)
		}
	}
	if source.Valid {
		srv.InventorySourceID = &source.Int64
	}
	if left.Valid {
		t, err := time.Parse(time.RFC3339, left.String)
		if err != nil {
			return Server{}, fmt.Errorf("server %d: left_inventory_at: %w", srv.ID, err)
		}
		t = t.UTC()
		srv.LeftInventoryAt = &t
	}
	// The status column is kept beside the test, and lists filter on it.
	// The reason is read from the same test, and a server whose test has
	// not finished has none.
	if srv.Status != ServerNotTested {
		srv.StatusReason = reasonOf(srv.Test)
	}
	return srv, nil
}
