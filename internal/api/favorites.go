package api

import (
	"context"
	"errors"
	"net/http"

	"mangest/internal/access"
	"mangest/internal/tasks"
)

// docs/api-workspace.md, "Favorites". Personal state: any role may keep
// it, and it is read and written only as the acting person.
func (s *Server) routeFavorites() {
	s.handleProject("GET", "/favorites", access.Viewer, s.getFavorites)
	s.handleProject("PUT", "/favorites", access.Viewer, s.setFavorites)
	s.handleProject("PUT", "/favorites/order", access.Viewer, s.orderFavorites)
}

var errFavoritesChanged = &apiError{
	status:  http.StatusConflict,
	code:    "favorites_changed",
	message: "Your favorites changed since this page read them. Reload the page, then order them again.",
}

const maxFavorites = 50

const maxSuggested = 3

type favoriteList struct {
	Favorites []tasks.Favorite `json:"favorites"`
}

func (s *Server) getFavorites(w http.ResponseWriter, r *http.Request, sc scope) error {
	q := r.URL.Query()
	if !q.Has("suggestions") || q.Get("suggestions") == "false" {
		return s.listFavorites(w, r, sc)
	}
	if q.Get("suggestions") != "true" {
		return validationError("suggestions", "suggestions must be true or false.")
	}
	if s.tasks == nil {
		return errNoTasks
	}
	list, err := s.tasks.Favorites(r.Context(), sc.project, sc.person.ID)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, struct {
		Favorites []tasks.Favorite   `json:"favorites"`
		Suggested []tasks.Suggestion `json:"suggested"`
	}{list, s.suggested(r.Context(), sc)})
	return nil
}

// suggested is never an error: suggestions are a convenience, so a failure
// to work them out suggests nothing rather than losing the favorites.
// ponytail: candidates are checked one by one against MayRunTask; fine for
// one person's 30 days, batch the check if a project ever has thousands.
func (s *Server) suggested(ctx context.Context, sc scope) []tasks.Suggestion {
	out := []tasks.Suggestion{}
	list, err := s.tasks.Suggestions(ctx, sc.project, sc.person.ID)
	if err != nil {
		return out
	}
	for _, g := range list {
		ok, err := s.access.MayRunTask(ctx, sc.person, sc.role, sc.project, g.ID)
		if err != nil {
			return []tasks.Suggestion{}
		}
		if ok {
			if out = append(out, g); len(out) == maxSuggested {
				break
			}
		}
	}
	return out
}

func (s *Server) listFavorites(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.tasks == nil {
		return errNoTasks
	}
	list, err := s.tasks.Favorites(r.Context(), sc.project, sc.person.ID)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, favoriteList{Favorites: list})
	return nil
}

func (s *Server) setFavorites(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.tasks == nil {
		return errNoTasks
	}
	var in struct {
		TaskIDs []int64 `json:"task_ids"`
	}
	if err := decodeJSON(w, r, &in); err != nil {
		return err
	}
	if in.TaskIDs == nil {
		return validationError("task_ids", "task_ids is missing. Send the ids of your favorite tasks in order, or [] to clear them.")
	}
	if len(in.TaskIDs) > maxFavorites {
		return validationError("task_ids", "You can keep up to 50 favorite tasks. Remove some, then save again.")
	}
	seen := map[int64]bool{}
	for _, id := range in.TaskIDs {
		if id < 1 {
			return errTaskNotFound
		}
		if seen[id] {
			return validationError("task_ids", "A task is in the list twice. Keep each task once, then save again.")
		}
		seen[id] = true
	}
	if err := s.tasks.SetFavorites(r.Context(), sc.project, sc.person.ID, in.TaskIDs); err != nil {
		return taskError(err, nil)
	}
	return s.listFavorites(w, r, sc)
}

// orderFavorites only reorders: unlike PUT /favorites it can never add or
// drop a favorite, so a stale page cannot lose one.
func (s *Server) orderFavorites(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.tasks == nil {
		return errNoTasks
	}
	var in struct {
		TaskIDs []int64 `json:"task_ids"`
	}
	if err := decodeJSON(w, r, &in); err != nil {
		return err
	}
	if in.TaskIDs == nil {
		return validationError("task_ids", "task_ids is missing. Send the ids of all your favorite tasks in the new order.")
	}
	if len(in.TaskIDs) > maxFavorites {
		return validationError("task_ids", "You can keep up to 50 favorite tasks. Remove some, then save again.")
	}
	seen := map[int64]bool{}
	for _, id := range in.TaskIDs {
		if seen[id] {
			return validationError("task_ids", "A task is in the list twice. Keep each task once, then save again.")
		}
		seen[id] = true
	}
	if err := s.tasks.ReorderFavorites(r.Context(), sc.project, sc.person.ID, in.TaskIDs); err != nil {
		if errors.Is(err, tasks.ErrFavoritesChanged) {
			return errFavoritesChanged
		}
		return err
	}
	return s.listFavorites(w, r, sc)
}
