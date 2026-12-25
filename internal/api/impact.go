package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"mangest/internal/approvals"
	"mangest/internal/revisions"
	"mangest/internal/tasks"
)

// The comparison of a review, stage S3 of docs/api-execution.md (8.1, 8.2):
// the approved revision (baseline), the one asked for (candidate) and what
// is live (actual), by path, key name and target field, never by value.
// It informs the person deciding; no part of it ever grants a run or
// changes what approval needs (owner ruling 4C).

const (
	notUndoneSentence = "Approving this does not undo anything an earlier run did on the servers."
	labelNote         = "A label is a guess from paths. It never changes what approval needs: a person still approves every change."
	whyFilesGone      = "the approved revision's files are no longer kept (Git owns history), so mangest could not compare them"
	whyFilesGoneLast  = "the last approval's files are no longer kept (Git owns history), so mangest could not compare them"
	whyBaseHidden     = "you may not see the servers of the approved revision, so they are not shown beside this request"
)

type reviewSection struct {
	Kind  string                 `json:"kind"`
	Title string                 `json:"title"`
	Files []revisions.FileChange `json:"files"`
	Rows  []reviewRow            `json:"rows"`
}

// reviewRow is one setting of the task or the request, beside the
// baseline's. Values are shown only where the run form already shows them.
type reviewRow struct {
	What      string `json:"what"`
	Baseline  string `json:"baseline"`
	Candidate string `json:"candidate"`
}

type reviewComparison struct {
	Compared  bool     `json:"compared"`
	WhyNot    string   `json:"why_not"`
	Summary   string   `json:"summary"`
	Labels    []string `json:"labels"`
	LabelNote string   `json:"label_note"`
}

type reviewNewer struct {
	Commit   string     `json:"commit"`
	SyncedAt *time.Time `json:"synced_at"`
	Complete bool       `json:"complete"`
	Message  string     `json:"message"`
}

type reviewIdentity struct {
	ServerID      int64  `json:"server_id"`
	Credential    string `json:"credential"`
	Role          string `json:"role"`
	SinceBaseline string `json:"since_baseline"`
	SinceRequest  string `json:"since_request"`
}

// reviewShown is what a review shows that its fingerprint covers: all of it
// but the token, the times, the last sync and the decision, so a sync that
// changes nothing shown keeps a review good (M8).
type reviewShown struct {
	Baseline     *reviewRef             `json:"baseline"`
	Comparison   reviewComparison       `json:"comparison"`
	Sections     []reviewSection        `json:"sections"`
	Dependencies revisions.Dependencies `json:"dependencies"`
	Targets      []revisions.Target     `json:"targets"`
	Identity     []reviewIdentity       `json:"identity"`
	Unknown      []reviewUnknown        `json:"unknown"`
}

// workedOut is a review's comparison, what it was worked out from, and its
// internal fingerprint.
type workedOut struct {
	baselineID *int64
	live       *revisions.Binding
	liveKey    string
	shown      reviewShown
	key        string
}

func (w *workedOut) impact() *approvals.ReviewImpact {
	return &approvals.ReviewImpact{BaselineID: w.baselineID, LiveKey: w.liveKey, Key: w.key, Unknown: len(w.shown.Unknown)}
}

// issueReview works out the comparison of cur for sc and records a token
// with its fingerprint; it works it out again when what it compared moved
// meanwhile.
func (s *Server) issueReview(ctx context.Context, sc scope, cur approvals.Approval) (approvals.IssuedReview, *workedOut, error) {
	var err error
	for range 3 {
		var w *workedOut
		if w, err = s.workOutReview(ctx, sc, cur); err != nil {
			return approvals.IssuedReview{}, nil, err
		}
		var rv approvals.IssuedReview
		rv, err = s.approvals.IssueReview(ctx, cur, sc.person.ID, w.impact())
		if err == nil {
			return rv, w, nil
		}
		if !errors.Is(err, approvals.ErrReviewMoved) {
			return approvals.IssuedReview{}, nil, err
		}
	}
	return approvals.IssuedReview{}, nil, err
}

// impactKey is the fingerprint of the comparison sc would see of cur now,
// worked out outside any transaction for the claim to compare (S3).
func (s *Server) impactKey(ctx context.Context, sc scope, cur approvals.Approval) (string, error) {
	w, err := s.workOutReview(ctx, sc, cur)
	if err != nil {
		return "", err
	}
	return w.key, nil
}

// workOutReview compares cur with the schedule's revision in force, or,
// with none, with the schedule's last approval; and with what is live. It
// reads files outside any transaction (B3).
func (s *Server) workOutReview(ctx context.Context, sc scope, cur approvals.Approval) (*workedOut, error) {
	baseID, live, liveKey, err := s.approvals.ReviewInputs(ctx, cur)
	if err != nil {
		return nil, err
	}
	w := &workedOut{baselineID: baseID, live: live, liveKey: liveKey}
	sh := &w.shown
	sh.Sections, sh.Unknown, sh.Identity = []reviewSection{}, []reviewUnknown{}, []reviewIdentity{}
	sh.Comparison = reviewComparison{Labels: []string{}, LabelNote: labelNote}

	var base *approvals.Approval
	inForce := false
	if baseID != nil {
		if b, err := s.approvals.Get(ctx, sc.project, *baseID); err == nil {
			base, inForce = &b, true
		} else if !errors.Is(err, approvals.ErrNotFound) {
			return nil, err
		}
	} else if prev, ok, err := s.approvals.PreviousApproval(ctx, cur); err != nil {
		return nil, err
	} else if ok {
		base = &prev
	}
	baseJSON := ""
	if base != nil {
		sh.Baseline = &reviewRef{ApprovalID: base.ID, Commit: base.Commit, TaskVersion: base.TaskVersion, InForce: inForce}
		switch err := s.maySeeReview(ctx, sc, *base); {
		case err == nil:
			baseJSON = base.BindingJSON()
		case errors.Is(err, errReviewForbidden):
			sh.Unknown = append(sh.Unknown, reviewUnknown{What: "the servers of the approved revision", Why: whyBaseHidden})
		default:
			return nil, err
		}
	}

	// Task and values.
	candDef, baseDef, err := s.definitions(ctx, sc.project, cur, base)
	if err != nil {
		return nil, err
	}
	var taskRows, valueRows []reviewRow
	if base != nil {
		taskRows = taskChanges(baseDef, candDef, base, &cur)
		valueRows = valueChanges(*base, cur)
	}

	// Files.
	playbook, basePlaybook := "", ""
	if candDef != nil {
		playbook = candDef.def.Playbook
	}
	if baseDef != nil {
		basePlaybook = baseDef.def.Playbook
	}
	visible := map[string]bool{}
	for _, n := range revisions.ServerNames(cur.BindingJSON()) {
		visible[n] = true
	}
	for _, n := range revisions.ServerNames(baseJSON) {
		visible[n] = true
	}
	candDir := s.snapshotDir(ctx, first(cur.SnapshotIDs()))
	baseDir, filesGone := "", ""
	if base != nil {
		if baseDir = s.snapshotDir(ctx, first(base.SnapshotIDs())); baseDir == "" {
			filesGone = whyFilesGone
			if !inForce {
				filesGone = whyFilesGoneLast
			}
			sh.Unknown = append(sh.Unknown, reviewUnknown{What: "the files changed since the approved revision", Why: filesGone})
		}
	}
	var imp revisions.Impact
	if candDir != "" {
		imp, err = revisions.Compare(revisions.CompareInput{Base: baseDir, Candidate: candDir, Playbook: playbook, BasePlaybook: basePlaybook,
			Inventories: append(revisions.InventoryPaths(cur.BindingJSON()), revisions.InventoryPaths(baseJSON)...), VisibleHosts: visible})
		if err != nil {
			// A snapshot released while it was read, or a file mangest
			// cannot read: fail closed, as unknown, never as compared.
			s.log.Warn("a review could not compare the files", "approval", cur.ID, "error", err)
			imp = revisions.Impact{Dependencies: revisions.Dependencies{Files: []string{}, Notes: []string{}}}
			filesGone = "mangest could not read the files to compare them"
			what := "the files changed since the approved revision"
			if base == nil {
				what = "the files of this request"
			}
			sh.Unknown = append(sh.Unknown, reviewUnknown{What: what, Why: filesGone})
		}
		for _, u := range imp.Unknown {
			sh.Unknown = append(sh.Unknown, reviewUnknown(u))
		}
	} else {
		imp.Dependencies = revisions.Dependencies{Files: []string{}, Notes: []string{}}
	}
	sh.Dependencies = imp.Dependencies
	if f, u := s.compareOtherInventory(ctx, cur, base, baseJSON != "", visible); u != nil {
		sh.Unknown = append(sh.Unknown, *u)
	} else if f != nil {
		imp.Files = append(imp.Files, *f)
	}

	// Targets and identity.
	sh.Targets = revisions.CompareTargets(baseJSON, cur.BindingJSON(), live)
	if err := s.nameEnvironments(ctx, sc.project, sh.Targets); err != nil {
		return nil, err
	}
	rows := revisions.CompareIdentity(baseJSON, cur.BindingJSON(), live)
	ids := make([]int64, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	names, err := s.approvals.CredentialNames(ctx, sc.project, ids)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		sh.Identity = append(sh.Identity, reviewIdentity{ServerID: r.ServerID, Credential: names[r.ID], Role: r.Role,
			SinceBaseline: r.SinceBaseline, SinceRequest: r.SinceRequest})
	}

	// Sections, labels and the summary.
	if len(taskRows) > 0 {
		sh.Sections = append(sh.Sections, reviewSection{Kind: "task", Title: "Task", Files: []revisions.FileChange{}, Rows: taskRows})
	}
	if len(valueRows) > 0 {
		sh.Sections = append(sh.Sections, reviewSection{Kind: "values", Title: "Values and switches", Files: []revisions.FileChange{}, Rows: valueRows})
	}
	for _, k := range []struct{ class, kind, title string }{
		{revisions.ClassCode, "code", "Code"},
		{revisions.ClassVariables, "variables", "Variables"},
		{revisions.ClassConfig, "config", "Config"},
		{revisions.ClassInventory, "inventory", "Inventory"},
		{revisions.ClassTaskFile, "task_file", "Task files"},
		{revisions.ClassDocumentation, "documentation", "Documentation (a guess from paths)"},
		{revisions.ClassOther, "other", "Other files"},
	} {
		var files []revisions.FileChange
		for _, f := range imp.Files {
			if f.Class == k.class {
				files = append(files, f)
			}
		}
		if len(files) > 0 {
			sh.Sections = append(sh.Sections, reviewSection{Kind: k.kind, Title: k.title, Files: files, Rows: []reviewRow{}})
		}
	}
	sh.Comparison.Compared = imp.Compared
	if imp.Compared {
		sh.Comparison.Labels = append(sh.Comparison.Labels, imp.Labels...)
		if len(taskRows) > 0 || len(valueRows) > 0 || targetsMoved(sh.Targets) {
			// A guess about files says nothing of the rest.
			sh.Comparison.Labels = slices.DeleteFunc(sh.Comparison.Labels, func(l string) bool {
				return l == revisions.LabelDocumentationOnly || l == revisions.LabelVariablesOnly
			})
		}
		if base != nil && targetsMoved(sh.Targets) {
			sh.Comparison.Labels = append(sh.Comparison.Labels, "targets_changed")
		}
		sh.Comparison.Summary = summary(imp.Files)
	} else {
		switch {
		case candDir == "":
			sh.Comparison.WhyNot = "This request's files are no longer kept, so it cannot be approved."
		case base == nil:
			sh.Comparison.WhyNot = "Nothing was approved for this before, so there is nothing to compare with. The files the playbook reaches are listed."
		case filesGone != "":
			sh.Comparison.WhyNot = "The files were not compared: " + filesGone + "."
		default:
			sh.Comparison.WhyNot = "The files were not compared: there are too many of them."
		}
	}

	raw, err := json.Marshal(sh)
	if err != nil {
		return nil, fmt.Errorf("api: review fingerprint: %w", err)
	}
	sum := sha256.Sum256(raw)
	w.key = hex.EncodeToString(sum[:])
	return w, nil
}

func first(a, _ int64) int64 { return a }

// snapshotDir is the folder of snapshot id when it is ready, or "".
func (s *Server) snapshotDir(ctx context.Context, id int64) string {
	if id == 0 || s.revisions == nil {
		return ""
	}
	sn, err := s.revisions.Get(ctx, id)
	if err != nil || sn.State != revisions.StateReady {
		return ""
	}
	return s.revisions.Dir(sn.Token)
}

// compareOtherInventory compares the followed inventory file in another
// repository, when both revisions name the same file at different commits.
func (s *Server) compareOtherInventory(ctx context.Context, cur approvals.Approval, base *approvals.Approval, showBase bool, visible map[string]bool) (*revisions.FileChange, *reviewUnknown) {
	co := revisions.OtherOf(cur.BindingJSON())
	if base == nil || !showBase || co == nil {
		return nil, nil
	}
	bo := revisions.OtherOf(base.BindingJSON())
	if bo == nil || bo.RepositoryID != co.RepositoryID || bo.Path != co.Path || bo.Commit == co.Commit {
		return nil, nil
	}
	_, cid := cur.SnapshotIDs()
	_, bid := base.SnapshotIDs()
	cd, bd := s.snapshotDir(ctx, cid), s.snapshotDir(ctx, bid)
	what := fmt.Sprintf("the inventory file %s in another repository", co.Path)
	if cd == "" || bd == "" {
		return nil, &reviewUnknown{What: what, Why: "one of its two revisions is no longer kept, so mangest could not compare them"}
	}
	f, u := revisions.CompareInventoryFile(bd, cd, co.Path, visible)
	if u != nil {
		return nil, &reviewUnknown{What: what, Why: u.Why}
	}
	return f, nil
}

type versionDef struct {
	def     tasks.Definition
	version int
	savedBy string
}

// definitions reads the task definitions of cur's and base's versions.
func (s *Server) definitions(ctx context.Context, project int64, cur approvals.Approval, base *approvals.Approval) (*versionDef, *versionDef, error) {
	read := func(a *approvals.Approval) (*versionDef, error) {
		if a == nil || a.TaskVersion == nil || s.tasks == nil {
			return nil, nil
		}
		v, err := s.tasks.VersionDetail(ctx, project, a.TaskID, int(*a.TaskVersion))
		if errors.Is(err, tasks.ErrVersionNotFound) || errors.Is(err, tasks.ErrNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return &versionDef{def: v.Definition, version: v.Version.Version, savedBy: v.SavedBy}, nil
	}
	c, err := read(&cur)
	if err != nil {
		return nil, nil, err
	}
	b, err := read(base)
	return c, b, err
}

// taskChanges lists what changed in the task's definition. Field defaults
// are shown as the run form shows them; a credential field's only as
// changed.
func taskChanges(b, c *versionDef, base, cur *approvals.Approval) []reviewRow {
	rows := []reviewRow{}
	if b == nil || c == nil {
		if base.TaskVersion != nil && cur.TaskVersion != nil && *base.TaskVersion != *cur.TaskVersion {
			rows = append(rows, reviewRow{What: "version", Baseline: fmt.Sprint(*base.TaskVersion), Candidate: fmt.Sprint(*cur.TaskVersion)})
		}
		return rows
	}
	if b.version == c.version {
		return rows
	}
	rows = append(rows, reviewRow{What: "version", Baseline: fmt.Sprintf("%d, saved by %s", b.version, b.savedBy),
		Candidate: fmt.Sprintf("%d, saved by %s", c.version, c.savedBy)})
	add := func(what, x, y string) {
		if x != y {
			rows = append(rows, reviewRow{What: what, Baseline: x, Candidate: y})
		}
	}
	add("playbook", b.def.Playbook, c.def.Playbook)
	add("changes servers", yesNoWord(b.def.ChangesServers), yesNoWord(c.def.ChangesServers))
	add("time limit", fmt.Sprintf("%d seconds", b.def.TimeoutSeconds), fmt.Sprintf("%d seconds", c.def.TimeoutSeconds))
	for _, t := range []struct{ what, x, y string }{{"name", b.def.Name, c.def.Name}, {"summary", b.def.Summary, c.def.Summary}, {"guidance", b.def.Guidance, c.def.Guidance}} {
		if t.x != t.y {
			rows = append(rows, reviewRow{What: t.what, Baseline: "", Candidate: "changed"})
		}
	}
	was := map[string]tasks.Field{}
	for _, f := range b.def.Fields {
		was[f.Variable] = f
	}
	now := map[string]bool{}
	for _, f := range c.def.Fields {
		now[f.Variable] = true
		o, ok := was[f.Variable]
		if !ok {
			rows = append(rows, reviewRow{What: "field " + f.Variable, Baseline: "", Candidate: "added"})
			continue
		}
		add("field "+f.Variable+" kind", o.Kind, f.Kind)
		add("field "+f.Variable+" required", yesNoWord(o.Required), yesNoWord(f.Required))
		if o.Label != f.Label {
			rows = append(rows, reviewRow{What: "field " + f.Variable + " label", Baseline: o.Label, Candidate: f.Label})
		}
		od, nd := jsonWord(o.Default), jsonWord(f.Default)
		if o.Kind == tasks.KindCredential || f.Kind == tasks.KindCredential {
			od, nd = credWord(o), credWord(f)
		}
		add("field "+f.Variable+" default", od, nd)
		if jsonWord(o.Choices) != jsonWord(f.Choices) {
			rows = append(rows, reviewRow{What: "field " + f.Variable + " choices", Baseline: "", Candidate: "changed"})
		}
	}
	for _, f := range b.def.Fields {
		if !now[f.Variable] {
			rows = append(rows, reviewRow{What: "field " + f.Variable, Baseline: "", Candidate: "removed"})
		}
	}
	return rows
}

// credWord says whether a credential field names a credential by default,
// not which: that is for the run form.
func credWord(f tasks.Field) string {
	if f.CredentialID != nil {
		return fmt.Sprintf("credential %d", *f.CredentialID)
	}
	return "none"
}

// valueChanges lists the values and switches that differ, by name only.
func valueChanges(base, cur approvals.Approval) []reviewRow {
	rows := []reviewRow{}
	keys := map[string]bool{}
	for k := range base.Values {
		keys[k] = true
	}
	for k := range cur.Values {
		keys[k] = true
	}
	for _, k := range sortedNames(keys) {
		b, inB := base.Values[k]
		c, inC := cur.Values[k]
		switch {
		case !inB:
			rows = append(rows, reviewRow{What: "value " + k, Candidate: "added"})
		case !inC:
			rows = append(rows, reviewRow{What: "value " + k, Candidate: "removed"})
		case jsonWord(b) != jsonWord(c):
			rows = append(rows, reviewRow{What: "value " + k, Candidate: "changed"})
		}
	}
	if base.DryRun != cur.DryRun {
		rows = append(rows, reviewRow{What: "dry run", Baseline: yesNoWord(base.DryRun), Candidate: yesNoWord(cur.DryRun)})
	}
	if base.ShowDiff != cur.ShowDiff {
		rows = append(rows, reviewRow{What: "shows changes", Baseline: yesNoWord(base.ShowDiff), Candidate: yesNoWord(cur.ShowDiff)})
	}
	return rows
}

func sortedNames(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func yesNoWord(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func jsonWord(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return "?"
	}
	return string(raw)
}

// targetsMoved reports whether a target differs between the baseline and
// the request.
func targetsMoved(ts []revisions.Target) bool {
	for _, t := range ts {
		for _, f := range t.Flags {
			if f == revisions.FlagAdded || f == revisions.FlagNotInRequest || f == revisions.FlagSameNameEndpoint {
				return true
			}
		}
		for _, f := range t.Fields {
			if f.Baseline != "" && f.Baseline != f.Candidate {
				return true
			}
		}
	}
	return false
}

// summary counts the changed files by kind.
func summary(files []revisions.FileChange) string {
	if len(files) == 0 {
		return "No file changed since the approved revision."
	}
	count := map[string]int{}
	var order []string
	for _, f := range files {
		if count[f.Class] == 0 {
			order = append(order, f.Class)
		}
		count[f.Class]++
	}
	parts := make([]string, 0, len(order))
	for _, c := range order {
		parts = append(parts, fmt.Sprintf("%d %s", count[c], strings.ReplaceAll(c, "_", " ")))
	}
	word := "files"
	if len(files) == 1 {
		word = "file"
	}
	return fmt.Sprintf("%d %s changed since the approved revision: %s.", len(files), word, strings.Join(parts, ", "))
}
