package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path"
	"strconv"

	"mangest/internal/access"
	"mangest/internal/credentials"
	"mangest/internal/repos"
	"mangest/internal/tags"
	"mangest/internal/tasks"
)

func (s *Server) routeTasks() {
	s.handleProject("GET", "/tasks", access.Viewer, s.listTasks)
	s.handleProject("POST", "/tasks", access.Admin, s.createTask)
	s.handleProject("GET", "/tasks/{id}", access.Viewer, s.getTask)
	s.handleProject("PATCH", "/tasks/{id}", access.Admin, s.editTask)
	s.handleProject("POST", "/tasks/{id}/archive", access.Admin, s.archiveTask(true))
	s.handleProject("POST", "/tasks/{id}/unarchive", access.Admin, s.archiveTask(false))
	s.handleProject("GET", "/tasks/{id}/versions", access.Viewer, s.listVersions)
	s.handleProject("GET", "/tasks/{id}/versions/{version}", access.Viewer, s.getVersion)
	s.handleProject("POST", "/tasks/{id}/versions/{version}/restore", access.Admin, s.restoreVersion)
	s.handleProject("PUT", "/tasks/{id}/access", access.Admin, s.setTaskAccess)
	s.handleProject("PUT", "/tasks/{id}/pins", access.Admin, s.setTaskPins)
	s.handleProject("GET", "/tasks/{id}/file", access.Viewer, s.taskFile)
	s.handleProject("POST", "/tasks/{id}/copy", access.Admin, s.copyTask)
	s.handleProject("GET", "/repositories/{id}/playbook-draft", access.Viewer, s.playbookDraft)
}

// taskFile answers the task as a task file to download.
func (s *Server) taskFile(w http.ResponseWriter, r *http.Request, sc scope) error {
	t, err := s.projectTask(r, sc)
	if err != nil {
		return err
	}
	text, err := tasks.WriteFile(t.Definition())
	if err != nil {
		return err
	}
	h := w.Header()
	h.Set("Content-Type", "application/yaml")
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": t.Slug + ".yml"}))
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(text)
	return nil
}

type copyBody struct {
	Slug *string `json:"slug"`
	Name *string `json:"name"`
}

// copyTask makes an app task of any task's definition.
func (s *Server) copyTask(w http.ResponseWriter, r *http.Request, sc scope) error {
	t, err := s.projectTask(r, sc)
	if err != nil {
		return err
	}
	var in copyBody
	body, err := readBody(w, r)
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(body)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil {
			return decodeError(err)
		}
		if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
			return invalidJSON("The request body has more after the JSON object. Send exactly one JSON object.")
		}
	}
	slug, name := "", ""
	if in.Slug != nil {
		if *in.Slug == "" {
			return validationError("slug", "slug may not be empty. Leave it out to make one from the task's.")
		}
		slug = *in.Slug
	}
	if in.Name != nil {
		if *in.Name == "" {
			return validationError("name", "name may not be empty. Leave it out to keep the task's.")
		}
		name = *in.Name
	}
	got, err := s.tasks.Copy(r.Context(), sc.project, t.ID, slug, name)
	if err != nil {
		return taskError(err, &t)
	}
	w.Header().Set("Location", sc.base+"/tasks/"+strconv.FormatInt(got.ID, 10))
	return s.writeTask(w, r, sc, http.StatusCreated, got)
}

type taskAccessBody struct {
	RunAccess *string `json:"run_access"`
	GroupIDs  []int64 `json:"group_ids"`
}

// setTaskAccess replaces who may run a task besides the project's admins.
// It works on a file task too: access belongs to the project, not the
// file.
func (s *Server) setTaskAccess(w http.ResponseWriter, r *http.Request, sc scope) error {
	t, err := s.projectTask(r, sc)
	if err != nil {
		return err
	}
	var in taskAccessBody
	if err := decodeJSON(w, r, &in); err != nil {
		return err
	}
	if in.RunAccess == nil {
		return validationError("run_access", "run_access is missing. Send operators or groups.")
	}
	if in.GroupIDs == nil {
		return validationError("group_ids", "group_ids is missing. Send the ids of the groups that may run the task, or [].")
	}
	got, err := s.tasks.SetAccess(r.Context(), sc.project, t.ID, *in.RunAccess, in.GroupIDs)
	if err != nil {
		return taskError(err, &t)
	}
	return s.writeTask(w, r, sc, http.StatusOK, got)
}

var (
	errNoTasks      = errors.New("api: no tasks service configured")
	errTaskNotFound = &apiError{
		status:  http.StatusNotFound,
		code:    "task_not_found",
		message: "There is no task with that id in this project. List the tasks to find the one you want.",
	}
	errVersionNotFound = &apiError{
		status:  http.StatusNotFound,
		code:    "version_not_found",
		message: "The task has no version with that number. List the task's versions to find the one you want.",
	}
	errTaskArchived = &apiError{
		status:  http.StatusConflict,
		code:    "task_archived",
		message: "This task is archived. Bring it back with unarchive first, then try again.",
	}
)

// taskError turns the tasks package's errors into the contract's. Anything
// else passes through to be answered as internal_error.
func taskError(err error, t *tasks.Task) error {
	var (
		fe      *tasks.FieldError
		taken   *tasks.SlugTakenError
		changed *tasks.ChangedError
		pnf     *tasks.PlaybookNotFoundError
		groups  *tasks.GroupsNotInProjectError
	)
	switch {
	case errors.As(err, &fe):
		return validationError(fe.Field, fe.Message)
	case errors.Is(err, tasks.ErrNotFound), errors.Is(err, access.ErrTaskNotFound):
		return errTaskNotFound
	case errors.Is(err, tasks.ErrVersionNotFound):
		return errVersionNotFound
	case errors.Is(err, tasks.ErrRepositoryNotFound):
		return errRepoNotFound
	case errors.Is(err, tasks.ErrEnvironmentNotFound):
		return errEnvironmentNotFound
	case errors.Is(err, tasks.ErrArchived):
		return errTaskArchived
	case errors.Is(err, tasks.ErrFromFile):
		path := ""
		if t != nil {
			path = t.SourcePath
		}
		return &apiError{
			status:  http.StatusConflict,
			code:    "task_from_file",
			message: fmt.Sprintf("This task is read from %s in its repository, so it cannot be changed in mangest. Change the file and sync, or make an app copy of the task.", path),
			details: map[string]any{"path": path},
		}
	case errors.As(err, &taken):
		return &apiError{
			status:  http.StatusConflict,
			code:    "slug_taken",
			message: fmt.Sprintf("The project already has a task with the slug %s, perhaps archived. Choose another slug.", taken.Slug),
		}
	case errors.As(err, &changed):
		return &apiError{
			status:  http.StatusConflict,
			code:    "task_changed",
			message: fmt.Sprintf("Someone saved this task while you were editing it; it is now at version %d. Load it again, make your change, and save.", changed.Version),
			details: map[string]any{"version": changed.Version},
		}
	case errors.As(err, &pnf):
		return &apiError{
			status: http.StatusUnprocessableEntity,
			code:   "playbook_not_found",
			message: fmt.Sprintf("%q is not a playbook in the repository's scan at commit %.12s. Scan the repository to see its playbooks, then choose one of them.",
				pnf.Playbook, pnf.Commit),
		}
	case errors.As(err, &groups):
		return &apiError{
			status:  http.StatusUnprocessableEntity,
			code:    "group_not_in_project",
			message: "A task can be handed only to groups that have a role in its project. Give the group a role in the project first.",
			details: map[string]any{"group_ids": groups.IDs},
		}
	case errors.Is(err, credentials.ErrNotFound):
		return validationError("credential_id", "There is no credential with that id in this project.")
	case errors.Is(err, repos.ErrCheckoutMissing):
		return repoError(err, "")
	default:
		var (
			mismatch *credentials.KindMismatchError
			mixed    *tasks.MixedPinSourcesError
		)
		if errors.As(err, &mismatch) {
			return credentialError(err)
		}
		if errors.As(err, &mixed) {
			return &apiError{
				status:  http.StatusUnprocessableEntity,
				code:    "mixed_servers",
				message: "Those pinned server groups match both manually added servers and servers from an inventory file (or multiple inventory files). Pin groups from one source only.",
			}
		}
	}
	return err
}

// withMayRun fills in may_run for the acting person.
func (s *Server) withMayRun(ctx context.Context, sc scope, list []tasks.Task) error {
	for i := range list {
		ok, err := s.access.MayRunTask(ctx, sc.person, sc.role, sc.project, list[i].ID)
		if err != nil {
			return err
		}
		list[i].MayRun = ok
	}
	return nil
}

func (s *Server) writeTask(w http.ResponseWriter, r *http.Request, sc scope, status int, t tasks.Task) error {
	list := []tasks.Task{t}
	if err := s.withMayRun(r.Context(), sc, list); err != nil {
		return err
	}
	writeJSON(w, status, list[0])
	return nil
}

type taskListItem struct {
	*tasks.Task
	LastRun *tasks.TaskLastRun `json:"last_run"`
}

type taskList struct {
	Tasks []taskListItem `json:"tasks"`
}

func (s *Server) listTasks(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.tasks == nil {
		return errNoTasks
	}
	q := r.URL.Query()
	var f tasks.Filter
	if q.Has("archived") {
		switch q.Get("archived") {
		case "true":
			f.Archived = true
		case "false":
		default:
			return validationError("archived", "archived must be true or false.")
		}
	}
	if q.Has("repository_id") {
		id, err := strconv.ParseInt(q.Get("repository_id"), 10, 64)
		if err != nil || id < 1 {
			return validationError("repository_id", "repository_id must be an id, a whole number above 0.")
		}
		f.RepositoryID = id
	}
	tagged, narrow, err := s.tagFilter(r.Context(), r, sc, tags.KindTask)
	if err != nil {
		return err
	}
	list, err := s.tasks.List(r.Context(), sc.project, f)
	if err != nil {
		return err
	}
	if narrow {
		list = keepTasks(list, tagged)
	}
	if err := s.withMayRun(r.Context(), sc, list); err != nil {
		return err
	}
	items := make([]taskListItem, len(list))
	for i := range list {
		items[i] = taskListItem{Task: &list[i], LastRun: list[i].LastRun}
	}
	writeJSON(w, http.StatusOK, taskList{Tasks: items})
	return nil
}

// fieldBody is a form field as a request sends it.
type fieldBody struct {
	Variable       string            `json:"variable"`
	Label          string            `json:"label"`
	Kind           string            `json:"kind"`
	Default        json.RawMessage   `json:"default"`
	Choices        []json.RawMessage `json:"choices"`
	Help           string            `json:"help"`
	Required       bool              `json:"required"`
	CredentialKind string            `json:"credential_kind"`
	CredentialID   *int64            `json:"credential_id"`
}

// formFields reads the fields of a request, numbers kept as written.
func formFields(in []fieldBody) ([]tasks.Field, error) {
	out := make([]tasks.Field, len(in))
	for i, f := range in {
		tf := tasks.Field{
			Variable:       f.Variable,
			Label:          f.Label,
			Kind:           f.Kind,
			Help:           f.Help,
			Required:       f.Required,
			Choices:        []any{},
			CredentialKind: f.CredentialKind,
			CredentialID:   f.CredentialID,
		}
		if len(f.Default) > 0 {
			if err := decodeValue(f.Default, &tf.Default); err != nil {
				return nil, validationError(fmt.Sprintf("fields.%d.default", i), "default must be a text, a number, true, false or null.")
			}
		}
		for _, c := range f.Choices {
			var v any
			if err := decodeValue(c, &v); err != nil {
				return nil, validationError(fmt.Sprintf("fields.%d.choices", i), "Each choice must be a text or a number.")
			}
			tf.Choices = append(tf.Choices, v)
		}
		out[i] = tf
	}
	return out, nil
}

// decodeValue reads a JSON value with numbers kept as written.
func decodeValue(raw json.RawMessage, into any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	return dec.Decode(into)
}

type createTaskBody struct {
	RepositoryID   *int64      `json:"repository_id"`
	Playbook       *string     `json:"playbook"`
	Slug           *string     `json:"slug"`
	Name           *string     `json:"name"`
	Summary        string      `json:"summary"`
	Guidance       string      `json:"guidance"`
	ChangesServers *bool       `json:"changes_servers"`
	TimeoutSeconds *int        `json:"timeout_seconds"`
	Fields         []fieldBody `json:"fields"`
	Note           string      `json:"note"`
}

func (s *Server) createTask(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.tasks == nil {
		return errNoTasks
	}
	var in createTaskBody
	if err := decodeJSON(w, r, &in); err != nil {
		return err
	}
	switch {
	case in.RepositoryID == nil:
		return validationError("repository_id", "repository_id is missing. Give the id of the repository that holds the playbook.")
	case *in.RepositoryID < 1:
		return validationError("repository_id", "repository_id must be a repository's id, a whole number above 0.")
	case in.Playbook == nil || *in.Playbook == "":
		return validationError("playbook", "playbook is missing. Give the path of a playbook from the repository's scan.")
	case in.Name == nil:
		return validationError("name", "name is missing. Give the task a name.")
	}
	fields, err := formFields(in.Fields)
	if err != nil {
		return err
	}
	d := tasks.Definition{Playbook: *in.Playbook, Name: *in.Name, Summary: in.Summary, Guidance: in.Guidance,
		ChangesServers: true, TimeoutSeconds: tasks.DefaultTimeout, Fields: fields}
	if in.ChangesServers != nil {
		d.ChangesServers = *in.ChangesServers
	}
	if in.TimeoutSeconds != nil {
		d.TimeoutSeconds = *in.TimeoutSeconds
	}
	input := tasks.Input{RepositoryID: *in.RepositoryID, Definition: d, Note: in.Note}
	if in.Slug != nil {
		input.Slug = *in.Slug
	}
	t, err := s.tasks.Create(r.Context(), sc.project, input, in.Slug != nil)
	if err != nil {
		return taskError(err, nil)
	}
	w.Header().Set("Location", sc.base+"/tasks/"+strconv.FormatInt(t.ID, 10))
	return s.writeTask(w, r, sc, http.StatusCreated, t)
}

// projectTask reads {id} and returns that task of the call's project.
func (s *Server) projectTask(r *http.Request, sc scope) (tasks.Task, error) {
	if s.tasks == nil {
		return tasks.Task{}, errNoTasks
	}
	id, err := pathID(r, errTaskNotFound)
	if err != nil {
		return tasks.Task{}, err
	}
	t, err := s.tasks.Get(r.Context(), sc.project, id)
	if err != nil {
		return tasks.Task{}, taskError(err, nil)
	}
	return t, nil
}

func (s *Server) getTask(w http.ResponseWriter, r *http.Request, sc scope) error {
	t, err := s.projectTask(r, sc)
	if err != nil {
		return err
	}
	return s.writeTask(w, r, sc, http.StatusOK, t)
}

type editTaskBody struct {
	BaseVersion    *int         `json:"base_version"`
	Playbook       *string      `json:"playbook"`
	Name           *string      `json:"name"`
	Summary        *string      `json:"summary"`
	Guidance       *string      `json:"guidance"`
	ChangesServers *bool        `json:"changes_servers"`
	TimeoutSeconds *int         `json:"timeout_seconds"`
	Fields         *[]fieldBody `json:"fields"`
	Note           string       `json:"note"`
}

func (s *Server) editTask(w http.ResponseWriter, r *http.Request, sc scope) error {
	t, err := s.projectTask(r, sc)
	if err != nil {
		return err
	}
	if t.Origin == tasks.OriginFile {
		return taskError(tasks.ErrFromFile, &t)
	}
	var in editTaskBody
	if err := decodeJSON(w, r, &in); err != nil {
		return err
	}
	if in.BaseVersion == nil {
		return validationError("base_version", "base_version is missing. Send the version the edit started from.")
	}
	ch := tasks.Change{BaseVersion: *in.BaseVersion, Playbook: in.Playbook, Name: in.Name, Summary: in.Summary,
		Guidance: in.Guidance, ChangesServers: in.ChangesServers, TimeoutSeconds: in.TimeoutSeconds, Note: in.Note}
	if in.Fields != nil {
		fields, err := formFields(*in.Fields)
		if err != nil {
			return err
		}
		ch.Fields = &fields
	}
	edited, err := s.tasks.Edit(r.Context(), sc.project, t.ID, ch)
	if err != nil {
		return taskError(err, &t)
	}
	if edited.Version != t.Version {
		s.reaskStale(r.Context(), sc.project)
	}
	return s.writeTask(w, r, sc, http.StatusOK, edited)
}

func (s *Server) archiveTask(archived bool) scopedFunc {
	return func(w http.ResponseWriter, r *http.Request, sc scope) error {
		t, err := s.projectTask(r, sc)
		if err != nil {
			return err
		}
		if err := noBody(w, r); err != nil {
			return err
		}
		if t.Origin == tasks.OriginFile {
			return taskError(tasks.ErrFromFile, &t)
		}
		got, err := s.tasks.SetArchived(r.Context(), sc.project, t.ID, archived)
		if err != nil {
			return taskError(err, &t)
		}
		return s.writeTask(w, r, sc, http.StatusOK, got)
	}
}

type versionList struct {
	Versions []tasks.Version `json:"versions"`
}

func (s *Server) listVersions(w http.ResponseWriter, r *http.Request, sc scope) error {
	t, err := s.projectTask(r, sc)
	if err != nil {
		return err
	}
	list, err := s.tasks.Versions(r.Context(), sc.project, t.ID)
	if err != nil {
		return taskError(err, &t)
	}
	writeJSON(w, http.StatusOK, versionList{Versions: list})
	return nil
}

// pathVersion reads {version}: a whole number from 1, or version_not_found.
func pathVersion(r *http.Request) (int, error) {
	text := r.PathValue("version")
	n, err := strconv.Atoi(text)
	if err != nil || n < 1 || strconv.Itoa(n) != text {
		return 0, errVersionNotFound
	}
	return n, nil
}

func (s *Server) getVersion(w http.ResponseWriter, r *http.Request, sc scope) error {
	t, err := s.projectTask(r, sc)
	if err != nil {
		return err
	}
	n, err := pathVersion(r)
	if err != nil {
		return err
	}
	v, err := s.tasks.VersionDetail(r.Context(), sc.project, t.ID, n)
	if err != nil {
		return taskError(err, &t)
	}
	writeJSON(w, http.StatusOK, v)
	return nil
}

type restoreBody struct {
	BaseVersion *int `json:"base_version"`
}

func (s *Server) restoreVersion(w http.ResponseWriter, r *http.Request, sc scope) error {
	t, err := s.projectTask(r, sc)
	if err != nil {
		return err
	}
	n, err := pathVersion(r)
	if err != nil {
		return err
	}
	if t.Origin == tasks.OriginFile {
		return taskError(tasks.ErrFromFile, &t)
	}
	var in restoreBody
	body, err := readBody(w, r)
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(body)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil {
			return decodeError(err)
		}
		if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
			return invalidJSON("The request body has more after the JSON object. Send exactly one JSON object.")
		}
	}
	got, err := s.tasks.Restore(r.Context(), sc.project, t.ID, n, in.BaseVersion)
	if err != nil {
		return taskError(err, &t)
	}
	if got.Version != t.Version {
		s.reaskStale(r.Context(), sc.project)
	}
	return s.writeTask(w, r, sc, http.StatusOK, got)
}

type pinsBody struct {
	Pins []tasks.PinInput `json:"pins"`
}

func (s *Server) setTaskPins(w http.ResponseWriter, r *http.Request, sc scope) error {
	t, err := s.projectTask(r, sc)
	if err != nil {
		return err
	}
	var in pinsBody
	if err := decodeJSON(w, r, &in); err != nil {
		return err
	}
	if in.Pins == nil {
		return validationError("pins", "pins is required. Send the list of pinned server groups, or [] to clear them.")
	}
	updated, err := s.tasks.SetPins(r.Context(), sc.project, t.ID, in.Pins)
	if err != nil {
		return taskError(err, &t)
	}
	return s.writeTask(w, r, sc, http.StatusOK, updated)
}

// reaskStale replaces the pending requests of the project's schedules that
// a new task version made stale (docs/api-slice-7.md, "Each start",
// step 3). The new version is saved by then, so a failure here does not
// undo it: it is written to the log, and the request can still be
// refused and asked again by hand.
func (s *Server) reaskStale(ctx context.Context, project int64) {
	if s.schedules == nil {
		return
	}
	if err := s.schedules.ReaskStale(context.WithoutCancel(ctx), project); err != nil {
		s.log.Warn("could not ask again for schedules whose task changed", "project", project, "error", err)
	}
}

// afterTaskSync works out the playbook_status of repository id's tasks
// again at sc, the scan of the commit just synced.
func (s *Server) afterTaskSync(ctx context.Context, id int64, sc repos.Scan) error {
	if s.tasks == nil {
		return nil
	}
	return s.tasks.AfterSync(context.WithoutCancel(ctx), id, sc)
}

const maxDraftFileBytes = 256 << 10

func (s *Server) playbookDraft(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.tasks == nil {
		return errNoTasks
	}
	repo, err := s.projectRepo(r, sc)
	if err != nil {
		return err
	}
	pb := r.URL.Query().Get("playbook")
	if pb == "" || !tasks.CheckPlaybookPath(pb) {
		return validationError("playbook", "playbook must be a relative path inside the repository.")
	}
	scan, err := s.repos.Scan(r.Context(), repo.ID)
	if err != nil {
		return repoError(err, "")
	}
	if tasks.PlaybookStatus(scan, pb) != tasks.PlaybookPresent {
		return &apiError{
			status: http.StatusUnprocessableEntity,
			code:   "playbook_not_found",
			message: fmt.Sprintf("%q is not a playbook in the repository's scan at commit %.12s. Scan the repository to see its playbooks, then choose one of them.",
				pb, scan.Commit),
		}
	}
	f, err := s.repos.ReadFile(r.Context(), repo.ID, scan.Commit, pb, maxDraftFileBytes)
	if err != nil {
		return repoError(err, "")
	}
	if !f.Regular || f.Size > maxDraftFileBytes {
		return &apiError{
			status:  http.StatusUnprocessableEntity,
			code:    "playbook_not_found",
			message: fmt.Sprintf("%q could not be read from repository at commit %.12s.", pb, scan.Commit),
		}
	}
	pbDir := path.Dir(pb)
	readRoleSpec := func(roleName string) ([]byte, bool) {
		var candidates []string
		if pbDir != "." && pbDir != "" {
			candidates = append(candidates, path.Join(pbDir, "roles", roleName, "meta", "argument_specs.yml"))
		}
		candidates = append(candidates, path.Join("roles", roleName, "meta", "argument_specs.yml"))
		for _, candidate := range candidates {
			rf, rerr := s.repos.ReadFile(r.Context(), repo.ID, scan.Commit, candidate, maxDraftFileBytes)
			if rerr == nil && rf.Regular && rf.Size <= maxDraftFileBytes && len(rf.Content) > 0 {
				return rf.Content, true
			}
		}
		return nil, false
	}
	draft, err := tasks.DraftFromPlaybook(pb, scan.Commit, f.Content, readRoleSpec)
	if err != nil {
		return &apiError{
			status:  http.StatusUnprocessableEntity,
			code:    "playbook_not_found",
			message: fmt.Sprintf("%q could not be parsed at commit %.12s: %v", pb, scan.Commit, err),
		}
	}
	writeJSON(w, http.StatusOK, draft)
	return nil
}
