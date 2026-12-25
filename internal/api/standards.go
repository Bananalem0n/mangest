package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"mangest/internal/access"
	"mangest/internal/tasks"
)

// docs/api-slice-8.md, "Standards".
func (s *Server) routeStandards() {
	s.handleProject("PUT", "/tasks/{id}/standard", access.Admin, s.setStandard)
	s.handleProject("GET", "/standards", access.Viewer, s.listStandards)
	s.routeControlEvidence()
}

var (
	errNoStandards       = errors.New("api: no standards service configured")
	errStandardNeedsPins = &apiError{
		status:  http.StatusUnprocessableEntity,
		code:    "standard_needs_pins",
		message: "A standard needs pinned server groups, which say which servers it applies to. Pin the task to a server group first, then mark it.",
	}
)

func (s *Server) setStandard(w http.ResponseWriter, r *http.Request, sc scope) error {
	t, err := s.projectTask(r, sc)
	if err != nil {
		return err
	}
	var in struct {
		Standard json.RawMessage `json:"standard"`
	}
	if err := decodeJSON(w, r, &in); err != nil {
		return err
	}
	var on bool
	if len(in.Standard) == 0 || json.Unmarshal(in.Standard, &on) != nil || string(in.Standard) == "null" {
		return validationError("standard", "standard is required: true to mark the task as a standard, false to unmark it.")
	}
	updated, err := s.tasks.SetStandard(r.Context(), sc.project, t.ID, on)
	if errors.Is(err, tasks.ErrStandardNeedsPins) {
		return errStandardNeedsPins
	}
	if err != nil {
		return taskError(err, &t)
	}
	return s.writeTask(w, r, sc, http.StatusOK, updated)
}

func (s *Server) listStandards(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.standards == nil {
		return errNoStandards
	}
	g, err := s.standards.Grid(r.Context(), sc.project)
	if err != nil {
		return err
	}
	for i := range g.Standards {
		ok, err := s.access.MayRunTask(r.Context(), sc.person, sc.role, sc.project, g.Standards[i].TaskID)
		if err != nil {
			return err
		}
		g.Standards[i].MayRun = ok
	}
	writeJSON(w, http.StatusOK, g)
	return nil
}
