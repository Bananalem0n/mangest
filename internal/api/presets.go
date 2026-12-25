package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"mangest/internal/access"
	"mangest/internal/servers"
	"mangest/internal/tasks"
)

// docs/api-workspace.md, "Run presets". Personal state: any role may keep
// it, and it is read and written only as the acting person. A preset never
// starts a run, so nothing here touches how a run starts.
func (s *Server) routePresets() {
	s.handleProject("GET", "/tasks/{id}/presets", access.Viewer, s.listPresets)
	s.handleProject("POST", "/tasks/{id}/presets", access.Viewer, s.createPreset)
	s.handleProject("PUT", "/tasks/{id}/presets/{preset_id}", access.Viewer, s.replacePreset)
	s.handleProject("DELETE", "/tasks/{id}/presets/{preset_id}", access.Viewer, s.deletePreset)
}

const (
	maxPresetName    = 60
	maxPresetServers = 200
	maxPresetValues  = 16 << 10
)

var (
	errPresetNotFound = &apiError{
		status:  http.StatusNotFound,
		code:    "preset_not_found",
		message: "You have no preset with that id for this task. List your presets to find the one you want.",
	}
	errPresetNameTaken = &apiError{
		status:  http.StatusConflict,
		code:    "preset_name_taken",
		message: "You already have a preset of this task by that name. Choose another name.",
	}
)

type presetBody struct {
	Name      *string         `json:"name"`
	ServerIDs []int64         `json:"server_ids"`
	Values    json.RawMessage `json:"values"`
	DryRun    bool            `json:"dry_run"`
	ShowDiff  bool            `json:"show_diff"`
}

type presetReply struct {
	ID             int64           `json:"id"`
	Name           string          `json:"name"`
	ServerIDs      []int64         `json:"server_ids"`
	Values         map[string]any  `json:"values"`
	DryRun         bool            `json:"dry_run"`
	ShowDiff       bool            `json:"show_diff"`
	DroppedServers []droppedServer `json:"dropped_servers"`
	DroppedValues  []string        `json:"dropped_values"`
	UpdatedAt      time.Time       `json:"updated_at"`
}

// presetTask is the call's task, as the person can see it now: an
// archived one is task_not_found, as for favorites.
func (s *Server) presetTask(r *http.Request, sc scope) (tasks.Task, error) {
	t, err := s.projectTask(r, sc)
	if err != nil {
		return tasks.Task{}, err
	}
	if t.ArchivedAt != nil {
		return tasks.Task{}, errTaskNotFound
	}
	if s.servers == nil {
		return tasks.Task{}, errNoServers
	}
	return t, nil
}

// presetFields are the variables a preset may hold: the form's, but never a
// credential's.
func presetFields(t tasks.Task) map[string]bool {
	fields := map[string]bool{}
	for _, f := range t.Fields {
		if f.Kind != tasks.KindCredential {
			fields[f.Variable] = true
		}
	}
	return fields
}

func (s *Server) presetReply(r *http.Request, sc scope, t tasks.Task, p tasks.Preset) (presetReply, error) {
	saved := make([]droppedServer, len(p.Servers))
	for i, sv := range p.Servers {
		saved[i] = droppedServer{ID: sv.ID, Name: sv.Name}
	}
	f, err := s.formFill(r.Context(), sc.project, saved, p.Values, presetFields(t))
	if err != nil {
		return presetReply{}, err
	}
	return presetReply{ID: p.ID, Name: p.Name, ServerIDs: f.ServerIDs, Values: f.Values, DryRun: p.DryRun, ShowDiff: p.ShowDiff,
		DroppedServers: f.DroppedServers, DroppedValues: f.DroppedValues, UpdatedAt: p.UpdatedAt}, nil
}

func (s *Server) listPresets(w http.ResponseWriter, r *http.Request, sc scope) error {
	t, err := s.presetTask(r, sc)
	if err != nil {
		return err
	}
	list, err := s.tasks.Presets(r.Context(), sc.project, t.ID, sc.person.ID)
	if err != nil {
		return err
	}
	out := struct {
		Presets []presetReply `json:"presets"`
	}{Presets: []presetReply{}}
	for _, p := range list {
		reply, err := s.presetReply(r, sc, t, p)
		if err != nil {
			return err
		}
		out.Presets = append(out.Presets, reply)
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) createPreset(w http.ResponseWriter, r *http.Request, sc scope) error {
	t, err := s.presetTask(r, sc)
	if err != nil {
		return err
	}
	in, err := s.presetInput(w, r, sc, t)
	if err != nil {
		return err
	}
	p, err := s.tasks.CreatePreset(r.Context(), sc.project, t.ID, sc.person.ID, in)
	if err != nil {
		return presetError(err)
	}
	reply, err := s.presetReply(r, sc, t, p)
	if err != nil {
		return err
	}
	w.Header().Set("Location", fmt.Sprintf("%s/tasks/%d/presets/%d", sc.base, t.ID, p.ID))
	writeJSON(w, http.StatusCreated, reply)
	return nil
}

func (s *Server) replacePreset(w http.ResponseWriter, r *http.Request, sc scope) error {
	t, err := s.presetTask(r, sc)
	if err != nil {
		return err
	}
	pid, err := parseID(r.PathValue("preset_id"), errPresetNotFound)
	if err != nil {
		return err
	}
	in, err := s.presetInput(w, r, sc, t)
	if err != nil {
		return err
	}
	p, err := s.tasks.ReplacePreset(r.Context(), sc.project, t.ID, sc.person.ID, pid, in)
	if err != nil {
		return presetError(err)
	}
	reply, err := s.presetReply(r, sc, t, p)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, reply)
	return nil
}

func (s *Server) deletePreset(w http.ResponseWriter, r *http.Request, sc scope) error {
	t, err := s.presetTask(r, sc)
	if err != nil {
		return err
	}
	pid, err := parseID(r.PathValue("preset_id"), errPresetNotFound)
	if err != nil {
		return err
	}
	if err := s.tasks.DeletePreset(r.Context(), sc.project, t.ID, sc.person.ID, pid); err != nil {
		return presetError(err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// presetInput reads and checks the body of a create or replace, then looks
// up each server in the project to keep its name.
func (s *Server) presetInput(w http.ResponseWriter, r *http.Request, sc scope, t tasks.Task) (tasks.PresetInput, error) {
	var body presetBody
	if err := decodeJSON(w, r, &body); err != nil {
		return tasks.PresetInput{}, err
	}
	if body.Name == nil {
		return tasks.PresetInput{}, validationError("name", "name is missing. Give the preset a name.")
	}
	name := strings.TrimSpace(*body.Name)
	if name == "" || utf8.RuneCountInString(name) > maxPresetName || strings.ContainsFunc(name, unicode.IsControl) {
		return tasks.PresetInput{}, validationError("name", "name must be 1 to 60 characters on one line. Choose a shorter or plainer name.")
	}
	if body.ServerIDs == nil {
		return tasks.PresetInput{}, validationError("server_ids", "server_ids is missing. Send the ids of the servers to fill in, or [] for none.")
	}
	if len(body.ServerIDs) > maxPresetServers {
		return tasks.PresetInput{}, validationError("server_ids", "A preset can hold up to 200 servers. Remove some, then save again.")
	}
	seen := map[int64]bool{}
	for _, id := range body.ServerIDs {
		if id < 1 {
			return tasks.PresetInput{}, validationError("server_ids", "Each entry in server_ids must be a server's id, a whole number above 0.")
		}
		if seen[id] {
			return tasks.PresetInput{}, validationError("server_ids", fmt.Sprintf("server_ids lists server %d more than once. List each server once.", id))
		}
		seen[id] = true
	}
	values, err := presetValues(body.Values, presetFields(t))
	if err != nil {
		return tasks.PresetInput{}, err
	}
	in := tasks.PresetInput{Name: name, Values: values, DryRun: body.DryRun, ShowDiff: body.ShowDiff,
		Servers: make([]tasks.PresetServer, len(body.ServerIDs))}
	for i, id := range body.ServerIDs {
		srv, err := s.servers.Get(r.Context(), sc.project, id)
		if errors.Is(err, servers.ErrNotFound) {
			return tasks.PresetInput{}, serverNotFound(id)
		}
		if err != nil {
			return tasks.PresetInput{}, err
		}
		in.Servers[i] = tasks.PresetServer{ID: id, Name: srv.Name}
	}
	return in, nil
}

// presetValues checks values: an object of scalars, keyed by variables
// fields has, at most 16 KiB as JSON. Required fields and types are left to
// the run, which checks them against the task as it is then.
func presetValues(raw json.RawMessage, fields map[string]bool) (json.RawMessage, error) {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, validationError("values", "values is missing. Send the form's values to fill in, or {} for none.")
	}
	var values map[string]any
	if err := decodeValue(raw, &values); err != nil || values == nil {
		return nil, validationError("values", "values must be an object of the form's variables and their values.")
	}
	for k, v := range values {
		if !fields[k] {
			return nil, validationError("values", fmt.Sprintf("%s is not a field of this task's form that a preset can keep. Remove it; a credential is chosen when the run starts.", k))
		}
		switch v.(type) {
		case nil, string, bool, json.Number:
		default:
			return nil, validationError("values", fmt.Sprintf("The value of %s must be text, a number, true, false or null.", k))
		}
	}
	out, err := json.Marshal(values)
	if err != nil {
		return nil, fmt.Errorf("encode preset values: %w", err)
	}
	if len(out) > maxPresetValues {
		return nil, validationError("values", "The values are larger than 16 KiB. Shorten them, then save again.")
	}
	return out, nil
}

func presetError(err error) error {
	switch {
	case errors.Is(err, tasks.ErrPresetNotFound):
		return errPresetNotFound
	case errors.Is(err, tasks.ErrPresetNameTaken):
		return errPresetNameTaken
	case errors.Is(err, tasks.ErrPresetLimit):
		return validationError("presets", "You can keep up to "+strconv.Itoa(tasks.MaxPresets)+" presets of a task. Delete one, then save again.")
	}
	return err
}
