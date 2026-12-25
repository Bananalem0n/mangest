package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"mangest/internal/access"
	"mangest/internal/repos"
	"mangest/internal/servers"
	"mangest/internal/tags"
	"mangest/internal/tasks"
)

func (s *Server) routeTags() {
	s.handleProject("GET", "/tags", access.Viewer, s.listTags)
	s.handleProject("PUT", "/servers/{id}/tags", access.Admin, s.setServerTags)
	s.handleProject("PUT", "/repositories/{id}/tags", access.Admin, s.setRepoTags)
	s.handleProject("PUT", "/tasks/{id}/tags", access.Admin, s.setTaskTags)
	s.handleProject("GET", "/repositories/{id}/playbook-notes", access.Viewer, s.listPlaybookNotes)
	s.handleProject("PUT", "/repositories/{id}/playbook-notes", access.Admin, s.setPlaybookNote)
}

var errNoTags = errors.New("api: no tags service configured")

// tagsError turns the tags package's refusals into the contract's.
func tagsError(err error) error {
	var ie *tags.InvalidError
	if errors.As(err, &ie) {
		return validationError(ie.Field, ie.Message)
	}
	return err
}

type tagEntries struct {
	Tags []tags.Entry `json:"tags"`
}

// listTags answers every tag in the project, or those of one kind.
func (s *Server) listTags(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.tags == nil {
		return errNoTags
	}
	kind := ""
	if q := r.URL.Query(); q.Has("kind") {
		kind = q.Get("kind")
		if !slices.Contains([]string{tags.KindServer, tags.KindRepository, tags.KindTask, tags.KindPlaybook}, kind) {
			return validationError("kind", "kind must be server, repository, task or playbook. Leave it out for every kind.")
		}
	}
	list, err := s.tags.List(r.Context(), sc.project, kind)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, tagEntries{Tags: list})
	return nil
}

type tagsBody struct {
	Tags []tags.Tag `json:"tags"`
}

func (s *Server) readTags(w http.ResponseWriter, r *http.Request) ([]tags.Tag, error) {
	if s.tags == nil {
		return nil, errNoTags
	}
	var in tagsBody
	if err := decodeJSON(w, r, &in); err != nil {
		return nil, err
	}
	if in.Tags == nil {
		return nil, validationError("tags", "tags is missing. Send the whole list of tags, or [] to take them all off.")
	}
	return in.Tags, nil
}

func (s *Server) setTags(w http.ResponseWriter, r *http.Request, sc scope, ref tags.Ref, name string, list []tags.Tag) error {
	got, err := s.tags.Set(r.Context(), sc.project, ref, name, list)
	if err != nil {
		return tagsError(err)
	}
	writeJSON(w, http.StatusOK, tagsBody{Tags: got})
	return nil
}

func (s *Server) setServerTags(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.servers == nil {
		return errNoServers
	}
	id, err := pathID(r, errServerNotFound)
	if err != nil {
		return err
	}
	srv, err := s.servers.Get(r.Context(), sc.project, id)
	if err != nil {
		return serverError(err, "")
	}
	list, err := s.readTags(w, r)
	if err != nil {
		return err
	}
	return s.setTags(w, r, sc, tags.Ref{Kind: tags.KindServer, ID: srv.ID}, srv.Name, list)
}

func (s *Server) setRepoTags(w http.ResponseWriter, r *http.Request, sc scope) error {
	repo, err := s.projectRepo(r, sc)
	if err != nil {
		return err
	}
	list, err := s.readTags(w, r)
	if err != nil {
		return err
	}
	return s.setTags(w, r, sc, tags.Ref{Kind: tags.KindRepository, ID: repo.ID}, repo.Name, list)
}

// setTaskTags works on any task, a file task or an archived one too: tags
// belong to the project, not the task's definition, and make no version.
func (s *Server) setTaskTags(w http.ResponseWriter, r *http.Request, sc scope) error {
	t, err := s.projectTask(r, sc)
	if err != nil {
		return err
	}
	list, err := s.readTags(w, r)
	if err != nil {
		return err
	}
	return s.setTags(w, r, sc, tags.Ref{Kind: tags.KindTask, ID: t.ID}, t.Name, list)
}

type notesList struct {
	PlaybookNotes []tags.Note `json:"playbook_notes"`
}

func (s *Server) listPlaybookNotes(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.tags == nil {
		return errNoTags
	}
	repo, err := s.projectRepo(r, sc)
	if err != nil {
		return err
	}
	list, err := s.tags.Notes(r.Context(), sc.project, repo.ID)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, notesList{PlaybookNotes: list})
	return nil
}

type noteBody struct {
	Playbook    *string    `json:"playbook"`
	Description *string    `json:"description"`
	Tags        []tags.Tag `json:"tags"`
}

// setPlaybookNote replaces what people wrote about one playbook. The
// playbook must be in the repository's scan of its checkout as it is; the
// file is never written.
func (s *Server) setPlaybookNote(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.tags == nil {
		return errNoTags
	}
	repo, err := s.projectRepo(r, sc)
	if err != nil {
		return err
	}
	var in noteBody
	if err := decodeJSON(w, r, &in); err != nil {
		return err
	}
	switch {
	case in.Playbook == nil || *in.Playbook == "":
		return validationError("playbook", "playbook is missing. Send the path of a playbook in this repository, as its scan lists it.")
	case in.Description == nil:
		return validationError("description", `description is missing. Send the text, or "" for none.`)
	case in.Tags == nil:
		return validationError("tags", "tags is missing. Send the whole list of tags, or [].")
	}
	scan, err := s.repos.Scan(r.Context(), repo.ID)
	if err != nil {
		return repoError(err, "")
	}
	if !slices.ContainsFunc(scan.Playbooks, func(p repos.Playbook) bool { return p.Path == *in.Playbook }) {
		return &apiError{
			status: http.StatusUnprocessableEntity,
			code:   "playbook_not_found",
			message: fmt.Sprintf("%q is not a playbook in the repository's scan at commit %.12s. Scan the repository to see its playbooks, then choose one of them.",
				*in.Playbook, scan.Commit),
		}
	}
	note, err := s.tags.SetNote(r.Context(), sc.project, repo.ID, *in.Playbook, *in.Description, in.Tags, sc.person.ID)
	if err != nil {
		return tagsError(err)
	}
	writeJSON(w, http.StatusOK, note)
	return nil
}

// tagFilter reads ?tag= and, when it is there, the ids of the things of
// kind that carry it. ok is false when the list is not narrowed.
func (s *Server) tagFilter(ctx context.Context, r *http.Request, sc scope, kind string) (ids map[int64]bool, ok bool, err error) {
	q := r.URL.Query()
	if !q.Has("tag") {
		return nil, false, nil
	}
	f, err := tags.ParseFilter(q.Get("tag"))
	if err != nil {
		return nil, false, tagsError(err)
	}
	if s.tags == nil {
		return nil, false, errNoTags
	}
	refs, err := s.tags.Matching(ctx, sc.project, kind, f)
	if err != nil {
		return nil, false, err
	}
	ids = map[int64]bool{}
	for ref := range refs {
		ids[ref.ID] = true
	}
	return ids, true, nil
}

func keepServers(list []servers.Server, ids map[int64]bool) []servers.Server {
	return slices.DeleteFunc(list, func(x servers.Server) bool { return !ids[x.ID] })
}

func keepRepos(list []repos.Repository, ids map[int64]bool) []repos.Repository {
	return slices.DeleteFunc(list, func(x repos.Repository) bool { return !ids[x.ID] })
}

func keepTasks(list []tasks.Task, ids map[int64]bool) []tasks.Task {
	return slices.DeleteFunc(list, func(x tasks.Task) bool { return !ids[x.ID] })
}
