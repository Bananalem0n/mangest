package api

import (
	"errors"
	"fmt"
	"net/http"

	"mangest/internal/access"
	"mangest/internal/ansible"
	"mangest/internal/credentials"
	"mangest/internal/inventory"
	"mangest/internal/repos"
	"mangest/internal/servers"
	"mangest/internal/tasks"
)

// errNoInventory stands for a Config without an inventory service, which
// only a test of other calls builds.
var errNoInventory = errors.New("api: no inventory service configured")

var errSourceNotFound = &apiError{
	status:  http.StatusNotFound,
	code:    "inventory_source_not_found",
	message: "This project follows no inventory file with that id. List the followed files to find the one you want.",
}

func (s *Server) routeInventory() {
	s.handleProject("POST", "/inventory-sources", access.Admin, s.followFile)
	s.handleProject("GET", "/inventory-sources", access.Viewer, s.listFollowed)
	s.handleProject("GET", "/inventory-sources/{id}", access.Viewer, s.getFollowed)
	s.handleProject("PATCH", "/inventory-sources/{id}", access.Admin, s.changeFollowed)
	s.handleProject("POST", "/inventory-sources/{id}/read", access.Operator, s.readFollowed)
	s.handleProject("DELETE", "/inventory-sources/{id}", access.Admin, s.unfollowFile)
}

// previewInventory answers what following one of the repository's
// inventory files would give. It reads the checkout as it is, never
// syncs, and changes nothing.
func (s *Server) previewInventory(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.inventory == nil {
		return errNoInventory
	}
	repo, err := s.projectRepo(r, sc)
	if err != nil {
		return err
	}
	path := r.URL.Query().Get("path")
	if path == "" {
		return validationError("path", "path is required. Give one of the inventory files the repository's scan lists, such as inventories/lab.ini.")
	}
	p, err := s.inventory.Preview(r.Context(), sc.project, repo.ID, path)
	if err != nil {
		return inventoryError(err)
	}
	writeJSON(w, http.StatusOK, p)
	return nil
}

func (s *Server) followFile(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.inventory == nil {
		return errNoInventory
	}
	fields, err := decodeObject(w, r, "repository_id", "path", "environment_id", "ssh_user", "ssh_key_path", "ssh_credential_id", "become_credential_id", "uses_sudo")
	if err != nil {
		return err
	}
	var in inventory.FollowInput
	for _, req := range []struct {
		name string
		dst  any
		hint string
	}{
		{"repository_id", &in.RepositoryID, "Give the id of one of the project's repositories."},
		{"path", &in.Path, "Give one of the inventory files the repository's scan lists, such as inventories/lab.ini."},
		{"environment_id", &in.EnvironmentID, "Give the id of the environment the file's servers belong to."},
	} {
		sent, err := fields.take(req.name, req.dst)
		if err != nil {
			return err
		}
		if !sent {
			return validationError(req.name, fmt.Sprintf("%s is required. %s", req.name, req.hint))
		}
	}
	if in.Path == "" {
		return validationError("path", "path is required. Give one of the inventory files the repository's scan lists, such as inventories/lab.ini.")
	}
	for name, dst := range map[string]any{"ssh_user": &in.SSHUser, "ssh_key_path": &in.SSHKeyPath, "ssh_credential_id": &in.SSHCredentialID, "become_credential_id": &in.BecomeCredentialID, "uses_sudo": &in.UsesSudo} {
		if _, err := fields.take(name, dst); err != nil {
			return err
		}
	}
	if in.SSHCredentialID != nil && *in.SSHCredentialID == 0 {
		in.SSHCredentialID = nil
	}
	if in.BecomeCredentialID != nil && *in.BecomeCredentialID == 0 {
		in.BecomeCredentialID = nil
	}
	f, err := s.inventory.Follow(r.Context(), sc.project, in)
	if err != nil {
		return inventoryError(err)
	}
	writeJSON(w, http.StatusCreated, f)
	return nil
}

type followedList struct {
	InventorySources []inventory.FollowedFile `json:"inventory_sources"`
}

func (s *Server) listFollowed(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.inventory == nil {
		return errNoInventory
	}
	list, err := s.inventory.List(r.Context(), sc.project)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, followedList{InventorySources: list})
	return nil
}

func (s *Server) getFollowed(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.inventory == nil {
		return errNoInventory
	}
	id, err := pathID(r, errSourceNotFound)
	if err != nil {
		return err
	}
	f, err := s.inventory.Get(r.Context(), sc.project, id)
	if err != nil {
		return inventoryError(err)
	}
	writeJSON(w, http.StatusOK, f)
	return nil
}

func (s *Server) changeFollowed(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.inventory == nil {
		return errNoInventory
	}
	id, err := pathID(r, errSourceNotFound)
	if err != nil {
		return err
	}
	fields, err := decodeObject(w, r, "environment_id", "ssh_user", "ssh_key_path", "ssh_credential_id", "become_credential_id", "uses_sudo")
	if err != nil {
		return err
	}
	var ch inventory.FileChange
	if err := takeOptional(fields, "environment_id", &ch.EnvironmentID); err != nil {
		return err
	}
	if err := takeOptional(fields, "ssh_user", &ch.SSHUser); err != nil {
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
	if err := takeOptional(fields, "uses_sudo", &ch.UsesSudo); err != nil {
		return err
	}
	done, err := s.watchApproval(r.Context(), sc.project)
	if err != nil {
		return err
	}
	f, err := s.inventory.Change(r.Context(), sc.project, id, ch)
	if err != nil {
		return inventoryError(err)
	}
	done()
	writeJSON(w, http.StatusOK, f)
	return nil
}

// readFollowed reads the file again in the checkout as it is. It never
// syncs. A file that cannot be read is answered 200 with status unreadable.
func (s *Server) readFollowed(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.inventory == nil {
		return errNoInventory
	}
	id, err := pathID(r, errSourceNotFound)
	if err != nil {
		return err
	}
	if err := noBody(w, r); err != nil {
		return err
	}
	if err := s.projectStopped(r.Context(), sc.project); err != nil {
		return err
	}
	done, err := s.watchApproval(r.Context(), sc.project)
	if err != nil {
		return err
	}
	f, err := s.inventory.ReadAgain(r.Context(), sc.project, id)
	if err != nil {
		return inventoryError(err)
	}
	done()
	writeJSON(w, http.StatusOK, f)
	return nil
}

func (s *Server) unfollowFile(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.inventory == nil {
		return errNoInventory
	}
	id, err := pathID(r, errSourceNotFound)
	if err != nil {
		return err
	}
	done, err := s.watchApproval(r.Context(), sc.project)
	if err != nil {
		return err
	}
	if err := s.inventory.Unfollow(r.Context(), sc.project, id); err != nil {
		var busy *servers.BusyError
		if errors.As(err, &busy) {
			return &apiError{
				status:  http.StatusConflict,
				code:    "server_busy",
				message: fmt.Sprintf("%s, a server from this file, is in run %d, so mangest cannot stop following the file now. Wait for the run to finish or cancel it, then try again.", busy.Name, busy.RunID),
				details: map[string]any{"servers": []map[string]any{{"id": busy.ID, "name": busy.Name, "run_id": busy.RunID}}},
			}
		}
		return inventoryError(err)
	}
	done()
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// inventoryError turns the inventory package's errors into the
// contract's. The repos and servers packages' errors are repoError's and
// serverError's.
func inventoryError(err error) error {
	var (
		ue *inventory.UnreadableError
		fe *servers.FieldError
	)
	switch {
	case errors.Is(err, inventory.ErrNotFound):
		return &apiError{
			status:  http.StatusUnprocessableEntity,
			code:    "inventory_not_found",
			message: "That path is not one of the inventory files mangest found in this repository. Choose a file the repository's scan lists under inventories.",
		}
	case errors.As(err, &ue):
		return &apiError{
			status:  http.StatusUnprocessableEntity,
			code:    "inventory_unreadable",
			message: ue.Message,
			details: map[string]any{"output": ue.Output},
		}
	case errors.Is(err, ansible.ErrInventoryNotInstalled):
		return &apiError{
			status:  http.StatusServiceUnavailable,
			code:    "tool_missing",
			message: "Ansible is not installed, or not on mangest's PATH, so mangest cannot read the inventory file. Install Ansible, then try again.",
			details: map[string]any{"tool": "ansible"},
		}
	case errors.Is(err, inventory.ErrSourceNotFound):
		return errSourceNotFound
	case errors.Is(err, inventory.ErrFollowed):
		return &apiError{
			status:  http.StatusConflict,
			code:    "inventory_followed",
			message: "This project already follows that file. Change the followed file's settings instead of following it twice.",
		}
	case errors.Is(err, inventory.ErrRepositoryNotFound):
		return errRepoNotFound
	case errors.As(err, &fe), errors.Is(err, servers.ErrEnvironmentNotFound), errors.Is(err, credentials.ErrNotFound):
		return serverError(err, "")
	default:
		var mismatch *credentials.KindMismatchError
		if errors.As(err, &mismatch) {
			return credentialError(err)
		}
	}
	return repoError(err, "")
}

// repoInUse answers a repository that a followed file needs.
var repoInUse = &apiError{
	status:  http.StatusConflict,
	code:    "repository_in_use",
	message: "This project follows an inventory file of this repository, so it cannot be deleted. Stop following the file first, then delete the repository.",
}

// syncResult is a repository after a sync, with what reading its
// followed files again changed.
type syncResult struct {
	repos.Repository
	InventoryChanges []inventory.Changes `json:"inventory_changes"`
	// TaskChanges is docs/api-slice-3.md's task_changes.
	TaskChanges tasks.FileChanges `json:"task_changes"`
	// TasksMade is the slugs of the tasks auto_tasks made after the sync.
	TasksMade []string `json:"tasks_made"`
}
