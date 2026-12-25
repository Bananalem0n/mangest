package api

import (
	"errors"
	"fmt"
	"net/http"

	"mangest/internal/access"
	"mangest/internal/credentials"
)

func (s *Server) routeCredentials() {
	s.handleProject("GET", "/credentials", access.Viewer, s.listCredentials)
	s.handleProject("POST", "/credentials", access.Admin, s.createCredential)
	s.handleProject("GET", "/credentials/{id}", access.Viewer, s.getCredential)
	s.handleProject("PATCH", "/credentials/{id}", access.Admin, s.updateCredential)
	s.handleProject("DELETE", "/credentials/{id}", access.Admin, s.deleteCredential)
}

var errNoCredentials = errors.New("api: no credentials service configured")

var errCredentialNotFound = &apiError{
	status:  http.StatusNotFound,
	code:    "credential_not_found",
	message: "There is no credential with that id in this project. List the project's credentials to find the one you want.",
}

func credentialError(err error) error {
	var (
		fe       *credentials.FieldError
		taken    *credentials.NameTakenError
		inUse    *credentials.InUseError
		mismatch *credentials.KindMismatchError
	)
	switch {
	case errors.Is(err, credentials.ErrNotFound):
		return errCredentialNotFound
	case errors.As(err, &fe):
		return validationError(fe.Field, fe.Message)
	case errors.As(err, &taken):
		return &apiError{
			status:  http.StatusConflict,
			code:    "name_taken",
			message: fmt.Sprintf("A credential named %q already exists in this project. Choose another name.", taken.Name),
			details: map[string]any{"field": "name"},
		}
	case errors.As(err, &inUse):
		return &apiError{
			status:  http.StatusConflict,
			code:    "in_use",
			message: "This credential is still used by a server, inventory file, repository, or task field. Remove those references first.",
			details: map[string]any{"used_by": inUse.UsedBy},
		}
	case errors.As(err, &mismatch):
		return &apiError{
			status:  http.StatusBadRequest,
			code:    "kind_mismatch",
			message: err.Error(),
			details: map[string]any{"expected": mismatch.Expected, "actual": mismatch.Actual},
		}
	default:
		return err
	}
}

type credentialList struct {
	Items []credentials.Credential `json:"items"`
}

func (s *Server) listCredentials(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.credentials == nil {
		return errNoCredentials
	}
	kind := r.URL.Query().Get("kind")
	items, err := s.credentials.List(r.Context(), sc.project, kind)
	if err != nil {
		return credentialError(err)
	}
	writeJSON(w, http.StatusOK, credentialList{Items: items})
	return nil
}

type createCredentialBody struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

func (s *Server) createCredential(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.credentials == nil {
		return errNoCredentials
	}
	var in createCredentialBody
	if err := decodeJSON(w, r, &in); err != nil {
		return err
	}
	cred, err := s.credentials.Create(r.Context(), sc.project, in.Name, in.Kind, in.Value)
	if err != nil {
		return credentialError(err)
	}
	writeJSON(w, http.StatusCreated, cred)
	return nil
}

func (s *Server) getCredential(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.credentials == nil {
		return errNoCredentials
	}
	id, err := pathID(r, errCredentialNotFound)
	if err != nil {
		return err
	}
	cred, err := s.credentials.Get(r.Context(), sc.project, id)
	if err != nil {
		return credentialError(err)
	}
	writeJSON(w, http.StatusOK, cred)
	return nil
}

type updateCredentialBody struct {
	Name  *string `json:"name"`
	Value *string `json:"value"`
}

func (s *Server) updateCredential(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.credentials == nil {
		return errNoCredentials
	}
	id, err := pathID(r, errCredentialNotFound)
	if err != nil {
		return err
	}
	var in updateCredentialBody
	if err := decodeJSON(w, r, &in); err != nil {
		return err
	}
	cred, err := s.credentials.Update(r.Context(), sc.project, id, in.Name, in.Value)
	if err != nil {
		return credentialError(err)
	}
	writeJSON(w, http.StatusOK, cred)
	return nil
}

func (s *Server) deleteCredential(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.credentials == nil {
		return errNoCredentials
	}
	id, err := pathID(r, errCredentialNotFound)
	if err != nil {
		return err
	}
	if err := s.credentials.Delete(r.Context(), sc.project, id); err != nil {
		return credentialError(err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
