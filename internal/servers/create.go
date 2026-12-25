package servers

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"time"

	"mangest/internal/audit"
)

// Create validates in, tests the server and records it in project with
// the test's result, failed or not, and the event server.added. The test
// runs before the record is written, so a test cut short by ctx creates
// nothing. An ssh server is recorded not_tested without connecting: no
// host key can be confirmed before the server exists (ruling D13).
// Errors: *FieldError,
// ErrNameTaken, ErrEnvironmentNotFound, ErrNoEnvironment,
// ansible.ErrNotInstalled, or the context's cause.
func (s *Service) Create(ctx context.Context, project int64, in Input) (Server, error) {
	srv, ferr := in.Validate()
	if ferr != nil {
		return Server{}, ferr
	}
	// Refuse a taken name or a wrong environment before spending up to 30
	// seconds on a test. The insert checks both again, for a change made
	// meanwhile.
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM servers WHERE project_id = ? AND name = ?`,
		project, srv.Name).Scan(&n); err != nil {
		return Server{}, fmt.Errorf("look up server name: %w", err)
	}
	if n > 0 {
		return Server{}, ErrNameTaken
	}
	if _, err := environment(ctx, s.db, project, srv.Environment.ID); err != nil {
		return Server{}, err
	}
	if err := s.validateCredentialRefs(ctx, project, srv.SSHCredentialID, srv.BecomeCredentialID); err != nil {
		return Server{}, err
	}
	srv.ProjectID = project
	srv.CreatedAt = s.now().UTC().Truncate(time.Second)
	// A server's groups are a set, one row each in server_groups, so they
	// are answered sorted, here as on every later read.
	sort.Strings(srv.Groups)

	test := Test{Checks: []Check{}}
	if srv.Connection != ConnectionSSH {
		var err error
		if test, err = s.runTester(ctx, srv, nil); err != nil {
			return Server{}, err
		}
	}
	srv.Test = test
	srv.HostKeyState = HostKeyNone
	srv.Origin = OriginManual
	srv.InInventory = true
	srv.Status, srv.StatusReason = statusOf(test), reasonOf(test)
	var err error
	if srv.ID, srv.Environment, err = s.insert(ctx, srv); err != nil {
		return Server{}, err
	}
	return s.afterTest(ctx, srv), nil
}

// insert records srv, its groups and the event server.added in one
// transaction, and returns its id and environment: the one srv names, or
// the project's first by position when it names none.
func (s *Service) insert(ctx context.Context, srv Server) (id int64, env Environment, err error) {
	testJSON, err := encodeTest(srv.Test)
	if err != nil {
		return 0, Environment{}, err
	}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		e, err := environment(ctx, tx, srv.ProjectID, srv.Environment.ID)
		if err != nil {
			return err
		}
		env = e
		res, err := tx.ExecContext(ctx, `INSERT INTO servers
			(project_id, environment_id, name, connection, address, ssh_user, ssh_port, ssh_key_path, uses_sudo,
			 status, tested_at, test_json, created_at, ssh_credential_id, become_credential_id)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			srv.ProjectID, env.ID, srv.Name, srv.Connection, srv.Address, srv.SSHUser,
			srv.SSHPort, srv.SSHKeyPath, srv.UsesSudo, statusOf(srv.Test), testedAt(srv.Test), testJSON,
			srv.CreatedAt.Format(time.RFC3339), nullID(srv.SSHCredentialID), nullID(srv.BecomeCredentialID))
		if isUniqueViolation(err) {
			return ErrNameTaken
		}
		if err != nil {
			return fmt.Errorf("insert server: %w", err)
		}
		if id, err = res.LastInsertId(); err != nil {
			return fmt.Errorf("insert server: %w", err)
		}
		for _, g := range srv.Groups {
			if _, err := tx.ExecContext(ctx, `INSERT INTO server_groups (server_id, name) VALUES (?, ?)`, id, g); err != nil {
				return fmt.Errorf("insert server groups: %w", err)
			}
		}
		return audit.Record(ctx, tx, audit.Event{ProjectID: srv.ProjectID, Action: "server.added",
			SubjectType: "server", SubjectID: id, SubjectName: srv.Name, At: srv.CreatedAt})
	})
	if err != nil {
		return 0, Environment{}, err
	}
	return id, env, nil
}
