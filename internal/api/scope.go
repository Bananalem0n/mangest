package api

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"mangest/internal/access"
	"mangest/internal/audit"
	"mangest/internal/auth"
	"mangest/internal/store"
)

// scope is the project a call works in and who makes it.
type scope struct {
	project int64
	// base starts the paths of the project's records as the call reached
	// them: "/api" on a slice-1 path, "/api/projects/{id}" otherwise.
	base   string
	person access.Person
	role   access.Role
}

// scopedFunc is a route under a project.
type scopedFunc func(w http.ResponseWriter, r *http.Request, sc scope) error

// handleProject registers h for method under /api/projects/{project_id}
// followed by rest. h runs only for a person whose role in the project is
// need or higher.
func (s *Server) handleProject(method, rest string, need access.Role, h scopedFunc) {
	s.handle(method+" /api/projects/{project_id}"+rest, func(w http.ResponseWriter, r *http.Request) error {
		at, err := parseProjectPath(r.PathValue("project_id"))
		if err != nil {
			return err
		}
		return s.inProject(w, r, at, need, h)
	})
}

// handleBoth registers h as handleProject does, and also under the
// slice-1 path /api followed by rest, which means project 1
// (docs/api-slice-2.md, Paths).
func (s *Server) handleBoth(method, rest string, need access.Role, h scopedFunc) {
	s.handleProject(method, rest, need, h)
	s.handle(method+" /api"+rest, func(w http.ResponseWriter, r *http.Request) error {
		return s.inProject(w, r, slice1Path, need, h)
	})
}

// projectPath is the project a path leads to, and how the paths of its
// records start when reached that way.
type projectPath struct {
	id   int64
	base string
}

// slice1Path is where a slice-1 path such as /api/servers leads: project
// 1, with its records under /api. It is chosen by the route, never read
// from the request, so no text a caller sends can stand for it.
var slice1Path = projectPath{id: store.DefaultProjectID, base: "/api"}

// parseProjectPath reads the {project_id} a caller sent. Anything but an
// id is project_not_found, as is a project the person cannot see.
func parseProjectPath(text string) (projectPath, error) {
	id, err := parseID(text, errProjectNotFound)
	if err != nil {
		return projectPath{}, err
	}
	return projectPath{id: id, base: "/api/projects/" + strconv.FormatInt(id, 10)}, nil
}

var errNoAccess = errors.New("api: no access service configured")

// inProject finds the acting person, checks their role in the project at
// leads to against need, and runs h with the person as the actor of every
// change h makes.
func (s *Server) inProject(w http.ResponseWriter, r *http.Request, at projectPath, need access.Role, h scopedFunc) error {
	sc := scope{project: at.id, base: at.base}
	person, r, err := s.acting(r)
	if err != nil {
		return err
	}
	sc.person = person
	if sc.role, err = s.access.Require(r.Context(), person, sc.project, need); err != nil {
		return accessError(err)
	}
	return h(w, r, sc)
}

// acting returns the person who makes r, and r carrying them as the
// actor of the changes it makes.
func (s *Server) acting(r *http.Request) (access.Person, *http.Request, error) {
	if s.access == nil {
		return access.Person{}, r, errNoAccess
	}
	person, err := s.access.Acting(r)
	if err != nil {
		if errors.Is(err, auth.ErrUnauthenticated) {
			return access.Person{}, r, errUnauthenticated
		}
		return access.Person{}, r, err
	}
	if person.Disabled && s.auth != nil {
		if enabled, err := s.auth.AuthEnabled(r.Context()); err == nil && enabled {
			return access.Person{}, r, errUnauthenticated
		}
	}
	ctx := audit.WithActor(r.Context(), audit.Actor{UserID: person.ID, Name: person.DisplayName})
	return person, r.WithContext(ctx), nil
}

var errUnauthenticated = &apiError{
	status:  http.StatusUnauthorized,
	code:    "unauthenticated",
	message: "Sign in to continue.",
}

var errProjectNotFound = &apiError{
	status:  http.StatusNotFound,
	code:    "project_not_found",
	message: "There is no project with that id that you can see. List your projects to find the one you want.",
}

// forbidden answers a call the person's role does not allow. needs is
// "operator", "admin" or "owner".
func forbidden(needs string) *apiError {
	message := fmt.Sprintf("Your role in this project does not allow this. It needs the %s role: ask an admin of the project for it.", needs)
	if needs == access.NeedsOwner {
		message = "Only an owner of mangest may do this. Ask an owner to do it for you."
	}
	return &apiError{
		status:  http.StatusForbidden,
		code:    "forbidden",
		message: message,
		details: map[string]any{"needs": needs},
	}
}

// accessError turns the access package's errors into the contract's.
// Anything else passes through to be answered as internal_error.
func accessError(err error) error {
	var fe *access.ForbiddenError
	switch {
	case errors.As(err, &fe):
		return forbidden(fe.Needs)
	case errors.Is(err, access.ErrProjectNotFound):
		return errProjectNotFound
	}
	return err
}
