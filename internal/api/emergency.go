package api

import (
	"context"
	"errors"
	"net/http"

	"mangest/internal/projects"
	"mangest/internal/runs"
)

// The emergency stop's calls (docs/api-emergency-stop.md).

var (
	errNotStopped = &apiError{
		status:  http.StatusConflict,
		code:    "project_not_stopped",
		message: "This project's emergency stop is already off. Nothing was changed.",
	}
	errStopChanged = &apiError{
		status:  http.StatusConflict,
		code:    "stop_changed",
		message: "Someone engaged the emergency stop again since you read it, so it is still on. Read the project again, then release it if it is safe.",
	}
)

type stopEngaged struct {
	EmergencyStop *projects.EmergencyStop `json:"emergency_stop"`
	// RunsAskedToStop contains active local runs whose stop request was accepted.
	RunsAskedToStop []int64 `json:"runs_asked_to_stop"`
}

func (s *Server) engageStop(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.projects == nil {
		return errNoProjects
	}
	var in struct {
		Reason string `json:"reason"`
	}
	if err := decodeJSON(w, r, &in); err != nil {
		return err
	}
	stop, ids, err := s.projects.EngageStopAndAsk(r.Context(), sc.project, in.Reason)
	if err != nil {
		return projectError(err)
	}
	asked := []int64{}
	if s.runs != nil {
		asked = s.runs.AskToStop(ids)
	}
	writeJSON(w, http.StatusOK, stopEngaged{EmergencyStop: stop, RunsAskedToStop: asked})
	return nil
}

func (s *Server) releaseStop(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.projects == nil {
		return errNoProjects
	}
	// A revision left out stays -1, which ReleaseStop refuses: no stop has it.
	in := struct {
		Reason   string `json:"reason"`
		Revision int64  `json:"revision"`
	}{Revision: -1}
	if err := decodeJSON(w, r, &in); err != nil {
		return err
	}
	_, err := s.projects.ReleaseStop(r.Context(), sc.project, in.Reason, in.Revision)
	switch {
	case errors.Is(err, projects.ErrNotStopped):
		return errNotStopped
	case errors.Is(err, projects.ErrStopChanged):
		return errStopChanged
	case err != nil:
		return projectError(err)
	}
	writeJSON(w, http.StatusOK, map[string]any{"emergency_stop": nil})
	return nil
}

// projectStopped is the early check of the three start paths: a clearer
// answer before any side effect, not the guard (that is in internal/runs).
func (s *Server) projectStopped(ctx context.Context, project int64) error {
	if s.projects == nil {
		return nil
	}
	p, err := s.projects.Get(ctx, project)
	if err != nil {
		return projectError(err)
	}
	if st := p.EmergencyStop; st != nil {
		return runError(&runs.StoppedError{EngagedAt: st.EngagedAt, EngagedByName: st.EngagedByName})
	}
	return nil
}
