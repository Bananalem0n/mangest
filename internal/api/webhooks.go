package api

import (
	"errors"
	"net/http"

	"mangest/internal/access"
	"mangest/internal/webhooks"
)

func (s *Server) routeWebhooks() {
	s.handleProject("GET", "/webhooks", access.Viewer, s.listWebhooks)
	s.handleProject("POST", "/webhooks", access.Admin, s.createWebhook)
	s.handleProject("PATCH", "/webhooks/{id}", access.Admin, s.updateWebhook)
	s.handleProject("DELETE", "/webhooks/{id}", access.Admin, s.deleteWebhook)
	s.handleProject("POST", "/webhooks/{id}/test", access.Admin, s.testWebhook)
}

var errNoWebhooks = errors.New("api: no webhooks service configured")

var errWebhookNotFound = &apiError{
	status:  http.StatusNotFound,
	code:    "webhook_not_found",
	message: "There is no webhook with that id in this project.",
}

func webhookError(err error) error {
	var fe *webhooks.FieldError
	switch {
	case errors.Is(err, webhooks.ErrNotFound):
		return errWebhookNotFound
	case errors.As(err, &fe):
		return validationError(fe.Field, fe.Message)
	}
	return err
}

type webhookList struct {
	Webhooks []webhooks.Webhook `json:"webhooks"`
}

func (s *Server) listWebhooks(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.webhooks == nil {
		return errNoWebhooks
	}
	list, err := s.webhooks.List(r.Context(), sc.project)
	if err != nil {
		return webhookError(err)
	}
	writeJSON(w, http.StatusOK, webhookList{Webhooks: list})
	return nil
}

type createWebhookBody struct {
	Name                string `json:"name"`
	Kind                string `json:"kind"`
	URLCredentialID     int64  `json:"url_credential_id"`
	SigningCredentialID *int64 `json:"signing_credential_id"`
	OnSucceeded         *bool  `json:"on_succeeded"`
	OnFailed            *bool  `json:"on_failed"`
	OnCancelled         *bool  `json:"on_cancelled"`
	ProtectedOnly       bool   `json:"protected_only"`
	Enabled             *bool  `json:"enabled"`
}

func (s *Server) createWebhook(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.webhooks == nil {
		return errNoWebhooks
	}
	var body createWebhookBody
	if err := decodeJSON(w, r, &body); err != nil {
		return err
	}
	created, err := s.webhooks.Create(r.Context(), sc.project, webhooks.Input{
		Name:                body.Name,
		Kind:                body.Kind,
		URLCredentialID:     body.URLCredentialID,
		SigningCredentialID: body.SigningCredentialID,
		OnSucceeded:         body.OnSucceeded,
		OnFailed:            body.OnFailed,
		OnCancelled:         body.OnCancelled,
		ProtectedOnly:       body.ProtectedOnly,
		Enabled:             body.Enabled,
	})
	if err != nil {
		return webhookError(err)
	}
	writeJSON(w, http.StatusCreated, created)
	return nil
}

func (s *Server) updateWebhook(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.webhooks == nil {
		return errNoWebhooks
	}
	id, err := pathID(r, errWebhookNotFound)
	if err != nil {
		return err
	}
	fields, err := decodeObject(w, r, "name", "kind", "url_credential_id", "signing_credential_id", "on_succeeded", "on_failed", "on_cancelled", "protected_only", "enabled")
	if err != nil {
		return err
	}
	var ch webhooks.Change
	if err := takeOptional(fields, "name", &ch.Name); err != nil {
		return err
	}
	if err := takeOptional(fields, "kind", &ch.Kind); err != nil {
		return err
	}
	if err := takeOptional(fields, "url_credential_id", &ch.URLCredentialID); err != nil {
		return err
	}
	if present, err := fields.take("signing_credential_id", &ch.SigningCredentialID); err != nil {
		return err
	} else if present {
		ch.HasSigningCredentialID = true
	}
	if err := takeOptional(fields, "on_succeeded", &ch.OnSucceeded); err != nil {
		return err
	}
	if err := takeOptional(fields, "on_failed", &ch.OnFailed); err != nil {
		return err
	}
	if err := takeOptional(fields, "on_cancelled", &ch.OnCancelled); err != nil {
		return err
	}
	if err := takeOptional(fields, "protected_only", &ch.ProtectedOnly); err != nil {
		return err
	}
	if err := takeOptional(fields, "enabled", &ch.Enabled); err != nil {
		return err
	}
	updated, err := s.webhooks.Update(r.Context(), sc.project, id, ch)
	if err != nil {
		return webhookError(err)
	}
	writeJSON(w, http.StatusOK, updated)
	return nil
}

func (s *Server) deleteWebhook(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.webhooks == nil {
		return errNoWebhooks
	}
	id, err := pathID(r, errWebhookNotFound)
	if err != nil {
		return err
	}
	if err := s.webhooks.Delete(r.Context(), sc.project, id); err != nil {
		return webhookError(err)
	}
	noContent(w)
	return nil
}

// testWebhook follows docs/api-slice-7.md, "Send a test": one attempt, no
// retry, answered with the attempt whether it worked or not.
func (s *Server) testWebhook(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.webhooks == nil {
		return errNoWebhooks
	}
	id, err := pathID(r, errWebhookNotFound)
	if err != nil {
		return err
	}
	if _, err := decodeObject(w, r); err != nil {
		return err
	}
	a, err := s.webhooks.SendTest(r.Context(), sc.project, id)
	if err != nil {
		return webhookError(err)
	}
	writeJSON(w, http.StatusOK, a)
	return nil
}
