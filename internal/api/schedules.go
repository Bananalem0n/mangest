package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"

	"mangest/internal/access"
	"mangest/internal/schedules"
)

func (s *Server) routeSchedules() {
	s.handleProject("GET", "/schedules", access.Viewer, s.listProjectSchedules)
	s.handleProject("GET", "/tasks/{id}/schedules", access.Viewer, s.listTaskSchedules)
	s.handleProject("POST", "/tasks/{id}/schedules", access.Admin, s.createTaskSchedule)
	s.handleProject("PATCH", "/schedules/{id}", access.Admin, s.updateSchedule)
	s.handleProject("DELETE", "/schedules/{id}", access.Admin, s.deleteSchedule)
	s.handleProject("POST", "/schedules/{id}/request-review", access.Admin, s.requestScheduleReview)
}

// requestScheduleReview follows docs/api-execution.md, 8.5: a fresh
// request, at the last complete sync, for a schedule that needs approval
// and has none in force, a legacy-held one included. It takes no body,
// or {}.
func (s *Server) requestScheduleReview(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.schedules == nil || s.approvals == nil {
		return errNoSchedules
	}
	id, err := pathID(r, errScheduleNotFound)
	if err != nil {
		return err
	}
	if err := noBody(w, r); err != nil {
		return err
	}
	if _, err := s.schedules.Get(r.Context(), sc.project, id); err != nil {
		return scheduleError(err)
	}
	var pe *schedules.PauseError
	if err := s.schedules.RequestReview(r.Context(), sc.project, id); errors.As(err, &pe) {
		return &apiError{status: http.StatusConflict, code: "schedule_paused", message: pe.Reason}
	} else if errors.Is(err, schedules.ErrNotHeld) {
		return errScheduleNotHeld
	} else if errors.Is(err, schedules.ErrApprovalNotNeeded) {
		return errScheduleApprovalNotNeeded
	} else if err != nil {
		return revisionError(scheduleError(err))
	}
	sch, err := s.schedules.Get(r.Context(), sc.project, id)
	if err != nil {
		return scheduleError(err)
	}
	writeJSON(w, http.StatusOK, sch)
	return nil
}

var errNoSchedules = errors.New("api: no schedules service configured")

// request-review asks again only for a schedule that cannot start as it
// is; on any other it would stop a schedule that runs fine.
var (
	errScheduleNotHeld = &apiError{
		status:  http.StatusConflict,
		code:    "schedule_not_held",
		message: "This schedule runs its approved version, so there is nothing to ask a review for. Newer content is offered for review on its own.",
	}
	errScheduleApprovalNotNeeded = &apiError{
		status:  http.StatusConflict,
		code:    "approval_not_needed",
		message: "None of this schedule's servers needs approval, so it runs without a review.",
	}
)

var errScheduleNotFound = &apiError{
	status:  http.StatusNotFound,
	code:    "schedule_not_found",
	message: "There is no schedule with that id in this project.",
}

func scheduleError(err error) error {
	var fe *schedules.FieldError
	switch {
	case errors.Is(err, schedules.ErrNotFound):
		return errScheduleNotFound
	case errors.Is(err, schedules.ErrTaskNotFound):
		return errTaskNotFound
	case errors.Is(err, schedules.ErrTaskArchived):
		return errTaskArchived
	case errors.As(err, &fe):
		return validationError(fe.Field, fe.Message)
	}
	return err
}

type scheduleList struct {
	Schedules []schedules.Schedule `json:"schedules"`
}

func (s *Server) listProjectSchedules(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.schedules == nil {
		return errNoSchedules
	}
	list, err := s.schedules.ListByProject(r.Context(), sc.project)
	if err != nil {
		return scheduleError(err)
	}
	writeJSON(w, http.StatusOK, scheduleList{Schedules: list})
	return nil
}

func (s *Server) listTaskSchedules(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.schedules == nil {
		return errNoSchedules
	}
	tid, err := pathID(r, errTaskNotFound)
	if err != nil {
		return err
	}
	list, err := s.schedules.ListByTask(r.Context(), sc.project, tid)
	if err != nil {
		return scheduleError(err)
	}
	writeJSON(w, http.StatusOK, scheduleList{Schedules: list})
	return nil
}

type createScheduleBody struct {
	Name          string          `json:"name"`
	CronExpr      string          `json:"cron_expr"`
	TimeZone      string          `json:"time_zone"`
	ServerIDs     []int64         `json:"server_ids"`
	Values        json.RawMessage `json:"values"`
	DryRun        bool            `json:"dry_run"`
	ShowDiff      bool            `json:"show_diff"`
	UseLastCommit bool            `json:"use_last_commit"`
	Enabled       *bool           `json:"enabled"`
}

func (s *Server) createTaskSchedule(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.schedules == nil || s.tasks == nil {
		return errNoSchedules
	}
	ctx := r.Context()
	tid, err := pathID(r, errTaskNotFound)
	if err != nil {
		return err
	}
	var body createScheduleBody
	if err := decodeJSON(w, r, &body); err != nil {
		return err
	}
	t, err := s.tasks.Get(ctx, sc.project, tid)
	if err != nil {
		return taskError(err, nil)
	}
	if t.ArchivedAt != nil {
		return errTaskArchived
	}
	values := map[string]any{}
	if len(body.Values) > 0 && !bytes.Equal(bytes.TrimSpace(body.Values), []byte("null")) {
		if err := decodeValue(body.Values, &values); err != nil || values == nil {
			return validationError("values", "values must be an object of the form's variables and their values.")
		}
	}
	if _, _, err := s.validateTaskValues(ctx, sc.project, t, values); err != nil {
		return err
	}
	created, err := s.schedules.Create(ctx, sc.project, tid, schedules.Input{
		Name:          body.Name,
		CronExpr:      body.CronExpr,
		TimeZone:      body.TimeZone,
		ServerIDs:     body.ServerIDs,
		Values:        values,
		DryRun:        body.DryRun,
		ShowDiff:      body.ShowDiff,
		UseLastCommit: body.UseLastCommit,
		Enabled:       body.Enabled,
	})
	if err != nil {
		return scheduleError(err)
	}
	writeJSON(w, http.StatusCreated, created)
	return nil
}

func (s *Server) updateSchedule(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.schedules == nil || s.tasks == nil {
		return errNoSchedules
	}
	ctx := r.Context()
	id, err := pathID(r, errScheduleNotFound)
	if err != nil {
		return err
	}
	fields, err := decodeObject(w, r, "name", "cron_expr", "time_zone", "server_ids", "values", "dry_run", "show_diff", "use_last_commit", "enabled")
	if err != nil {
		return err
	}
	cur, err := s.schedules.Get(ctx, sc.project, id)
	if err != nil {
		return scheduleError(err)
	}
	var ch schedules.Change
	if err := takeOptional(fields, "name", &ch.Name); err != nil {
		return err
	}
	if err := takeOptional(fields, "cron_expr", &ch.CronExpr); err != nil {
		return err
	}
	if err := takeOptional(fields, "time_zone", &ch.TimeZone); err != nil {
		return err
	}
	if err := takeOptional(fields, "server_ids", &ch.ServerIDs); err != nil {
		return err
	}
	if err := takeOptional(fields, "dry_run", &ch.DryRun); err != nil {
		return err
	}
	if err := takeOptional(fields, "show_diff", &ch.ShowDiff); err != nil {
		return err
	}
	if err := takeOptional(fields, "use_last_commit", &ch.UseLastCommit); err != nil {
		return err
	}
	if err := takeOptional(fields, "enabled", &ch.Enabled); err != nil {
		return err
	}
	if rawVal, hasVal := fields["values"]; hasVal {
		values := map[string]any{}
		if len(rawVal) > 0 && !bytes.Equal(bytes.TrimSpace(rawVal), []byte("null")) {
			if err := decodeValue(rawVal, &values); err != nil || values == nil {
				return validationError("values", "values must be an object of the form's variables and their values.")
			}
		}
		t, err := s.tasks.Get(ctx, sc.project, cur.TaskID)
		if err != nil {
			return taskError(err, nil)
		}
		if _, _, err := s.validateTaskValues(ctx, sc.project, t, values); err != nil {
			return err
		}
		ch.Values = values
		ch.HasValues = true
	}
	updated, err := s.schedules.Update(ctx, sc.project, id, ch)
	if err != nil {
		return scheduleError(err)
	}
	writeJSON(w, http.StatusOK, updated)
	return nil
}

func (s *Server) deleteSchedule(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.schedules == nil {
		return errNoSchedules
	}
	id, err := pathID(r, errScheduleNotFound)
	if err != nil {
		return err
	}
	if err := s.schedules.Delete(r.Context(), sc.project, id); err != nil {
		return scheduleError(err)
	}
	noContent(w)
	return nil
}
