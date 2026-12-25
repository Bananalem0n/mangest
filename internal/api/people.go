package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"mangest/internal/access"
	"mangest/internal/auth"
	"mangest/internal/people"
)

// routePeople registers the calls of docs/api-slice-2.md, section People
// and groups. Each asks internal/access for the role the contract's table
// "Who may call what" gives it before it reads or changes anything.
func (s *Server) routePeople() {
	s.handle("GET /api/users", s.listUsers)
	s.handle("POST /api/users", s.createUser)
	s.handle("PATCH /api/users/{id}", s.updateUser)
	s.handle("GET /api/groups", s.listGroups)
	s.handle("POST /api/groups", s.createGroup)
	s.handle("GET /api/groups/{id}", s.getGroup)
	s.handle("PATCH /api/groups/{id}", s.updateGroup)
	s.handle("DELETE /api/groups/{id}", s.deleteGroup)
	s.handle("PUT /api/groups/{id}/members/{user_id}", s.addToGroup)
	s.handle("DELETE /api/groups/{id}/members/{user_id}", s.removeFromGroup)
	s.handleProject("GET", "/access", access.Viewer, s.getAccess)
	s.handleProject("PUT", "/members/{user_id}", access.Admin, s.setPersonRole)
	s.handleProject("DELETE", "/members/{user_id}", access.Admin, s.removePersonRole)
	s.handleProject("PUT", "/groups/{group_id}", access.Admin, s.setGroupRole)
	s.handleProject("DELETE", "/groups/{group_id}", access.Admin, s.removeGroupRole)
}

// errNoPeople stands for a Config without a people service, which only a
// test of other calls builds.
var errNoPeople = errors.New("api: no people service configured")

var (
	errUserNotFound = &apiError{
		status:  http.StatusNotFound,
		code:    "user_not_found",
		message: "There is no user with that id. List the users to find the one you want.",
	}
	errGroupNotFound = &apiError{
		status:  http.StatusNotFound,
		code:    "group_not_found",
		message: "There is no group with that id that you can use here. List the groups to find the one you want.",
	}
	errLastOwner = &apiError{
		status:  http.StatusConflict,
		code:    "last_owner",
		message: "This person is the only owner of mangest, so they must stay an owner and enabled. Make another person an owner first.",
	}
)

// peopleError turns the people package's errors into the contract's.
// Anything else passes through to be answered as internal_error.
func peopleError(err error) error {
	var (
		fe    *people.FieldError
		taken *people.NameTakenError
	)
	switch {
	case errors.As(err, &fe):
		return validationError(fe.Field, fe.Message)
	case errors.As(err, &taken):
		message := fmt.Sprintf("A user with the email %s already exists, in some mix of upper and lower case. Use another email, or change that user.", taken.Value)
		if taken.Field == "name" {
			message = fmt.Sprintf("A group named %s, or with a name that makes the same short name, already exists. Choose another name.", taken.Value)
		}
		return &apiError{
			status:  http.StatusConflict,
			code:    "name_taken",
			message: message,
			details: map[string]any{"field": taken.Field},
		}
	case errors.Is(err, people.ErrUserNotFound):
		return errUserNotFound
	case errors.Is(err, people.ErrGroupNotFound):
		return errGroupNotFound
	case errors.Is(err, people.ErrLastOwner):
		return errLastOwner
	}
	// A write to a group asks internal/access again inside its transaction.
	return accessError(err)
}

// groupWriteError is peopleError for a write to a group that exists. A
// person who has lost every role in the group's project by the time the
// write asks internal/access gets group_not_found, as keptGroup answers.
func groupWriteError(err error) error {
	if errors.Is(err, access.ErrProjectNotFound) {
		return errGroupNotFound
	}
	return peopleError(err)
}

// noContent answers 204.
func noContent(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// actingWithPeople is acting for the calls that need the people service.
func (s *Server) actingWithPeople(r *http.Request) (access.Person, *http.Request, error) {
	if s.people == nil {
		return access.Person{}, r, errNoPeople
	}
	return s.acting(r)
}

type userList struct {
	Users []access.Person `json:"users"`
}

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request) error {
	person, r, err := s.actingWithPeople(r)
	if err != nil {
		return err
	}
	if err := s.access.RequireAdminSomewhere(r.Context(), person); err != nil {
		return accessError(err)
	}
	list, err := s.people.Users(r.Context())
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, userList{Users: list})
	return nil
}

func (s *Server) createUser(w http.ResponseWriter, r *http.Request) error {
	person, r, err := s.actingWithPeople(r)
	if err != nil {
		return err
	}
	if err := access.RequireOwner(person); err != nil {
		return accessError(err)
	}
	fields, err := decodeObject(w, r, "email", "display_name", "is_owner", "password")
	if err != nil {
		return err
	}
	var in people.NewUser
	if _, err := fields.take("email", &in.Email); err != nil {
		return err
	}
	if _, err := fields.take("display_name", &in.DisplayName); err != nil {
		return err
	}
	if _, err := fields.take("is_owner", &in.IsOwner); err != nil {
		return err
	}
	var password string
	hasPassword, err := fields.take("password", &password)
	if err != nil {
		return err
	}
	if hasPassword {
		if ferr := auth.ValidatePassword("password", password); ferr != nil {
			return validationError(ferr.Field, ferr.Message)
		}
		if s.auth == nil {
			return errNoAuth
		}
	}
	u, err := s.people.CreateUser(r.Context(), in)
	if err != nil {
		return peopleError(err)
	}
	if hasPassword {
		if err := s.auth.SetUserPassword(r.Context(), u.ID, password); err != nil {
			return authError(err)
		}
	}
	writeJSON(w, http.StatusCreated, u)
	return nil
}

func (s *Server) updateUser(w http.ResponseWriter, r *http.Request) error {
	person, r, err := s.actingWithPeople(r)
	if err != nil {
		return err
	}
	if err := access.RequireOwner(person); err != nil {
		return accessError(err)
	}
	id, err := pathID(r, errUserNotFound)
	if err != nil {
		return err
	}
	fields, err := decodeObject(w, r, "display_name", "is_owner", "disabled")
	if err != nil {
		return err
	}
	var ch people.UserChange
	if err := takeOptional(fields, "display_name", &ch.DisplayName); err != nil {
		return err
	}
	if err := takeOptional(fields, "is_owner", &ch.IsOwner); err != nil {
		return err
	}
	if err := takeOptional(fields, "disabled", &ch.Disabled); err != nil {
		return err
	}
	u, err := s.people.UpdateUser(r.Context(), id, ch)
	if err != nil {
		return peopleError(err)
	}
	writeJSON(w, http.StatusOK, u)
	return nil
}

// seenProjects is the set of projects person has a role in, or nil for an
// owner, who has one in every project.
func (s *Server) seenProjects(ctx context.Context, person access.Person) (map[int64]bool, error) {
	if person.Owner() {
		return nil, nil
	}
	roles, err := s.access.Projects(ctx, person)
	if err != nil {
		return nil, err
	}
	seen := make(map[int64]bool, len(roles))
	for id := range roles {
		seen[id] = true
	}
	return seen, nil
}

type groupList struct {
	Groups []people.Group `json:"groups"`
}

func (s *Server) listGroups(w http.ResponseWriter, r *http.Request) error {
	person, r, err := s.actingWithPeople(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	if err := s.access.RequireAdminSomewhere(ctx, person); err != nil {
		return accessError(err)
	}
	var f people.GroupFilter
	if q := r.URL.Query(); q.Has("project_id") {
		id, err := parseID(q.Get("project_id"), validationError("project_id", "project_id must be the id of a project, a whole number from 1."))
		if err != nil {
			return err
		}
		role, err := s.access.Role(ctx, person, id)
		if err != nil {
			return err
		}
		if role == access.None {
			return errProjectNotFound
		}
		f.Project = id
	}
	if f.Seen, err = s.seenProjects(ctx, person); err != nil {
		return err
	}
	list, err := s.people.Groups(ctx, f)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, groupList{Groups: list})
	return nil
}

// groupOut is a group with its people and its projects, as GET
// /api/groups/{id}, POST and PATCH answer it.
type groupOut struct {
	people.Group
	Members []access.Person `json:"members"`
	// Projects holds only the projects the acting person has a role in.
	Projects []people.GroupRole `json:"projects"`
}

func (s *Server) groupOut(ctx context.Context, person access.Person, g people.Group) (groupOut, error) {
	members, err := s.people.Members(ctx, g.ID)
	if err != nil {
		return groupOut{}, err
	}
	roles, err := s.people.Roles(ctx, g.ID)
	if err != nil {
		return groupOut{}, err
	}
	seen, err := s.seenProjects(ctx, person)
	if err != nil {
		return groupOut{}, err
	}
	out := groupOut{Group: g, Members: members, Projects: []people.GroupRole{}}
	for _, p := range roles {
		if seen == nil || seen[p.ID] {
			out.Projects = append(out.Projects, p)
		}
	}
	return out, nil
}

func (s *Server) getGroup(w http.ResponseWriter, r *http.Request) error {
	person, r, err := s.actingWithPeople(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	if err := s.access.RequireAdminSomewhere(ctx, person); err != nil {
		return accessError(err)
	}
	id, err := pathID(r, errGroupNotFound)
	if err != nil {
		return err
	}
	g, err := s.people.Group(ctx, id)
	if err != nil {
		return peopleError(err)
	}
	seen, err := s.access.SeesGroup(ctx, person, g.Project())
	if err != nil {
		return err
	}
	if !seen {
		return errGroupNotFound
	}
	out, err := s.groupOut(ctx, person, g)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) createGroup(w http.ResponseWriter, r *http.Request) error {
	person, r, err := s.actingWithPeople(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	fields, err := decodeObject(w, r, "name", "description", "project_id")
	if err != nil {
		return err
	}
	// Who may make the group depends on its project, so that is read
	// first, and refused before anything else in the body is looked at.
	// CreateGroup asks again inside its transaction.
	var in people.NewGroup
	if raw, sent := fields["project_id"]; sent && string(raw) != "null" {
		if _, err := fields.take("project_id", &in.ProjectID); err != nil {
			return err
		}
		if in.ProjectID < 1 {
			return errProjectNotFound
		}
	}
	if err := s.access.RequireGroupKeeper(ctx, person, in.ProjectID); err != nil {
		return accessError(err)
	}
	if _, err := fields.take("name", &in.Name); err != nil {
		return err
	}
	if _, err := fields.take("description", &in.Description); err != nil {
		return err
	}
	g, err := s.people.CreateGroup(ctx, in, access.GroupKeeper(person))
	if err != nil {
		return peopleError(err)
	}
	out, err := s.groupOut(ctx, person, g)
	if err != nil {
		return err
	}
	w.Header().Set("Location", "/api/groups/"+strconv.FormatInt(g.ID, 10))
	writeJSON(w, http.StatusCreated, out)
	return nil
}

// keptGroup returns the group a call that changes it names in its path,
// once internal/access has said the acting person may change it. A
// project's own group is group_not_found for a person with no role in the
// project, as GET answers. This answer comes before the body is read; the
// write asks again inside its transaction, with access.GroupKeeper.
func (s *Server) keptGroup(r *http.Request, person access.Person) (people.Group, error) {
	id, err := pathID(r, errGroupNotFound)
	if err != nil {
		return people.Group{}, err
	}
	g, err := s.people.Group(r.Context(), id)
	if err != nil {
		return people.Group{}, peopleError(err)
	}
	if err := s.access.RequireGroupKeeper(r.Context(), person, g.Project()); err != nil {
		if errors.Is(err, access.ErrProjectNotFound) {
			return people.Group{}, errGroupNotFound
		}
		return people.Group{}, accessError(err)
	}
	return g, nil
}

func (s *Server) updateGroup(w http.ResponseWriter, r *http.Request) error {
	person, r, err := s.actingWithPeople(r)
	if err != nil {
		return err
	}
	g, err := s.keptGroup(r, person)
	if err != nil {
		return err
	}
	fields, err := decodeObject(w, r, "name", "description", "project_id")
	if err != nil {
		return err
	}
	if _, sent := fields["project_id"]; sent {
		return validationError("project_id", "A group's project cannot be changed. Make a new group in the other project instead.")
	}
	var ch people.GroupChange
	if err := takeOptional(fields, "name", &ch.Name); err != nil {
		return err
	}
	if err := takeOptional(fields, "description", &ch.Description); err != nil {
		return err
	}
	if g, err = s.people.UpdateGroup(r.Context(), g.ID, ch, access.GroupKeeper(person)); err != nil {
		return groupWriteError(err)
	}
	out, err := s.groupOut(r.Context(), person, g)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) deleteGroup(w http.ResponseWriter, r *http.Request) error {
	person, r, err := s.actingWithPeople(r)
	if err != nil {
		return err
	}
	g, err := s.keptGroup(r, person)
	if err != nil {
		return err
	}
	if err := noBody(w, r); err != nil {
		return err
	}
	if err := s.people.DeleteGroup(r.Context(), g.ID, access.GroupKeeper(person)); err != nil {
		return groupWriteError(err)
	}
	noContent(w)
	return nil
}

// groupMember reads the group and the user a call that changes who is in
// a group names, once the acting person may change the group, and returns
// the check the write makes again.
func (s *Server) groupMember(r *http.Request) (*http.Request, people.Group, int64, access.GroupCheck, error) {
	person, r, err := s.actingWithPeople(r)
	if err != nil {
		return r, people.Group{}, 0, nil, err
	}
	g, err := s.keptGroup(r, person)
	if err != nil {
		return r, people.Group{}, 0, nil, err
	}
	user, err := parseID(r.PathValue("user_id"), errUserNotFound)
	if err != nil {
		return r, people.Group{}, 0, nil, err
	}
	return r, g, user, access.GroupKeeper(person), nil
}

func (s *Server) addToGroup(w http.ResponseWriter, r *http.Request) error {
	r, g, user, allowed, err := s.groupMember(r)
	if err != nil {
		return err
	}
	if err := noBody(w, r); err != nil {
		return err
	}
	if err := s.people.AddToGroup(r.Context(), g.ID, user, allowed); err != nil {
		return groupWriteError(err)
	}
	noContent(w)
	return nil
}

func (s *Server) removeFromGroup(w http.ResponseWriter, r *http.Request) error {
	r, g, user, allowed, err := s.groupMember(r)
	if err != nil {
		return err
	}
	if err := noBody(w, r); err != nil {
		return err
	}
	if err := s.people.RemoveFromGroup(r.Context(), g.ID, user, allowed); err != nil {
		return groupWriteError(err)
	}
	noContent(w)
	return nil
}

// accessOut is a project's access object, docs/api-slice-2.md, "Access to
// a project".
type accessOut struct {
	People []access.Member       `json:"people"`
	Groups []people.ProjectGroup `json:"groups"`
}

func (s *Server) writeAccess(w http.ResponseWriter, r *http.Request, project int64) error {
	members, err := s.access.Members(r.Context(), project)
	if err != nil {
		return err
	}
	groups, err := s.people.ProjectGroups(r.Context(), project)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, accessOut{People: members, Groups: groups})
	return nil
}

func (s *Server) getAccess(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.people == nil {
		return errNoPeople
	}
	return s.writeAccess(w, r, sc.project)
}

// takeRoleAccess reads the body {"role", "may_run_protected"?} of a call that gives a role.
func takeRoleAccess(w http.ResponseWriter, r *http.Request) (access.Role, *bool, error) {
	fields, err := decodeObject(w, r, "role", "may_run_protected")
	if err != nil {
		return access.None, nil, err
	}
	var name string
	sent, err := fields.take("role", &name)
	if err != nil {
		return access.None, nil, err
	}
	if !sent {
		return access.None, nil, validationError("role", "role is required: admin, operator or viewer.")
	}
	role, ok := access.ParseRole(name)
	if !ok {
		return access.None, nil, validationError("role", "role must be admin, operator or viewer.")
	}
	var mayRunProtected *bool
	if err := takeOptional(fields, "may_run_protected", &mayRunProtected); err != nil {
		return access.None, nil, err
	}
	return role, mayRunProtected, nil
}

func (s *Server) setPersonRole(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.people == nil {
		return errNoPeople
	}
	user, err := parseID(r.PathValue("user_id"), errUserNotFound)
	if err != nil {
		return err
	}
	role, mayRunProtected, err := takeRoleAccess(w, r)
	if err != nil {
		return err
	}
	if err := s.people.SetPersonAccess(r.Context(), sc.project, user, role, mayRunProtected); err != nil {
		return peopleError(err)
	}
	return s.writeAccess(w, r, sc.project)
}

func (s *Server) removePersonRole(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.people == nil {
		return errNoPeople
	}
	user, err := parseID(r.PathValue("user_id"), errUserNotFound)
	if err != nil {
		return err
	}
	if err := noBody(w, r); err != nil {
		return err
	}
	if err := s.people.RemovePersonRole(r.Context(), sc.project, user); err != nil {
		return peopleError(err)
	}
	noContent(w)
	return nil
}

func (s *Server) setGroupRole(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.people == nil {
		return errNoPeople
	}
	group, err := parseID(r.PathValue("group_id"), errGroupNotFound)
	if err != nil {
		return err
	}
	role, mayRunProtected, err := takeRoleAccess(w, r)
	if err != nil {
		return err
	}
	if err := s.people.SetGroupAccess(r.Context(), sc.project, group, role, mayRunProtected); err != nil {
		return peopleError(err)
	}
	return s.writeAccess(w, r, sc.project)
}

func (s *Server) removeGroupRole(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.people == nil {
		return errNoPeople
	}
	group, err := parseID(r.PathValue("group_id"), errGroupNotFound)
	if err != nil {
		return err
	}
	if err := noBody(w, r); err != nil {
		return err
	}
	if err := s.people.RemoveGroupRole(r.Context(), sc.project, group); err != nil {
		return peopleError(err)
	}
	noContent(w)
	return nil
}
