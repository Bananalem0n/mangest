package api

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"mangest/internal/approvals"
	"mangest/internal/runs"
	"mangest/internal/schedules"
)

// Run evidence (docs/api-execution.md, section 21, proposed, stage S4): who
// started a run, whom it ran as, who asked and who approved, the revision,
// the fallback, the inputs by name and what reached Ansible.

type provenanceKey struct{}

// withProvenance makes the runs started with ctx record p as why they
// started. A run started without it is a person's: the one it runs as.
func withProvenance(ctx context.Context, p runs.Provenance) context.Context {
	return context.WithValue(ctx, provenanceKey{}, p)
}

// provenanceFor is why a run sc starts with ctx starts.
func (s *Server) provenanceFor(ctx context.Context, sc scope) runs.Provenance {
	p, ok := ctx.Value(provenanceKey{}).(runs.Provenance)
	if !ok {
		p = runs.Provenance{Trigger: runs.TriggerPerson, By: &runs.Actor{UserID: sc.person.ID, Name: sc.person.DisplayName}}
	}
	p.MangestVersion = s.version
	return p
}

// scheduleProvenance is why a start of sch starts: mangest's scheduler, for
// that schedule.
func scheduleProvenance(sch schedules.Schedule) runs.Provenance {
	return runs.Provenance{Trigger: runs.TriggerSchedule, Schedule: &runs.Ref{ID: sch.ID, Name: sch.Name}}
}

// approvalProvenance is why the approved run of a request starts: the
// approver's approval.
func approvalProvenance(sc scope) runs.Provenance {
	return runs.Provenance{Trigger: runs.TriggerApproval, By: &runs.Actor{UserID: sc.person.ID, Name: sc.person.DisplayName}}
}

// approvalRecord is app as a run's evidence keeps it: who asked, who
// approved, and whether that was a second person.
func approvalRecord(app approvals.Approval) *runs.ApprovalRecord {
	r := &runs.ApprovalRecord{ID: app.ID, Kind: app.Kind, Role: app.Role, RequestedAt: app.CreatedAt.UTC(),
		RequestedBy: runs.Actor{UserID: app.RequestedBy, Name: app.RequesterName}, Independent: app.Independent}
	if app.DecidedBy != nil {
		r.ApprovedBy = &runs.Actor{UserID: *app.DecidedBy, Name: app.DeciderName}
	}
	if app.DecidedAt != nil {
		at := app.DecidedAt.UTC()
		r.ApprovedAt = &at
	}
	return r
}

// boundProvenance is why the bound run l claims starts: the caller's
// trigger, with l's approval and, for a fallback start, what it stands in
// for.
func (s *Server) boundProvenance(ctx context.Context, sc scope, l approvals.Launch) runs.Provenance {
	p := s.provenanceFor(ctx, sc)
	p.Source = runs.SourceSnapshot
	p.Approval = approvalRecord(l.Approval)
	if l.Role == approvals.RunFallback && l.ScheduleID != 0 && s.schedules != nil {
		fb := &runs.FallbackRecord{Note: schedules.FallbackNote}
		app, run, err := s.schedules.FallbackOf(ctx, sc.project, l.ScheduleID)
		if err != nil {
			// The evidence says it does not know; the start goes on.
			s.log.Warn("could not read what a fallback start stands in for", "schedule", l.ScheduleID, "error", err)
		}
		fb.InsteadOf, fb.AfterRun = app, run
		p.Approval.Fallback = fb
	}
	return p
}

type evidenceLimits struct {
	NotRecorded  []string `json:"not_recorded"`
	Reproducible string   `json:"reproducible"`
	Reproduction string   `json:"reproduction"`
	Isolation    string   `json:"isolation"`
	Note         string   `json:"note"`
}

type evidenceOut struct {
	RunID     int64           `json:"run_id"`
	Recorded  bool            `json:"recorded"`
	Manifest  json.RawMessage `json:"manifest"`
	Execution json.RawMessage `json:"execution"`
	HandedAt  *time.Time      `json:"handed_at"`
	Limits    evidenceLimits  `json:"limits"`
}

var jsonNull = json.RawMessage("null")

// runEvidence answers GET …/runs/{id}/evidence to whoever may see the run.
// What it holds is what a viewer of the project may see already (the
// servers, their environments and host keys, the credentials' names),
// never a value, a secret, a key file's path or a digest.
func (s *Server) runEvidence(w http.ResponseWriter, r *http.Request, sc scope) error {
	if s.runs == nil {
		return errNoRuns
	}
	id, err := pathID(r, errRunNotFound)
	if err != nil {
		return err
	}
	if err := s.inProjectRun(r, sc, id); err != nil {
		return err
	}
	ev, err := s.runs.Evidence(r.Context(), id)
	if err != nil {
		return runError(err)
	}
	out := evidenceOut{RunID: id, Recorded: ev.Recorded, Manifest: jsonNull, Execution: jsonNull, HandedAt: ev.HandedAt,
		Limits: evidenceLimits{NotRecorded: runs.NotRecorded, Reproducible: "partial", Reproduction: runs.ReproductionNote,
			Isolation: runs.IsolationNote}}
	if ev.Recorded {
		out.Manifest = ev.Manifest
	} else {
		out.Limits.Note = runs.LegacyNote
	}
	if ev.Execution != nil {
		out.Execution = ev.Execution
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}
