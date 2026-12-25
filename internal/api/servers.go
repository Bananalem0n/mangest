package api

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"mangest/internal/access"
	"mangest/internal/ansible"
	"mangest/internal/credentials"
	"mangest/internal/servers"
	"mangest/internal/tags"
)

func (s *Server) routeServers() {
	s.handleBoth("POST", "/servers", access.Admin, s.createServer)
	s.handleBoth("GET", "/servers", access.Viewer, s.listServers)
	s.handleBoth("GET", "/servers/{id}", access.Viewer, s.getServer)
	s.handleBoth("PATCH", "/servers/{id}", access.Admin, s.updateServer)
	s.handleBoth("POST", "/servers/{id}/test", access.Operator, s.testServer)
	s.handleBoth("POST", "/servers/{id}/host-key-probe", access.Admin, s.probeHostKey)
	s.handleBoth("POST", "/servers/{id}/trust-host-key", access.Admin, s.trustHostKey)
	s.handleBoth("DELETE", "/servers/{id}", access.Admin, s.deleteServer)
}

var errServerNotFound = &apiError{
	status:  http.StatusNotFound,
	code:    "server_not_found",
	message: "There is no server with that id in this project. List the servers to find the one you want.",
}

// errNoServers stands for a Config without a servers service, which only a
// test of other calls builds.
var errNoServers = errors.New("api: no servers service configured")

func (s *Server) createServer(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.servers == nil {
		return errNoServers
	}
	var in servers.Input
	if err := decodeJSON(w, r, &in); err != nil {
		return err
	}
	srv, err := s.servers.Create(r.Context(), sc.project, in)
	if err != nil {
		name := in.Name.Value
		return serverError(err, name)
	}
	writeJSON(w, http.StatusCreated, srv)
	return nil
}

type serverList struct {
	Servers []servers.Server `json:"servers"`
}

func (s *Server) listServers(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.servers == nil {
		return errNoServers
	}
	f, err := serverFilter(r)
	if err != nil {
		return err
	}
	tagged, narrow, err := s.tagFilter(r.Context(), r, sc, tags.KindServer)
	if err != nil {
		return err
	}
	list, err := s.servers.List(r.Context(), sc.project, f)
	if err != nil {
		return err
	}
	if narrow {
		list = keepServers(list, tagged)
	}
	writeJSON(w, http.StatusOK, serverList{Servers: list})
	return nil
}

// serverFilter reads the query of GET …/servers. An environment_id that is
// not one of the project's matches no server, as a server_id does for runs.
func serverFilter(r *http.Request) (servers.Filter, error) {
	q := r.URL.Query()
	var f servers.Filter
	if q.Has("status") {
		f.Status = q.Get("status")
		if !slices.Contains(servers.Statuses, f.Status) {
			return f, validationError("status", "status must be one of "+strings.Join(servers.Statuses, ", ")+".")
		}
	}
	if q.Has("environment_id") {
		id, err := strconv.ParseInt(q.Get("environment_id"), 10, 64)
		if err != nil || id < 1 {
			return f, validationError("environment_id", "environment_id must be an id, a whole number above 0.")
		}
		f.EnvironmentID = id
	}
	if q.Has("group") {
		// No group has an empty name, so an empty one is a mistake, not a
		// filter that matches nothing.
		if f.Group = q.Get("group"); f.Group == "" {
			return f, validationError("group", "group must be the name of a group. Leave it out to list servers in any group.")
		}
	}
	if q.Has("origin") {
		f.Origin = q.Get("origin")
		if f.Origin != servers.OriginManual && f.Origin != servers.OriginInventory {
			return f, validationError("origin", "origin must be manual or inventory.")
		}
	}
	if q.Has("in_inventory") {
		var in bool
		switch q.Get("in_inventory") {
		case "true":
			in = true
		case "false":
		default:
			return f, validationError("in_inventory", "in_inventory must be true or false.")
		}
		f.InInventory = &in
	}
	return f, nil
}

func (s *Server) getServer(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.servers == nil {
		return errNoServers
	}
	id, err := pathID(r, errServerNotFound)
	if err != nil {
		return err
	}
	srv, err := s.servers.Get(r.Context(), sc.project, id)
	if err != nil {
		return serverError(err, "")
	}
	writeJSON(w, http.StatusOK, srv)
	return nil
}

// updateServer takes optional editable fields for a manual server. An empty
// object changes nothing and answers the server as it is.
func (s *Server) updateServer(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.servers == nil {
		return errNoServers
	}
	id, err := pathID(r, errServerNotFound)
	if err != nil {
		return err
	}
	fields, err := decodeObject(w, r, "name", "address", "ssh_user", "ssh_port", "ssh_key_path", "ssh_credential_id", "become_credential_id", "groups", "uses_sudo", "environment_id")
	if err != nil {
		return err
	}
	var ch servers.Change
	if err := takeOptional(fields, "name", &ch.Name); err != nil {
		return err
	}
	if err := takeOptional(fields, "address", &ch.Address); err != nil {
		return err
	}
	if err := takeOptional(fields, "ssh_user", &ch.SSHUser); err != nil {
		return err
	}
	if err := takeOptional(fields, "ssh_port", &ch.SSHPort); err != nil {
		return err
	}
	if err := takeOptional(fields, "ssh_key_path", &ch.SSHKeyPath); err != nil {
		return err
	}
	if _, err := fields.take("ssh_credential_id", &ch.SSHCredentialID); err != nil {
		return err
	}
	if _, err := fields.take("become_credential_id", &ch.BecomeCredentialID); err != nil {
		return err
	}
	if err := takeOptional(fields, "groups", &ch.Groups); err != nil {
		return err
	}
	if err := takeOptional(fields, "uses_sudo", &ch.UsesSudo); err != nil {
		return err
	}
	if err := takeOptional(fields, "environment_id", &ch.EnvironmentID); err != nil {
		return err
	}
	done, err := s.watchApproval(r.Context(), sc.project)
	if err != nil {
		return err
	}
	srv, err := s.servers.Update(r.Context(), sc.project, id, ch)
	if err != nil {
		name := ""
		if ch.Name != nil {
			name = *ch.Name
		}
		return serverError(err, name)
	}
	done()
	writeJSON(w, http.StatusOK, srv)
	return nil
}

// testServer takes no body, or {}.
func (s *Server) testServer(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.servers == nil {
		return errNoServers
	}
	id, err := pathID(r, errServerNotFound)
	if err != nil {
		return err
	}
	if err := noBody(w, r); err != nil {
		return err
	}
	if err := s.projectStopped(r.Context(), sc.project); err != nil {
		return err
	}
	if err := s.checkProtectedAccess(r.Context(), sc, []int64{id}); err != nil {
		return err
	}
	srv, err := s.servers.Retest(r.Context(), sc.project, id)
	if err != nil {
		return serverError(err, "")
	}
	writeJSON(w, http.StatusOK, srv)
	return nil
}

// probeHostKey takes no body, or {}, and writes no file; it records a
// changed key when it sees one (docs/api-slice-7.md, "A changed key").
func (s *Server) probeHostKey(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.servers == nil {
		return errNoServers
	}
	id, err := pathID(r, errServerNotFound)
	if err != nil {
		return err
	}
	if err := noBody(w, r); err != nil {
		return err
	}
	res, err := s.servers.ProbeHostKey(r.Context(), sc.project, id)
	if err != nil {
		return serverError(err, "")
	}
	writeJSON(w, http.StatusOK, res)
	return nil
}

var errFingerprintRequired = validationError("fingerprint", "fingerprint is required. Give the SHA256 fingerprint of the server's host key, as ssh-keygen -lf prints it on the server.")

// trustHostKey needs {"fingerprint"}; expected_fingerprint is the old name
// of the same field (docs/api-slice-7.md, "Host keys").
func (s *Server) trustHostKey(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.servers == nil {
		return errNoServers
	}
	id, err := pathID(r, errServerNotFound)
	if err != nil {
		return err
	}
	// A server that does not exist is not_found, whatever the body.
	if _, err := s.servers.Get(r.Context(), sc.project, id); err != nil {
		return serverError(err, "")
	}
	body, err := readBody(w, r)
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return errFingerprintRequired
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	fields, err := decodeObject(w, r, "fingerprint", "expected_fingerprint")
	if err != nil {
		return err
	}
	var fp, old string
	hasNew, err := fields.take("fingerprint", &fp)
	if err != nil {
		return err
	}
	hasOld, err := fields.take("expected_fingerprint", &old)
	if err != nil {
		return err
	}
	switch {
	case hasNew && hasOld:
		return validationError("fingerprint", "Send fingerprint alone: expected_fingerprint is its old name.")
	case hasOld:
		fp = old
	case !hasNew:
		return errFingerprintRequired
	}
	res, err := s.servers.TrustHostKey(r.Context(), sc.project, id, fp)
	if err != nil {
		return serverError(err, "")
	}
	writeJSON(w, http.StatusOK, res)
	return nil
}

func (s *Server) deleteServer(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.servers == nil {
		return errNoServers
	}
	id, err := pathID(r, errServerNotFound)
	if err != nil {
		return err
	}
	done, err := s.watchApproval(r.Context(), sc.project)
	if err != nil {
		return err
	}
	if err := s.servers.Delete(r.Context(), sc.project, id); err != nil {
		return serverError(err, "")
	}
	done()
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// pathID reads {id}. Ids are positive integers written in plain digits; any
// other text names no record, and notFound is returned.
func pathID(r *http.Request, notFound *apiError) (int64, error) {
	return parseID(r.PathValue("id"), notFound)
}

// parseID reads an id as pathID does.
func parseID(raw string, notFound *apiError) (int64, error) {
	if raw == "" || len(raw) > 18 {
		return 0, notFound
	}
	for _, c := range raw {
		if c < '0' || c > '9' {
			return 0, notFound
		}
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id < 1 {
		return 0, notFound
	}
	return id, nil
}

// serverError turns the servers package's errors into the contract's.
// Anything else passes through to be answered as internal_error.
func serverError(err error, name string) error {
	var (
		fe   *servers.FieldError
		busy *servers.BusyError
	)
	switch {
	case errors.Is(err, servers.ErrProjectStopped):
		return &apiError{status: http.StatusConflict, code: "project_stopped", message: "This project's emergency stop is on, so nothing was started. Ask an admin of the project to release it once it is safe."}
	case errors.As(err, &fe):
		return validationError(fe.Field, fe.Message)
	case errors.As(err, &busy):
		return &apiError{
			status:  http.StatusConflict,
			code:    "server_busy",
			message: fmt.Sprintf("%s is in run %d, so it cannot be deleted now. Wait for the run to finish or cancel it, then delete the server.", busy.Name, busy.RunID),
			details: map[string]any{"servers": []map[string]any{{"id": busy.ID, "name": busy.Name, "run_id": busy.RunID}}},
		}
	case errors.Is(err, servers.ErrNameTaken):
		return &apiError{
			status:  http.StatusConflict,
			code:    "name_taken",
			message: fmt.Sprintf("A server named %s already exists. Choose another name, or delete the other server first.", name),
		}
	case errors.Is(err, servers.ErrNotFound):
		return errServerNotFound
	case errors.Is(err, servers.ErrEnvironmentNotFound):
		return errEnvironmentNotFound
	case errors.Is(err, servers.ErrFromInventory):
		return &apiError{
			status:  http.StatusConflict,
			code:    "server_from_inventory",
			message: "This server comes from a followed inventory file, which decides its settings. Change it in the file, or in the followed file's settings.",
		}
	case errors.Is(err, servers.ErrNoEnvironment):
		return validationError("environment_id", "This project has no environment to put the server in. Add an environment to the project, then add the server.")
	case errors.Is(err, ansible.ErrNotInstalled):
		return &apiError{
			status:  http.StatusServiceUnavailable,
			code:    "tool_missing",
			message: "Ansible is not installed, or not on mangest's PATH, so mangest cannot test the server. Install Ansible, then try again.",
			details: map[string]any{"tool": "ansible"},
		}
	case errors.Is(err, servers.ErrKeyscanMissing):
		return &apiError{
			status:  http.StatusServiceUnavailable,
			code:    "tool_missing",
			message: "ssh-keyscan is not installed, or not on mangest's PATH, so mangest cannot scan the server's host key. Install OpenSSH client tools, then try again.",
			details: map[string]any{"tool": "ssh-keyscan"},
		}
	case errors.Is(err, credentials.ErrNotFound):
		return validationError("credential_id", "There is no credential with that id in this project.")
	default:
		var (
			mismatch  *credentials.KindMismatchError
			hkm       *servers.HostKeyMismatchError
			untrusted *servers.UntrustedError
		)
		if errors.As(err, &mismatch) {
			return credentialError(err)
		}
		if errors.As(err, &hkm) {
			return hostKeyMismatchError(hkm)
		}
		if errors.As(err, &untrusted) {
			return untrustedError(untrusted, untrustedTestMessage(untrusted))
		}
	}
	return err
}

func hostKeyMismatchError(e *servers.HostKeyMismatchError) *apiError {
	msg := "The server did not send a key with that fingerprint, so nothing was confirmed. Check the fingerprint and the server's address, then ask whoever runs the server."
	if len(e.Actual) == 0 {
		msg = "The server's address or port changed while mangest was reading its key, so nothing was confirmed. Confirm the key again."
	}
	return &apiError{
		status:  http.StatusConflict,
		code:    "host_key_mismatch",
		message: msg,
		details: map[string]any{"expected": e.Expected, "actual": e.Actual},
	}
}

// untrustedError answers a run or a test of servers whose host key is not
// confirmed (docs/api-slice-7.md, "Refused before anything starts"), or
// changed (host_key_changed, "A changed key").
func untrustedError(e *servers.UntrustedError, message string) *apiError {
	code := "host_key_untrusted"
	if e.Changed {
		code = "host_key_changed"
	}
	return &apiError{
		status:  http.StatusConflict,
		code:    code,
		message: message,
		details: map[string]any{"servers": e.Servers},
	}
}

func untrustedTestMessage(e *servers.UntrustedError) string {
	name := firstName(e)
	if e.Changed {
		return fmt.Sprintf("The host key of %s changed, so mangest did not test it. Look at the new key on the Servers page.", name)
	}
	return fmt.Sprintf("The host key of %s is not confirmed, so mangest did not test it. Confirm the key on the Servers page, then test the server again.", name)
}

func firstName(e *servers.UntrustedError) string {
	if len(e.Servers) > 0 {
		return e.Servers[0].Name
	}
	return ""
}
