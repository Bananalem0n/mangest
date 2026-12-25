package servers

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"sort"

	"mangest/internal/audit"
)

// Change is the body of PATCH …/servers/{id}. A nil field is left as it
// is.
type Change struct {
	Name               *string
	Address            *string
	SSHUser            *string
	SSHPort            *int
	SSHKeyPath         *string
	Groups             *[]string
	UsesSudo           *bool
	EnvironmentID      *int64
	SSHCredentialID    Optional[int64]
	BecomeCredentialID Optional[int64]
}

// Update makes the changes in ch to a manual server of project and records
// the event server.updated with the fields that changed. Changing
// connection settings or enabling sudo resets status to not_tested. A change
// that changes nothing records no event. Errors: ErrNotFound,
// ErrFromInventory, *FieldError, ErrNameTaken, ErrEnvironmentNotFound.
func (s *Service) Update(ctx context.Context, project, id int64, ch Change) (Server, error) {
	var (
		srv     Server
		keyLost bool
	)
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		before, err := get(ctx, tx, project, id)
		if err != nil {
			return err
		}
		if before.Origin == OriginInventory {
			return ErrFromInventory
		}
		srv = before
		ssh := before.Connection == ConnectionSSH

		if ch.Name != nil {
			if ferr := checkName(*ch.Name); ferr != nil {
				return ferr
			}
			srv.Name = *ch.Name
		}
		if ch.Address != nil {
			if !ssh {
				if *ch.Address != "" {
					return fieldError("address", `address must be "" or left out for a local server, because it is this machine.`)
				}
			} else if ferr := checkAddress(*ch.Address); ferr != nil {
				return ferr
			} else {
				srv.Address = *ch.Address
			}
		}
		if ch.SSHUser != nil {
			if !ssh {
				return fieldError("ssh_user", "ssh_user must be left out for a local server, because mangest does not log in to this machine.")
			}
			if ferr := checkSSHUser(*ch.SSHUser); ferr != nil {
				return ferr
			}
			srv.SSHUser = *ch.SSHUser
		}
		if ch.SSHPort != nil {
			if !ssh {
				return fieldError("ssh_port", "ssh_port must be left out for a local server, because mangest does not log in to this machine.")
			}
			if ferr := checkSSHPort(*ch.SSHPort); ferr != nil {
				return ferr
			}
			srv.SSHPort = *ch.SSHPort
		}
		if ch.SSHKeyPath != nil {
			if !ssh {
				return fieldError("ssh_key_path", "ssh_key_path must be left out for a local server, because mangest does not log in to this machine.")
			}
			if *ch.SSHKeyPath != "" {
				if ferr := checkKeyPath(*ch.SSHKeyPath); ferr != nil {
					return ferr
				}
			}
			srv.SSHKeyPath = *ch.SSHKeyPath
		}
		if ch.SSHCredentialID.Sent {
			if ch.SSHCredentialID.Null || ch.SSHCredentialID.Value == 0 {
				srv.SSHCredentialID = nil
			} else if !ssh {
				return fieldError("ssh_credential_id", "ssh_credential_id must be left out for a local server, because mangest does not log in to this machine.")
			} else if ch.SSHCredentialID.Value < 1 {
				return fieldError("ssh_credential_id", "ssh_credential_id must be a positive credential id.")
			} else {
				if err := s.validateCredentialRefs(ctx, project, &ch.SSHCredentialID.Value, nil); err != nil {
					return err
				}
				v := ch.SSHCredentialID.Value
				srv.SSHCredentialID = &v
			}
		}
		if ssh && srv.SSHKeyPath == "" && srv.SSHCredentialID == nil {
			return fieldError("ssh_key_path", "ssh_key_path or ssh_credential_id is required for an ssh server.")
		}
		if ch.BecomeCredentialID.Sent {
			if ch.BecomeCredentialID.Null || ch.BecomeCredentialID.Value == 0 {
				srv.BecomeCredentialID = nil
			} else if ch.BecomeCredentialID.Value < 1 {
				return fieldError("become_credential_id", "become_credential_id must be a positive credential id.")
			} else {
				if err := s.validateCredentialRefs(ctx, project, nil, &ch.BecomeCredentialID.Value); err != nil {
					return err
				}
				v := ch.BecomeCredentialID.Value
				srv.BecomeCredentialID = &v
			}
		}
		if ch.Groups != nil {
			groups, ferr := checkGroups(*ch.Groups)
			if ferr != nil {
				return ferr
			}
			sort.Strings(groups)
			srv.Groups = groups
		}
		if ch.UsesSudo != nil {
			srv.UsesSudo = *ch.UsesSudo
		}
		if ch.EnvironmentID != nil {
			if *ch.EnvironmentID < 1 {
				return fieldError("environment_id", "environment_id must be the id of one of the project's environments.")
			}
			if srv.Environment, err = environment(ctx, tx, project, *ch.EnvironmentID); err != nil {
				return err
			}
		}

		changes := audit.Changes{}
		changes.Note("name", before.Name, srv.Name)
		changes.Note("address", before.Address, srv.Address)
		changes.Note("ssh_user", before.SSHUser, srv.SSHUser)
		changes.Note("ssh_port", before.SSHPort, srv.SSHPort)
		changes.Note("ssh_key_path", before.SSHKeyPath, srv.SSHKeyPath)
		groupsChanged := !slices.Equal(before.Groups, srv.Groups)
		if groupsChanged {
			changes["groups"] = [2]any{before.Groups, srv.Groups}
		}
		changes.Note("uses_sudo", before.UsesSudo, srv.UsesSudo)
		changes.Note("environment_id", before.Environment.ID, srv.Environment.ID)
		if !equalInt64Ptr(before.SSHCredentialID, srv.SSHCredentialID) {
			changes["ssh_credential_id"] = [2]any{int64OrNil(before.SSHCredentialID), int64OrNil(srv.SSHCredentialID)}
		}
		if !equalInt64Ptr(before.BecomeCredentialID, srv.BecomeCredentialID) {
			changes["become_credential_id"] = [2]any{int64OrNil(before.BecomeCredentialID), int64OrNil(srv.BecomeCredentialID)}
		}
		if len(changes) == 0 {
			return nil
		}

		resetStatus := srv.Address != before.Address ||
			srv.SSHUser != before.SSHUser ||
			srv.SSHPort != before.SSHPort ||
			srv.SSHKeyPath != before.SSHKeyPath ||
			!equalInt64Ptr(before.SSHCredentialID, srv.SSHCredentialID) ||
			!equalInt64Ptr(before.BecomeCredentialID, srv.BecomeCredentialID) ||
			(!before.UsesSudo && srv.UsesSudo)

		if resetStatus {
			_, err = tx.ExecContext(ctx, `UPDATE servers
				SET name = ?, address = ?, ssh_user = ?, ssh_port = ?, ssh_key_path = ?, uses_sudo = ?, environment_id = ?,
				    ssh_credential_id = ?, become_credential_id = ?,
				    status = ?, tested_at = NULL, test_json = '{}'
				WHERE project_id = ? AND id = ?`,
				srv.Name, srv.Address, srv.SSHUser, srv.SSHPort, srv.SSHKeyPath, srv.UsesSudo, srv.Environment.ID,
				nullID(srv.SSHCredentialID), nullID(srv.BecomeCredentialID),
				ServerNotTested, project, id)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE servers
				SET name = ?, address = ?, ssh_user = ?, ssh_port = ?, ssh_key_path = ?, uses_sudo = ?, environment_id = ?,
				    ssh_credential_id = ?, become_credential_id = ?
				WHERE project_id = ? AND id = ?`,
				srv.Name, srv.Address, srv.SSHUser, srv.SSHPort, srv.SSHKeyPath, srv.UsesSudo, srv.Environment.ID,
				nullID(srv.SSHCredentialID), nullID(srv.BecomeCredentialID),
				project, id)
		}
		if isUniqueViolation(err) {
			return ErrNameTaken
		}
		if err != nil {
			return fmt.Errorf("update server: %w", err)
		}
		if groupsChanged {
			if _, err := tx.ExecContext(ctx, `DELETE FROM server_groups WHERE server_id = ?`, id); err != nil {
				return fmt.Errorf("clear server groups: %w", err)
			}
			for _, g := range srv.Groups {
				if _, err := tx.ExecContext(ctx, `INSERT INTO server_groups (server_id, name) VALUES (?, ?)`, id, g); err != nil {
					return fmt.Errorf("insert server groups: %w", err)
				}
			}
		}
		if resetStatus {
			srv.Status = ServerNotTested
			srv.StatusReason = ""
			srv.Test = Test{Checks: []Check{}}
		}
		if err := audit.Record(ctx, tx, audit.Event{ProjectID: project, Action: "server.updated",
			SubjectType: "server", SubjectID: id, SubjectName: srv.Name, Changes: changes, At: s.now()}); err != nil {
			return err
		}
		keyLost, err = loseHostKey(ctx, tx, project, id, srv.Name,
			keyPlace{before.Connection, before.Address, before.SSHPort}, keyPlace{srv.Connection, srv.Address, srv.SSHPort}, s.now())
		if keyLost {
			srv.HostKeyTrusted, srv.HostKeyFingerprint, srv.HostKeyType, srv.HostKeyState = false, "", "", HostKeyNone
			srv.keyAddress, srv.keyPort, srv.keyKept = "", 0, false
			srv.HostKeyConfirmedAt, srv.HostKeyConfirmedBy = nil, ""
			srv.HostKeyChangedFingerprint, srv.HostKeyChangedType, srv.HostKeyChangedAt = "", "", nil
			srv.Facts = nil
		}
		return err
	})
	if err != nil {
		return Server{}, err
	}
	if keyLost {
		if err := s.DropHostKeys(ctx, project, id); err != nil {
			s.log.Warn("a host key file that no longer counts could not be deleted", "server", id, "error", err)
		}
	}
	return srv, nil
}
