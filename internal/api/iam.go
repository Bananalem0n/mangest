package api

import (
	"errors"
	"io"
	"net/http"

	"mangest/internal/iam"
)

func (s *Server) getExecutionPolicy(w http.ResponseWriter, r *http.Request, sc scope) error {
	state, err := s.access.ExecutionPolicy(r.Context(), sc.project)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, state)
	return nil
}

func (s *Server) putExecutionPolicy(w http.ResponseWriter, r *http.Request, sc scope) error {
	invalid := &apiError{status: 422, code: "validation_error", message: "Invalid execution policy. Check the policy format and project IDs."}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 72<<10))
	if err != nil {
		return invalid
	}
	update, err := iam.DecodeUpdate(raw)
	if err != nil {
		return invalid
	}
	state, err := s.access.SaveExecutionPolicy(r.Context(), sc.project, sc.person.ID, update)
	switch {
	case errors.Is(err, iam.ErrInvalid):
		return invalid
	case errors.Is(err, iam.ErrConflict):
		return &apiError{status: 409, code: "policy_conflict", message: "Policy changed. Reload before saving."}
	case errors.Is(err, iam.ErrDenied):
		return &apiError{status: 403, code: "forbidden", message: "Project administrator access required."}
	case err != nil:
		return err
	}
	writeJSON(w, http.StatusOK, state)
	return nil
}
