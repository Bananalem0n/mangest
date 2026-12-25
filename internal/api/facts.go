package api

import (
	"errors"
	"fmt"
	"net/http"

	"mangest/internal/access"
	"mangest/internal/servers"
)

// routeFacts adds the call of docs/api-slice-8.md, "Server facts". It has
// no slice-1 path.
func (s *Server) routeFacts() {
	s.handleProject("POST", "/servers/{id}/facts", access.Operator, s.collectFacts)
}

// collectFacts takes no body, or {}, and is refused as a connection test
// is: a protected environment, an unconfirmed host key, a running run.
func (s *Server) collectFacts(w http.ResponseWriter, r *http.Request, sc scope) error {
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
	srv, err := s.servers.CollectFacts(r.Context(), sc.project, id)
	if err != nil {
		return factsError(err)
	}
	writeJSON(w, http.StatusOK, srv)
	return nil
}

func factsError(err error) error {
	var (
		busy      *servers.BusyError
		untrusted *servers.UntrustedError
		failed    *servers.FactsError
	)
	switch {
	case errors.As(err, &busy):
		return &apiError{
			status:  http.StatusConflict,
			code:    "server_busy",
			message: fmt.Sprintf("%s is in run %d, so mangest did not read its facts now. Try again when the run has finished.", busy.Name, busy.RunID),
			details: map[string]any{"servers": []map[string]any{{"id": busy.ID, "name": busy.Name, "run_id": busy.RunID}}},
		}
	case errors.As(err, &untrusted) && untrusted.Changed:
		return untrustedError(untrusted, fmt.Sprintf("The host key of %s changed, so mangest did not read its facts. Look at the new key on the Servers page.", firstName(untrusted)))
	case errors.As(err, &untrusted):
		return untrustedError(untrusted, fmt.Sprintf("The host key of %s is not confirmed, so mangest did not read its facts. Confirm the key on the Servers page, then try again.", firstName(untrusted)))
	case errors.As(err, &failed):
		return &apiError{status: http.StatusBadGateway, code: "facts_failed", message: failed.Message}
	}
	return serverError(err, "")
}
