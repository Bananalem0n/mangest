package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"mangest/internal/access"
	"mangest/internal/approvals"
	"mangest/internal/credentials"
	"mangest/internal/revisions"
	"mangest/internal/runs"
	"mangest/internal/schedules"
	"mangest/internal/servers"
	"mangest/internal/tasks"
)

func (s *Server) routeTaskRuns() {
	// Any role reaches the call; whether the person may run this task is
	// asked of internal/access once the task is found.
	s.handleProject("POST", "/tasks/{id}/runs", access.Viewer, s.runTask)
	s.handleProject("GET", "/tasks/{id}/recent-runs", access.Viewer, s.recentRuns)
}

// taskRunBody is the body of POST …/tasks/{id}/runs.
type taskRunBody struct {
	Values           json.RawMessage `json:"values"`
	ServerIDs        []int64         `json:"server_ids"`
	DryRun           *bool           `json:"dry_run"`
	ConfirmProtected *bool           `json:"confirm_protected"`
	ShowDiff         *bool           `json:"show_diff"`
	UseLastCommit    *bool           `json:"use_last_commit"`
}

var errTaskForbidden = &apiError{
	status:  http.StatusForbidden,
	code:    "task_forbidden",
	message: "This task is not handed to you, so you cannot run it. Ask an admin of the project to hand it to a group you are in.",
}

// runTask follows docs/api-slice-3.md, "Run a task": validate the body,
// check the task, ask whether the person may run it, check the values
// against the form, then start the run as a playbook's run starts.
func (s *Server) runTask(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.tasks == nil || s.runs == nil || s.repos == nil || s.servers == nil {
		return errNoTasks
	}
	ctx := r.Context()
	tid, err := pathID(r, errTaskNotFound)
	if err != nil {
		return err
	}
	var body taskRunBody
	if err := decodeJSON(w, r, &body); err != nil {
		return err
	}
	values := map[string]any{}
	if len(body.Values) > 0 && !bytes.Equal(bytes.TrimSpace(body.Values), []byte("null")) {
		if err := decodeValue(body.Values, &values); err != nil || values == nil {
			return validationError("values", "values must be an object of the form's variables and their values.")
		}
	}
	// The run's own fields are checked as a playbook run's are; the
	// repository, playbook and arguments come from the task below.
	placeholder := int64(1)
	playbook := "-"
	v, err := runs.Input{RepositoryID: &placeholder, Playbook: &playbook, ServerIDs: body.ServerIDs, DryRun: body.DryRun,
		ConfirmProtected: body.ConfirmProtected, ShowDiff: body.ShowDiff, UseLastCommit: body.UseLastCommit}.Validate()
	if err != nil {
		return runError(err)
	}

	run, err := s.prepareAndLaunchTaskRun(ctx, sc, tid, v, values)
	if err != nil {
		return err
	}
	w.Header().Set("Location", sc.base+"/runs/"+strconv.FormatInt(run.ID, 10))
	writeJSON(w, http.StatusAccepted, run)
	return nil
}

func (s *Server) validateTaskValues(ctx context.Context, project int64, t tasks.Task, rawValues map[string]any) (json.RawMessage, map[string]int64, error) {
	values := map[string]any{}
	maps.Copy(values, rawValues)
	secretFields := map[string]int64{}
	for i, f := range t.Fields {
		if f.Kind != tasks.KindCredential {
			continue
		}
		raw, sent := values[f.Variable]
		delete(values, f.Variable)

		var credID int64
		if sent && raw != nil {
			switch v := raw.(type) {
			case json.Number:
				parsed, err := v.Int64()
				if err != nil || parsed < 1 {
					return nil, nil, validationError(fmt.Sprintf("values.%s", f.Variable), "Credential id must be a positive whole number.")
				}
				credID = parsed
			case float64:
				if v < 1 || float64(int64(v)) != v {
					return nil, nil, validationError(fmt.Sprintf("values.%s", f.Variable), "Credential id must be a positive whole number.")
				}
				credID = int64(v)
			case int64:
				if v < 1 {
					return nil, nil, validationError(fmt.Sprintf("values.%s", f.Variable), "Credential id must be a positive whole number.")
				}
				credID = v
			default:
				return nil, nil, validationError(fmt.Sprintf("values.%s", f.Variable), "Choose a saved credential id instead of passing a raw secret value.")
			}
		} else if f.CredentialID != nil && *f.CredentialID > 0 {
			credID = *f.CredentialID
		}
		if credID == 0 {
			if f.Required {
				return nil, nil, validationError(fmt.Sprintf("values.%s", f.Variable), fmt.Sprintf("%s is required. Choose a credential for %q.", f.Variable, f.Label))
			}
			continue
		}
		if s.credentials == nil {
			return nil, nil, errNoCredentials
		}
		if _, err := s.credentials.ValidateRef(ctx, project, credID, f.CredentialKind); err != nil {
			var mismatch *credentials.KindMismatchError
			if errors.Is(err, credentials.ErrNotFound) {
				errField := fmt.Sprintf("fields.%d.credential_id", i)
				if sent && raw != nil {
					errField = fmt.Sprintf("values.%s", f.Variable)
				}
				return nil, nil, validationError(errField, "There is no credential with that id in this project.")
			}
			if errors.As(err, &mismatch) {
				return nil, nil, credentialError(err)
			}
			return nil, nil, err
		}
		secretFields[f.Variable] = credID
	}
	args, ferr := t.Definition().Arguments(values)
	if ferr != nil {
		return nil, nil, validationError(ferr.Field, ferr.Message)
	}
	argsJSON, err := json.Marshal(args)
	if err != nil {
		return nil, nil, fmt.Errorf("encode the task's arguments: %w", err)
	}
	return argsJSON, secretFields, nil
}

func (s *Server) prepareAndLaunchTaskRun(ctx context.Context, sc scope, tid int64, v runs.Valid, values map[string]any) (runs.Run, error) {
	return s.prepareAndLaunchTaskRunWithGate(ctx, sc, tid, v, values, nil)
}

// prepareAndLaunchTaskRunWithGate starts a run of task tid. approved is the
// task version a second person approved, or nil: with it, the approval
// check is passed, and the run starts only if the task is still that
// version, checked when the task is read and again while the repository is
// pinned for the run; otherwise it is task_changed.
func (s *Server) prepareAndLaunchTaskRunWithGate(ctx context.Context, sc scope, tid int64, v runs.Valid, values map[string]any, approved *int64) (runs.Run, error) {
	bypassApproval := approved != nil
	t, err := s.tasks.Get(ctx, sc.project, tid)
	if err != nil {
		return runs.Run{}, taskError(err, nil)
	}
	if approved != nil && int64(t.Version) != *approved {
		return runs.Run{}, taskChangedSinceRequest(int64(t.Version))
	}
	if t.ArchivedAt != nil {
		return runs.Run{}, errTaskArchived
	}
	if t.PlaybookStatus != tasks.PlaybookPresent {
		return runs.Run{}, &apiError{
			status:  http.StatusConflict,
			code:    "task_playbook_missing",
			message: fmt.Sprintf("The task's playbook %s is %s in its repository, so the task cannot run. Fix the playbook and sync, or change the task.", t.Playbook, t.PlaybookStatus),
			details: map[string]any{"playbook_status": t.PlaybookStatus},
		}
	}
	may, err := s.access.MayRunTask(ctx, sc.person, sc.role, sc.project, t.ID)
	if err != nil {
		return runs.Run{}, taskError(err, &t)
	}
	if !may {
		return runs.Run{}, errTaskForbidden
	}
	if err := s.checkTaskProtectedAccess(ctx, sc, t.ID, v.ServerIDs); err != nil {
		return runs.Run{}, err
	}
	argsJSON, secretFields, err := s.validateTaskValues(ctx, sc.project, t, values)
	if err != nil {
		return runs.Run{}, err
	}
	// D7, D11: changes_servers plays no part here; in a require_approval
	// environment every run needs a second person, a dry run too.
	if !bypassApproval && s.approvals != nil {
		envNames, err := s.approvals.RequiredEnvironments(ctx, sc.project, v.ServerIDs)
		if err != nil {
			return runs.Run{}, err
		}
		if len(envNames) > 0 {
			// A dry run never needed the tick; the request is its stop.
			if !v.DryRun && !v.ConfirmProtected {
				return runs.Run{}, &apiError{
					status:  http.StatusUnprocessableEntity,
					code:    "confirmation_needed",
					message: fmt.Sprintf("This run would change servers in the protected environment %s. Check the servers, then start the run again with confirm_protected set to true.", strings.Join(envNames, ", ")),
					details: map[string]any{"environments": envNames},
				}
			}
			// docs/api-execution.md, 4: the request binds the revision of
			// the last complete sync, captured before it is recorded.
			bound, err := s.captureRequest(ctx, revisions.Input{ProjectID: sc.project, TaskID: t.ID, TaskVersion: int64(t.Version),
				RepositoryID: t.RepositoryID, ServerIDs: v.ServerIDs, Values: values, DryRun: v.DryRun, ShowDiff: v.ShowDiff,
				ValueCredentials: credentialIDs(secretFields)})
			if err != nil {
				return runs.Run{}, err
			}
			app, err := s.approvals.Create(ctx, sc.project, approvals.Input{
				Kind:          approvals.KindRun,
				TaskID:        t.ID,
				TaskVersion:   int64(t.Version),
				ServerIDs:     v.ServerIDs,
				Values:        values,
				DryRun:        v.DryRun,
				ShowDiff:      v.ShowDiff,
				UseLastCommit: v.UseLastCommit,
				RequestedBy:   sc.person.ID,
				RequesterName: sc.person.DisplayName,
				Bound:         bound,
			})
			if err != nil {
				return runs.Run{}, revisionError(err)
			}
			return runs.Run{}, approvalRequiredError(app.ID, envNames, v.DryRun)
		}
	}
	v.RepositoryID, v.Playbook, v.Arguments, v.TimeoutSeconds = t.RepositoryID, t.Playbook, argsJSON, t.TimeoutSeconds
	return s.launchPlaybook(ctx, sc, v, &taskRun{id: t.ID, version: int64(t.Version), name: t.Name, changesServers: t.ChangesServers, secretFields: secretFields, pinned: bypassApproval})
}

// ExecuteScheduledRun starts one due start of sch as the person it runs as,
// its maker (Q3), through the same function a person's run goes through
// (docs/api-slice-7.md, "Each start", steps 2 to 4). When that person may
// no longer start it, the schedule pauses (*schedules.PauseError); when it
// waits for approval, the start is skipped (*schedules.SkipError). It never
// runs as anyone else.
func (s *Server) ExecuteScheduledRun(ctx context.Context, sch schedules.Schedule) (int64, error) {
	if s.access == nil || s.tasks == nil || s.runs == nil || s.repos == nil || s.servers == nil {
		return 0, errNoTasks
	}
	// The schedule and its approval as they are now, not as the look that
	// found it due read them before starting the schedules ahead of it.
	fresh, err := s.schedules.Get(ctx, sch.ProjectID, sch.ID)
	if err != nil {
		return 0, err
	}
	sch = fresh
	if sch.RunAsUserID == nil {
		return 0, &schedules.PauseError{Reason: schedules.NoMakerReason}
	}
	if !sch.Enabled {
		// Turned off since the look that found it due: not a skip, and not
		// recorded (docs/api-slice-7.md, "Each start").
		return 0, schedules.ErrTurnedOff
	}
	// Before startBound's holds and review requests.
	if err := s.projectStopped(ctx, sch.ProjectID); err != nil {
		return s.scheduledRunResult(runs.Run{}, err, access.Person{})
	}
	person, err := s.access.Person(ctx, *sch.RunAsUserID)
	if errors.Is(err, access.ErrNoPerson) {
		return 0, &schedules.PauseError{Reason: schedules.NoMakerReason}
	}
	if err != nil {
		return 0, fmt.Errorf("schedule %d: the person it runs as: %w", sch.ID, err)
	}
	if person.Disabled {
		return 0, &schedules.PauseError{Reason: fmt.Sprintf("Paused because the account of %s, whom this schedule runs as, is disabled.", person.DisplayName)}
	}
	role, err := s.access.Role(ctx, person, sch.ProjectID)
	if err != nil {
		return 0, err
	}
	if role == access.None {
		return 0, &schedules.PauseError{Reason: fmt.Sprintf("Paused because %s, whom this schedule runs as, no longer has a role in this project.", person.DisplayName)}
	}
	placeholder := int64(1)
	playbook := "-"
	confirm := true
	v, err := runs.Input{
		RepositoryID:     &placeholder,
		Playbook:         &playbook,
		ServerIDs:        sch.ServerIDs,
		DryRun:           &sch.DryRun,
		ConfirmProtected: &confirm,
		ShowDiff:         &sch.ShowDiff,
		UseLastCommit:    &sch.UseLastCommit,
	}.Validate()
	if err != nil {
		return 0, err
	}
	sc := scope{
		project: sch.ProjectID,
		person:  person,
		role:    role,
		base:    fmt.Sprintf("/api/projects/%d", sch.ProjectID),
	}
	// Whatever starts below is this schedule's start, run as person.
	ctx = withProvenance(ctx, scheduleProvenance(sch))
	// Step 2 checks every right of the person it runs as before step 3 may
	// ask a second person for anything.
	may, err := s.access.MayRunTask(ctx, person, role, sch.ProjectID, sch.TaskID)
	if err != nil {
		return 0, err
	}
	if !may {
		return 0, lostTaskRight(person)
	}
	if err := s.checkTaskProtectedAccess(ctx, sc, sch.TaskID, sch.ServerIDs); errors.Is(err, errEnvironmentForbidden) {
		return 0, lostProtectedRight(person)
	} else if err != nil {
		var ae *apiError
		if errors.As(err, &ae) && ae.code == "policy_denied" {
			return 0, &schedules.PauseError{Reason: "Paused by project execution policy."}
		}
		return 0, err
	}
	var run runs.Run
	if s.approvals != nil {
		envNames, err := s.approvals.RequiredEnvironments(ctx, sch.ProjectID, sch.ServerIDs)
		if err != nil {
			return 0, err
		}
		if len(envNames) > 0 {
			// docs/api-execution.md, 6.2: a start that needs approval runs
			// the revision in force, or nothing.
			run, err = s.startBound(ctx, sc, sch)
			return s.scheduledRunResult(run, err, person)
		}
		if sch.InForceID() != 0 {
			// H5: the schedule no longer needs approval; its revision is
			// cleared, never to be revived.
			if err := s.schedules.SweepNotNeeded(ctx, sch.ProjectID); err != nil {
				return 0, err
			}
		}
	}
	run, err = s.prepareAndLaunchTaskRunWithGate(ctx, sc, sch.TaskID, v, sch.Values, nil)
	return s.scheduledRunResult(run, err, person)
}

// startBound is one start of sch, which needs approval, under its revision
// in force (docs/api-execution.md, 6.2).
func (s *Server) startBound(ctx context.Context, sc scope, sch schedules.Schedule) (runs.Run, error) {
	person := sc.person
	// docs/api-execution.md, 13: how the last start of the revision in
	// force ended decides what runs now, so it is taken into account first.
	if err := s.schedules.ApplyOutcomes(ctx, sch.ProjectID, sch.ID); err != nil {
		return runs.Run{}, err
	}
	fresh, err := s.schedules.Get(ctx, sch.ProjectID, sch.ID)
	if err != nil {
		return runs.Run{}, err
	}
	sch = fresh
	inForce := sch.InForceID()
	hold := func(reason, why string) (runs.Run, error) {
		if err := s.schedules.Hold(ctx, sch.ProjectID, sch.ID, reason, person.ID, person.DisplayName); err != nil {
			s.log.Warn("a held schedule's fresh request could not be made", "schedule", sch.ID, "error", err)
		}
		return runs.Run{}, &schedules.SkipError{Reason: why}
	}
	holdForRecovery := func(reason string) (runs.Run, error) {
		if err := s.schedules.HoldFor(ctx, sch.ProjectID, sch.ID, reason); err != nil {
			return runs.Run{}, err
		}
		return runs.Run{}, &schedules.SkipError{Reason: "This start was skipped. " + schedules.HoldMessages[reason]}
	}
	if schedules.RecoveryHold(sch.HoldReason) {
		// Held for recovery: no start asks for anything by itself; an admin
		// asks for a fresh review once the servers are checked.
		return runs.Run{}, &schedules.SkipError{Reason: "This start was skipped. " + sch.HoldMessage}
	}
	if inForce == 0 || sch.HoldReason != "" {
		return hold(schedules.HoldAwaiting, "This start was skipped because the schedule waits for a second person to approve it.")
	}
	app, err := s.approvals.Get(ctx, sch.ProjectID, inForce)
	if err != nil {
		return runs.Run{}, err
	}
	// B1: the start's servers, values and switches are the approval row's;
	// a schedule row that says otherwise holds.
	if !sameRunInputs(sch, app) {
		return hold(schedules.HoldInputsChanged, "This start was skipped because the schedule's servers, values or switches differ from what was approved; it waits for a second person to approve it again.")
	}
	l, err := s.approvals.ClaimScheduleStart(ctx, sch.ProjectID, sch.ID, inForce)
	var de *revisions.DriftError
	var np *approvals.NotPendingError
	switch {
	case errors.As(err, &de):
		return hold(schedules.HoldInputsChanged, "This start was skipped because a server, login, credential or setting it runs with changed after it was approved; it waits for a second person to approve it again.")
	case errors.Is(err, revisions.ErrUnavailable), errors.Is(err, approvals.ErrUnbound):
		return hold(schedules.HoldUnavailable, "This start was skipped because mangest's copy of the approved files is gone; it waits for a fresh review.")
	case errors.Is(err, approvals.ErrScheduleChanged):
		return runs.Run{}, schedules.ErrTurnedOff
	case errors.As(err, &np) && np.Status == approvals.StatusRevoked:
		// Revoked meanwhile: the revocation holds the schedule itself.
		return runs.Run{}, &schedules.SkipError{Reason: "This start was skipped because the approval it ran under was revoked."}
	case errors.As(err, &np):
		return hold(schedules.HoldAwaiting, "This start was skipped because the approval it ran under is no longer in force.")
	case errors.Is(err, approvals.ErrIndependentReviewRequired):
		return holdForRecovery(schedules.HoldIndependent)
	case errors.Is(err, approvals.ErrOutcomePending):
		return runs.Run{}, &schedules.SkipError{Reason: "This start was skipped because the newly approved revision's previous start is still running, or its end is still being recorded; its outcome decides what runs next."}
	case err != nil:
		return runs.Run{}, err
	}
	if sch.NewerContent {
		// Newer content waits for review: by default the
		// revision in force runs; an environment that says suspend skips
		// the start instead. Either way a candidate is asked for.
		suspend, err := s.approvals.Suspends(ctx, sch.ProjectID, l.Approval.ServerIDs)
		if err != nil {
			s.approvals.EndLaunch(ctx, l.Claim)
			return runs.Run{}, err
		}
		if err := s.schedules.EnsureCandidate(ctx, sch.ProjectID, sch.ID, person.ID, person.DisplayName); err != nil {
			s.log.Warn("could not ask for review of a schedule's newer content", "schedule", sch.ID, "error", err)
		}
		if suspend {
			s.approvals.EndLaunch(ctx, l.Claim)
			return runs.Run{}, &schedules.SkipError{Reason: "This start was skipped because newer content waits for review, and this environment suspends approved schedules until it is reviewed."}
		}
	}
	return s.launchBound(ctx, sc, l)
}

// sameRunInputs reports whether the schedule's row says what approval app
// holds: servers, values and switches.
func sameRunInputs(sch schedules.Schedule, app approvals.Approval) bool {
	a, _ := json.Marshal(sch.Values)
	b, _ := json.Marshal(app.Values)
	return slices.Equal(sch.ServerIDs, app.ServerIDs) && bytes.Equal(a, b) && sch.DryRun == app.DryRun &&
		sch.ShowDiff == app.ShowDiff && sch.UseLastCommit == app.UseLastCommit
}

// scheduledRunResult maps the end of a scheduled start, as
// ExecuteScheduledRun answers it.
func (s *Server) scheduledRunResult(run runs.Run, err error, person access.Person) (int64, error) {
	if err != nil {
		var ae *apiError
		var se *schedules.SkipError
		if errors.As(err, &se) || errors.Is(err, schedules.ErrTurnedOff) {
			return 0, err
		}
		if errors.As(err, &ae) {
			// Rights lost since the check above still pause the schedule
			// (Q3); any other refusal is this start's alone.
			switch ae.code {
			case errTaskForbidden.code:
				return 0, lostTaskRight(person)
			case errEnvironmentForbidden.code:
				return 0, lostProtectedRight(person)
			case "project_stopped":
				// The stop is chosen and lifted by people: skip this start,
				// keep the schedule enabled.
				return 0, &schedules.SkipError{Reason: "This start was skipped because the project's emergency stop was on."}
			}
			return 0, errors.New(ae.message)
		}
		return 0, err
	}
	return run.ID, nil
}

func lostTaskRight(p access.Person) error {
	return &schedules.PauseError{Reason: fmt.Sprintf("Paused because %s, whom this schedule runs as, may no longer run this task.", p.DisplayName)}
}

func lostProtectedRight(p access.Person) error {
	return &schedules.PauseError{Reason: fmt.Sprintf("Paused because %s, whom this schedule runs as, may no longer run on its servers in a protected environment.", p.DisplayName)}
}

// Recent runs: docs/api-slice-3.md, "Fill the dialog from a past run".
const (
	recentWindow = 7 * 24 * time.Hour
	recentLimit  = 20
)

type droppedServer struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type recentRun struct {
	RunID          int64           `json:"run_id"`
	StartedAt      time.Time       `json:"started_at"`
	DryRun         bool            `json:"dry_run"`
	ShowDiff       bool            `json:"show_diff"`
	ServerIDs      []int64         `json:"server_ids"`
	Values         map[string]any  `json:"values"`
	DroppedServers []droppedServer `json:"dropped_servers"`
	DroppedValues  []string        `json:"dropped_values"`
}

type recentRunList struct {
	Runs []recentRun `json:"runs"`
}

func (s *Server) recentRuns(w http.ResponseWriter, r *http.Request, sc scope) error {
	t, err := s.projectTask(r, sc)
	if err != nil {
		return err
	}
	if s.runs == nil || s.servers == nil {
		return errNoRuns
	}
	ctx := r.Context()
	list, err := s.runs.List(ctx, runs.Filter{ProjectID: sc.project, TaskID: t.ID, StartedByUserID: sc.person.ID,
		Since: time.Now().Add(-recentWindow), Limit: recentLimit})
	if err != nil {
		return err
	}
	fields := map[string]bool{}
	for _, f := range t.Fields {
		fields[f.Variable] = true
	}
	out := recentRunList{Runs: []recentRun{}}
	for _, run := range list {
		names := map[int64]string{}
		for _, res := range run.Results {
			names[res.ServerID] = res.ServerName
		}
		saved := make([]droppedServer, len(run.ServerIDs))
		for i, sid := range run.ServerIDs {
			saved[i] = droppedServer{ID: sid, Name: names[sid]}
		}
		var args map[string]any
		if err := decodeValue(run.Arguments, &args); err != nil {
			return fmt.Errorf("run %d: arguments: %w", run.ID, err)
		}
		f, err := s.formFill(ctx, sc.project, saved, args, fields)
		if err != nil {
			return err
		}
		out.Runs = append(out.Runs, recentRun{RunID: run.ID, StartedAt: run.StartedAt, DryRun: run.DryRun, ShowDiff: run.ShowDiff,
			ServerIDs: f.ServerIDs, Values: f.Values, DroppedServers: f.DroppedServers, DroppedValues: f.DroppedValues})
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// fill is what a saved filling of a run form gives the form now.
type fill struct {
	ServerIDs      []int64
	Values         map[string]any
	DroppedServers []droppedServer
	DroppedValues  []string
}

// formFill splits saved servers and values, for recent-runs and presets
// alike (docs/api-slice-3.md, "Fill the dialog from a past run"): a server
// still in project and in its inventory is kept, in saved order; a deleted
// one is dropped with its saved name, one that left its file with its name
// now. A value is kept when fields has its variable; the others are
// dropped, sorted.
func (s *Server) formFill(ctx context.Context, project int64, saved []droppedServer, values map[string]any, fields map[string]bool) (fill, error) {
	f := fill{ServerIDs: []int64{}, Values: map[string]any{}, DroppedServers: []droppedServer{}, DroppedValues: []string{}}
	for _, sv := range saved {
		srv, err := s.servers.Get(ctx, project, sv.ID)
		switch {
		case errors.Is(err, servers.ErrNotFound):
			f.DroppedServers = append(f.DroppedServers, sv)
			continue
		case err != nil:
			return fill{}, err
		}
		if !srv.InInventory {
			f.DroppedServers = append(f.DroppedServers, droppedServer{ID: sv.ID, Name: srv.Name})
			continue
		}
		f.ServerIDs = append(f.ServerIDs, sv.ID)
	}
	for k, val := range values {
		if fields[k] {
			f.Values[k] = val
		} else if !slices.Contains(f.DroppedValues, k) {
			f.DroppedValues = append(f.DroppedValues, k)
		}
	}
	sort.Strings(f.DroppedValues)
	return f, nil
}
