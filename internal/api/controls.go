package api

import (
	"errors"
	"fmt"
	"net/http"

	"mangest/internal/access"
	"mangest/internal/standards"
)

func (s *Server) routeControlEvidence() {
	s.handleProject("GET", "/standards/{task_id}/servers/{server_id}/controls", access.Viewer, s.getServerControls)
	s.handleProject("POST", "/tasks/{id}/control-exceptions", access.Admin, s.createControlException)
	s.handleProject("POST", "/tasks/{id}/control-exceptions/{exception_id}/revoke", access.Admin, s.revokeControlException)
	s.handleProject("GET", "/tasks/{id}/control-exceptions", access.Viewer, s.listControlExceptions)
	s.handleProject("PUT", "/tasks/{id}/control-references/{control_id}", access.Admin, s.setControlReferences)
}

var (
	errControlExceptionNotFound = &apiError{
		status:  http.StatusNotFound,
		code:    "control_exception_not_found",
		message: "That exception does not exist on this task. Refresh the page and try again.",
	}
	errTaskHasNoCatalog = &apiError{
		status:  http.StatusConflict,
		code:    "task_has_no_catalog",
		message: "This task does not declare a control list, so it has no structured findings. Add an evidence block to its task file first.",
	}
	errExceptionAlreadyActive = &apiError{
		status:  http.StatusConflict,
		code:    "exception_already_active",
		message: "This control already has an active exception on this server. Revoke the current exception before creating a new one.",
	}
	errControlNotInCatalog = &apiError{
		status:  http.StatusUnprocessableEntity,
		code:    "control_not_in_catalog",
		message: "That control is not in this task's current control list. Check the task file and try again.",
	}
	errExceptionExpiryInvalid = &apiError{
		status:  http.StatusUnprocessableEntity,
		code:    "exception_expiry_invalid",
		message: "The expiry date must be in the future and at most 365 days from now. Pick a valid date and try again.",
	}
	errServerNotSelected = &apiError{
		status:  http.StatusUnprocessableEntity,
		code:    "server_not_selected",
		message: "This task does not apply to that server. Pin the task to a group that includes the server first.",
	}
	errExceptionOwnerNotMember = &apiError{
		status:  http.StatusUnprocessableEntity,
		code:    "exception_owner_not_member",
		message: "The chosen owner is not a member of this project. Pick a member of this project as the owner.",
	}
)

func (s *Server) getServerControls(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.standards == nil {
		return errNoStandards
	}
	taskID, err := parseID(r.PathValue("task_id"), errTaskNotFound)
	if err != nil {
		return err
	}
	serverID, err := parseID(r.PathValue("server_id"), errServerNotFound)
	if err != nil {
		return err
	}
	reply, err := s.standards.Controls(r.Context(), sc.project, taskID, serverID)
	if err != nil {
		return standardsError(err)
	}
	writeJSON(w, http.StatusOK, reply)
	return nil
}

type createExceptionBody struct {
	ControlID   *string `json:"control_id"`
	ServerID    *int64  `json:"server_id"`
	Reason      *string `json:"reason"`
	OwnerUserID *int64  `json:"owner_user_id"`
	ExpiresAt   *string `json:"expires_at"`
}

func (s *Server) createControlException(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.standards == nil {
		return errNoStandards
	}
	// The task is looked up before the body is judged, so a task of another
	// project answers as one that does not exist whatever the body holds.
	t, err := s.projectTask(r, sc)
	if err != nil {
		return err
	}
	taskID := t.ID
	var in createExceptionBody
	if err := decodeJSON(w, r, &in); err != nil {
		return err
	}
	switch {
	case in.ControlID == nil:
		return validationError("control_id", "control_id is required.")
	case in.ServerID == nil:
		return validationError("server_id", "server_id is required.")
	case in.Reason == nil:
		return validationError("reason", "reason is required.")
	case in.OwnerUserID == nil:
		return validationError("owner_user_id", "owner_user_id is required.")
	case in.ExpiresAt == nil:
		return validationError("expires_at", "expires_at is required.")
	}
	exc, err := s.standards.CreateException(r.Context(), sc.project, taskID, standards.NewException{
		ControlID:   *in.ControlID,
		ServerID:    *in.ServerID,
		Reason:      *in.Reason,
		OwnerUserID: *in.OwnerUserID,
		ExpiresAt:   *in.ExpiresAt,
	})
	if err != nil {
		return standardsError(err)
	}
	writeJSON(w, http.StatusCreated, exc)
	return nil
}

func (s *Server) revokeControlException(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.standards == nil {
		return errNoStandards
	}
	taskID, err := pathID(r, errTaskNotFound)
	if err != nil {
		return err
	}
	excID, err := parseID(r.PathValue("exception_id"), errControlExceptionNotFound)
	if err != nil {
		return err
	}
	if err := noBody(w, r); err != nil {
		return err
	}
	exc, err := s.standards.RevokeException(r.Context(), sc.project, taskID, excID)
	if err != nil {
		return standardsError(err)
	}
	writeJSON(w, http.StatusOK, exc)
	return nil
}

func (s *Server) listControlExceptions(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.standards == nil {
		return errNoStandards
	}
	taskID, err := pathID(r, errTaskNotFound)
	if err != nil {
		return err
	}
	list, err := s.standards.ListExceptions(r.Context(), sc.project, taskID)
	if err != nil {
		return standardsError(err)
	}
	writeJSON(w, http.StatusOK, struct {
		Exceptions []standards.ControlException `json:"exceptions"`
	}{Exceptions: list})
	return nil
}

type referenceBody struct {
	Source      *string `json:"source"`
	Edition     *string `json:"edition"`
	Profile     *string `json:"profile"`
	Reference   *string `json:"reference"`
	Platform    string  `json:"platform"`
	Limitations string  `json:"limitations"`
	Status      string  `json:"status"`
	ReviewNote  string  `json:"review_note"`
}

type setReferencesBody struct {
	References *[]referenceBody `json:"references"`
}

func (s *Server) setControlReferences(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.standards == nil {
		return errNoStandards
	}
	t, err := s.projectTask(r, sc)
	if err != nil {
		return err
	}
	taskID := t.ID
	controlID := r.PathValue("control_id")
	var in setReferencesBody
	if err := decodeJSON(w, r, &in); err != nil {
		return err
	}
	if in.References == nil {
		return validationError("references", "references is required.")
	}
	refs := make([]standards.ReferenceInput, len(*in.References))
	for i, item := range *in.References {
		switch {
		case item.Source == nil:
			return validationError(fmt.Sprintf("references.%d.source", i), "source is required.")
		case item.Edition == nil:
			return validationError(fmt.Sprintf("references.%d.edition", i), "edition is required.")
		case item.Profile == nil:
			return validationError(fmt.Sprintf("references.%d.profile", i), "profile is required.")
		case item.Reference == nil:
			return validationError(fmt.Sprintf("references.%d.reference", i), "reference is required.")
		}
		refs[i] = standards.ReferenceInput{
			Source:      *item.Source,
			Edition:     *item.Edition,
			Profile:     *item.Profile,
			Reference:   *item.Reference,
			Platform:    item.Platform,
			Limitations: item.Limitations,
			Status:      item.Status,
			ReviewNote:  item.ReviewNote,
		}
	}
	stored, err := s.standards.SetReferences(r.Context(), sc.project, taskID, controlID, refs)
	if err != nil {
		return standardsError(err)
	}
	writeJSON(w, http.StatusOK, struct {
		References []standards.StoredReference `json:"references"`
	}{References: stored})
	return nil
}

func standardsError(err error) error {
	var fe *standards.FieldError
	switch {
	case errors.As(err, &fe):
		return validationError(fe.Field, fe.Message)
	case errors.Is(err, standards.ErrTaskNotFound):
		return errTaskNotFound
	case errors.Is(err, standards.ErrServerNotFound):
		return errServerNotFound
	case errors.Is(err, standards.ErrTaskHasNoCatalog):
		return errTaskHasNoCatalog
	case errors.Is(err, standards.ErrControlNotInCatalog):
		return errControlNotInCatalog
	case errors.Is(err, standards.ErrServerNotSelected):
		return errServerNotSelected
	case errors.Is(err, standards.ErrExceptionNotFound):
		return errControlExceptionNotFound
	case errors.Is(err, standards.ErrExceptionAlreadyActive):
		return errExceptionAlreadyActive
	case errors.Is(err, standards.ErrExceptionOwnerNotMember):
		return errExceptionOwnerNotMember
	case errors.Is(err, standards.ErrExceptionExpiryInvalid):
		return errExceptionExpiryInvalid
	default:
		return err
	}
}
