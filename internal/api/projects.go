package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"mangest/internal/access"
	"mangest/internal/audit"
	"mangest/internal/projects"
)

func (s *Server) routeProjects() {
	s.handleProject("GET", "/iam/execution-policy", access.Admin, s.getExecutionPolicy)
	s.handleProject("PUT", "/iam/execution-policy", access.Admin, s.putExecutionPolicy)
	s.handle("GET /api/me", s.me)
	s.handle("GET /api/projects", s.listProjects)
	s.handle("POST /api/projects", s.createProject)
	s.handleProject("GET", "", access.Viewer, s.getProject)
	s.handleProject("PATCH", "", access.Admin, s.updateProject)
	s.handleProject("GET", "/environments", access.Viewer, s.listEnvironments)
	s.handleProject("POST", "/environments", access.Admin, s.createEnvironment)
	s.handleProject("PATCH", "/environments/{id}", access.Admin, s.updateEnvironment)
	s.handleProject("DELETE", "/environments/{id}", access.Admin, s.deleteEnvironment)
	s.handleProject("GET", "/events", access.Viewer, s.listEvents)
	s.handleProject("POST", "/emergency-stop", access.Operator, s.engageStop)
	s.handleProject("POST", "/emergency-stop/release", access.Admin, s.releaseStop)
}

// errNoProjects stands for a Config without a projects service, which only
// a test of other calls builds.
var errNoProjects = errors.New("api: no projects service configured")

var errEnvironmentNotFound = &apiError{
	status:  http.StatusNotFound,
	code:    "environment_not_found",
	message: "There is no environment with that id in this project. List the project's environments to find the one you want.",
}

// projectOut is a project as the API answers it, with the acting person's
// role in it.
type projectOut struct {
	projects.Project
	Role access.Role `json:"role"`
}

// projectBrief is a project as GET /api/me lists it.
type projectBrief struct {
	ID   int64       `json:"id"`
	Slug string      `json:"slug"`
	Name string      `json:"name"`
	Role access.Role `json:"role"`
}

// visibleProjects returns the projects person has a role in, ordered by id,
// with that role.
func (s *Server) visibleProjects(r *http.Request, person access.Person) ([]projectOut, error) {
	if s.projects == nil {
		return nil, errNoProjects
	}
	roles, err := s.access.Projects(r.Context(), person)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(roles))
	for id := range roles {
		ids = append(ids, id)
	}
	list, err := s.projects.List(r.Context(), ids)
	if err != nil {
		return nil, err
	}
	out := make([]projectOut, len(list))
	for i, p := range list {
		out[i] = projectOut{Project: p, Role: roles[p.ID]}
	}
	return out, nil
}

type meOut struct {
	User     access.Person  `json:"user"`
	Projects []projectBrief `json:"projects"`
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) error {
	person, r, err := s.acting(r)
	if err != nil {
		return err
	}
	list, err := s.visibleProjects(r, person)
	if err != nil {
		return err
	}
	out := meOut{User: person, Projects: make([]projectBrief, len(list))}
	for i, p := range list {
		out.Projects[i] = projectBrief{ID: p.ID, Slug: p.Slug, Name: p.Name, Role: p.Role}
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

type projectList struct {
	Projects []projectOut `json:"projects"`
}

func (s *Server) listProjects(w http.ResponseWriter, r *http.Request) error {
	person, r, err := s.acting(r)
	if err != nil {
		return err
	}
	list, err := s.visibleProjects(r, person)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, projectList{Projects: list})
	return nil
}

func (s *Server) createProject(w http.ResponseWriter, r *http.Request) error {
	if s.projects == nil {
		return errNoProjects
	}
	person, r, err := s.acting(r)
	if err != nil {
		return err
	}
	if err := access.RequireOwner(person); err != nil {
		return accessError(err)
	}
	fields, err := decodeObject(w, r, "name", "slug", "description")
	if err != nil {
		return err
	}
	var in projects.NewProject
	if _, err := fields.take("name", &in.Name); err != nil {
		return err
	}
	if err := takeOptional(fields, "slug", &in.Slug); err != nil {
		return err
	}
	if _, err := fields.take("description", &in.Description); err != nil {
		return err
	}
	p, err := s.projects.Create(r.Context(), in)
	if err != nil {
		return projectError(err)
	}
	role, err := s.access.Role(r.Context(), person, p.ID)
	if err != nil {
		return err
	}
	w.Header().Set("Location", "/api/projects/"+strconv.FormatInt(p.ID, 10))
	writeJSON(w, http.StatusCreated, projectOut{Project: p, Role: role})
	return nil
}

func (s *Server) getProject(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.projects == nil {
		return errNoProjects
	}
	p, err := s.projects.Get(r.Context(), sc.project)
	if err != nil {
		return projectError(err)
	}
	writeJSON(w, http.StatusOK, projectOut{Project: p, Role: sc.role})
	return nil
}

// updateProject refuses admins_manage_groups from anyone but an owner
// before it changes anything, so a refused request changes nothing.
func (s *Server) updateProject(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.projects == nil {
		return errNoProjects
	}
	fields, err := decodeObject(w, r, "name", "description", "admins_manage_groups")
	if err != nil {
		return err
	}
	if _, sent := fields["admins_manage_groups"]; sent {
		if err := access.RequireOwner(sc.person); err != nil {
			return accessError(err)
		}
	}
	var ch projects.ProjectChange
	if err := takeOptional(fields, "name", &ch.Name); err != nil {
		return err
	}
	if err := takeOptional(fields, "description", &ch.Description); err != nil {
		return err
	}
	if err := takeOptional(fields, "admins_manage_groups", &ch.AdminsManageGroups); err != nil {
		return err
	}
	p, err := s.projects.Update(r.Context(), sc.project, ch)
	if err != nil {
		return projectError(err)
	}
	writeJSON(w, http.StatusOK, projectOut{Project: p, Role: sc.role})
	return nil
}

type environmentList struct {
	Environments []projects.Environment `json:"environments"`
}

func (s *Server) listEnvironments(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.projects == nil {
		return errNoProjects
	}
	list, err := s.projects.Environments(r.Context(), sc.project)
	if err != nil {
		return projectError(err)
	}
	writeJSON(w, http.StatusOK, environmentList{Environments: list})
	return nil
}

func (s *Server) createEnvironment(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.projects == nil {
		return errNoProjects
	}
	fields, err := decodeObject(w, r, "name", "protected", "require_approval")
	if err != nil {
		return err
	}
	var in projects.NewEnvironment
	if _, err := fields.take("name", &in.Name); err != nil {
		return err
	}
	if _, err := fields.take("protected", &in.Protected); err != nil {
		return err
	}
	if _, err := fields.take("require_approval", &in.RequireApproval); err != nil {
		return err
	}
	e, err := s.projects.CreateEnvironment(r.Context(), sc.project, in)
	if err != nil {
		return projectError(err)
	}
	w.Header().Set("Location", sc.base+"/environments/"+strconv.FormatInt(e.ID, 10))
	writeJSON(w, http.StatusCreated, e)
	return nil
}

func (s *Server) updateEnvironment(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.projects == nil {
		return errNoProjects
	}
	id, err := pathID(r, errEnvironmentNotFound)
	if err != nil {
		return err
	}
	fields, err := decodeObject(w, r, "name", "protected", "require_approval", "position", "while_review_pending", "review_by")
	if err != nil {
		return err
	}
	var ch projects.EnvironmentChange
	if err := takeOptional(fields, "name", &ch.Name); err != nil {
		return err
	}
	if err := takeOptional(fields, "protected", &ch.Protected); err != nil {
		return err
	}
	if err := takeOptional(fields, "require_approval", &ch.RequireApproval); err != nil {
		return err
	}
	if err := takeOptional(fields, "position", &ch.Position); err != nil {
		return err
	}
	if err := takeOptional(fields, "while_review_pending", &ch.WhileReviewPending); err != nil {
		return err
	}
	if err := takeOptional(fields, "review_by", &ch.ReviewBy); err != nil {
		return err
	}
	// docs/api-execution.md, 19 and 22: with the host-side lock, no one
	// selects self-review through the API, an admin included, even where the
	// environment already says self from a time the host allowed it. The
	// refusal does not depend on the stored value, so there is no read to
	// race with. The page sends review_by only when a person changes it, so
	// other saves of such an environment still go through.
	if ch.ReviewBy != nil && *ch.ReviewBy == projects.ReviewBySelf && s.approvals != nil && s.approvals.SelfReviewOff() {
		return errPolicyLocked
	}
	done, err := s.watchApproval(r.Context(), sc.project)
	if err != nil {
		return err
	}
	e, err := s.projects.UpdateEnvironment(r.Context(), sc.project, id, ch)
	if err != nil {
		return projectError(err)
	}
	done()
	writeJSON(w, http.StatusOK, e)
	return nil
}

func (s *Server) deleteEnvironment(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.projects == nil {
		return errNoProjects
	}
	id, err := pathID(r, errEnvironmentNotFound)
	if err != nil {
		return err
	}
	if err := s.projects.DeleteEnvironment(r.Context(), sc.project, id); err != nil {
		return projectError(err)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type eventList struct {
	Events []audit.Entry `json:"events"`
}

func (s *Server) listEvents(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.audit == nil {
		return errors.New("api: no audit service configured")
	}
	limit := 0
	if q := r.URL.Query(); q.Has("limit") {
		n, err := strconv.Atoi(q.Get("limit"))
		if err != nil || n < 1 || n > audit.MaxLimit {
			return validationError("limit", fmt.Sprintf("limit must be a whole number from 1 to %d.", audit.MaxLimit))
		}
		limit = n
	}
	list, err := s.audit.List(r.Context(), sc.project, limit)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, eventList{Events: list})
	return nil
}

// projectError turns the projects package's errors into the contract's.
// Anything else passes through to be answered as internal_error.
func projectError(err error) error {
	var (
		fe    *projects.FieldError
		taken *projects.NameTakenError
		inUse *projects.InUseError
	)
	switch {
	case errors.As(err, &fe):
		return validationError(fe.Field, fe.Message)
	case errors.As(err, &taken):
		message := fmt.Sprintf("This project already has an environment named %s, in some mix of upper and lower case. Choose another name.", taken.Value)
		if taken.Field == "slug" {
			message = fmt.Sprintf("A project with the slug %s already exists. Choose another slug.", taken.Value)
		}
		return &apiError{
			status:  http.StatusConflict,
			code:    "name_taken",
			message: message,
			details: map[string]any{"field": taken.Field},
		}
	case errors.As(err, &inUse):
		return &apiError{
			status:  http.StatusConflict,
			code:    "environment_in_use",
			message: inUseMessage(inUse),
		}
	case errors.Is(err, projects.ErrNotFound):
		return errProjectNotFound
	case errors.Is(err, projects.ErrEnvironmentNotFound):
		return errEnvironmentNotFound
	}
	return err
}

func inUseMessage(e *projects.InUseError) string {
	var parts []string
	if e.Servers > 0 {
		parts = append(parts, plural(e.Servers, "server", "servers"))
	}
	if e.Sources > 0 {
		parts = append(parts, plural(e.Sources, "followed inventory file", "followed inventory files"))
	}
	return fmt.Sprintf("%s still use this environment, so it cannot be deleted. Remove them, or put them in another environment, then delete it.",
		strings.Join(parts, " and "))
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

// objectFields is a request body read as one JSON object, field by field.
type objectFields map[string]json.RawMessage

// decodeObject reads the request body as one JSON object whose field names
// are all in allowed, matched exactly. It answers as decodeJSON does.
func decodeObject(w http.ResponseWriter, r *http.Request, allowed ...string) (objectFields, error) {
	body, err := readBody(w, r)
	if err != nil {
		return nil, err
	}
	var fields objectFields
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&fields); err != nil {
		return nil, decodeError(err)
	}
	if fields == nil {
		return nil, invalidJSON("The request body must be a JSON object.")
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, invalidJSON("The request body has more after the JSON object. Send exactly one JSON object.")
	}
	var unknown []string
	for name := range fields {
		if !slices.Contains(allowed, name) {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) > 0 {
		field := slices.Min(unknown)
		return nil, validationError(field, fmt.Sprintf("%s is not a field this call takes. Remove it and send the request again.", field))
	}
	return fields, nil
}

// take reads field name into dst, which must be a pointer, and reports
// whether it was sent. Null, a value of another type and text that is not
// UTF-8 are each a validation_error.
func (f objectFields) take(name string, dst any) (bool, error) {
	raw, ok := f[name]
	if !ok {
		return false, nil
	}
	kind := kindName(reflect.TypeOf(dst).Elem())
	if string(raw) == "null" {
		return true, validationError(name, fmt.Sprintf("%s must be %s, not null. Leave it out to keep it as it is.", name, kind))
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return true, validationError(name, fmt.Sprintf("%s must be %s.", name, kind))
	}
	return true, nil
}

// takeOptional reads field name into *dst when it was sent, and leaves
// *dst nil when it was not.
func takeOptional[T any](f objectFields, name string, dst **T) error {
	var v T
	sent, err := f.take(name, &v)
	if err != nil {
		return err
	}
	if sent {
		*dst = &v
	}
	return nil
}
