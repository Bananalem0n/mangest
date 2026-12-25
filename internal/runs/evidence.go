package runs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"time"

	"mangest/internal/ansible"
	"mangest/internal/sandbox"
	"mangest/internal/servers"
)

// What started a run (docs/api-execution.md, section 21).
const (
	TriggerPerson   = "person"
	TriggerApproval = "approval"
	TriggerSchedule = "schedule"
)

// Where a run's files came from.
const (
	// SourceSnapshot: mangest's copy of an approved revision's files.
	SourceSnapshot = "approved_snapshot"
	// SourceSynced: mangest's checkout, synced just before the run.
	SourceSynced = "synced_checkout"
	// SourceLastCommit: mangest's checkout as it was, the sync having
	// failed (use_last_commit).
	SourceLastCommit = "last_commit"
)

// Actor is a person as the evidence names them when the run was recorded.
// The name is kept, so renaming or removing the person later does not
// rewrite it (Owner 2B: a decision and its trail stand).
type Actor struct {
	UserID int64  `json:"user_id"`
	Name   string `json:"name"`
}

// Ref names a record by id, with its name when the run was recorded.
type Ref struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// Provenance is what the caller knows of why a run starts. The runs
// service records it with the run, beside what it knows itself. Nil means
// a person started the run: the one it is started as.
type Provenance struct {
	Trigger string
	// By is the person whose action started the run: the starter, or the
	// approver of a request. Nil for a schedule's start, which mangest
	// makes.
	By       *Actor
	Schedule *Ref
	Approval *ApprovalRecord
	// Source is where the files come from; "" works it out from the
	// request (SourceSynced or SourceLastCommit).
	Source         string
	MangestVersion string
}

// ApprovalRecord is the approval a bound run started under, as it was
// when the run was recorded.
type ApprovalRecord struct {
	ID          int64      `json:"id"`
	Kind        string     `json:"kind"`
	Role        string     `json:"role"`
	RequestedBy Actor      `json:"requested_by"`
	RequestedAt time.Time  `json:"requested_at"`
	ApprovedBy  *Actor     `json:"approved_by"`
	ApprovedAt  *time.Time `json:"approved_at"`
	// Independent is false for a self-review (docs/api-execution.md, 19).
	Independent bool            `json:"independent"`
	Fallback    *FallbackRecord `json:"fallback"`
}

// FallbackRecord says why a schedule's start ran its previous verified
// revision (docs/api-execution.md, 13).
type FallbackRecord struct {
	// InsteadOf is the newer approval whose start failed before Ansible
	// was handed anything, 0 when mangest no longer knows it.
	InsteadOf int64 `json:"instead_of_approval_id"`
	// AfterRun is that failed start, or nil.
	AfterRun *int64 `json:"after_run_id"`
	Note     string `json:"note"`
}

// Manifest is what mangest held for a run when it recorded it. It never
// holds a secret: a credential by id, name and value version; a key file
// only as set or not; a value by its name (the run's arguments hold the
// values a task's form allows, which are never secret).
type Manifest struct {
	V              int             `json:"v"`
	MangestVersion string          `json:"mangest_version"`
	Trigger        TriggerRecord   `json:"trigger"`
	RunsAs         Actor           `json:"runs_as"`
	Approval       *ApprovalRecord `json:"approval"`
	Revision       RevisionRecord  `json:"revision"`
	Inputs         InputsRecord    `json:"inputs"`
	Servers        []ServerRecord  `json:"servers"`
}

// TriggerRecord is what started the run.
type TriggerRecord struct {
	Kind     string `json:"kind"`
	By       *Actor `json:"by"`
	Schedule *Ref   `json:"schedule"`
}

// RevisionRecord is what the run ran.
type RevisionRecord struct {
	// Bound is true when the run ran an approved revision's own copy of the
	// files and nothing else (docs/api-execution.md, D15).
	Bound        bool             `json:"bound"`
	Source       string           `json:"source"`
	RepositoryID int64            `json:"repository_id"`
	Commit       string           `json:"commit"`
	Playbook     string           `json:"playbook"`
	Task         *TaskRecord      `json:"task"`
	Role         *string          `json:"revision_role"`
	Inventory    *InventoryRecord `json:"inventory"`
}

// TaskRecord is the task and the version of it the run used.
type TaskRecord struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Version int    `json:"version"`
}

// InventoryRecord is the followed file the run's servers came from.
type InventoryRecord struct {
	Path         string `json:"path"`
	RepositoryID int64  `json:"repository_id"`
	Commit       string `json:"commit"`
}

// InputsRecord is what the run was given besides its files.
type InputsRecord struct {
	Values             []ValueRecord `json:"values"`
	DryRun             bool          `json:"dry_run"`
	ShowDiff           bool          `json:"show_diff"`
	Tags               []string      `json:"tags"`
	SkipTags           []string      `json:"skip_tags"`
	TimeoutSeconds     int           `json:"timeout_seconds"`
	ConfirmedProtected bool          `json:"confirmed_protected"`
}

// ValueRecord names one value the run was given. Its value is the run's
// arguments' own, or, for a credential, never shown.
type ValueRecord struct {
	Name       string            `json:"name"`
	Credential *CredentialRecord `json:"credential"`
}

// CredentialRecord names a credential a run used, never its value.
type CredentialRecord struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
	// ValueVersion moves each time the value is replaced: two runs with the
	// same one used the same value.
	ValueVersion int `json:"value_version"`
}

// ServerRecord is a server as the run used it.
type ServerRecord struct {
	ID          int64    `json:"id"`
	Name        string   `json:"name"`
	Environment string   `json:"environment"`
	Protected   bool     `json:"protected"`
	Connection  string   `json:"connection"`
	Address     string   `json:"address"`
	Port        int      `json:"port"`
	User        string   `json:"user"`
	KeyFile     string   `json:"key_file"`
	Become      bool     `json:"become"`
	Groups      []string `json:"groups"`
	// FromFile is the followed file's path, or nil for a server added by
	// hand.
	FromFile         *string           `json:"from_file"`
	SSHCredential    *CredentialRecord `json:"ssh_credential"`
	BecomeCredential *CredentialRecord `json:"become_credential"`
	HostKey          *HostKeyRecord    `json:"host_key"`
}

// HostKeyRecord is the server's host key as mangest held it. Only a
// confirmed key's fingerprint is given: it is what ssh accepted.
type HostKeyRecord struct {
	State       string `json:"state"`
	Fingerprint string `json:"fingerprint"`
}

// Execution is what mangest gave Ansible, recorded immediately before
// Ansible's process starts.
type Execution struct {
	V        int              `json:"v"`
	At       time.Time        `json:"at"`
	Versions ansible.Versions `json:"versions"`
	// Config is "repository" when the repository's ansible.cfg applied,
	// "none" otherwise.
	Config string `json:"config"`
	// Inventory is "mangest" when mangest wrote it from the servers,
	// "followed_file" when Ansible read the followed file.
	Inventory         string    `json:"inventory"`
	EnvironmentPassed []string  `json:"environment_passed"`
	SettingsByMangest []string  `json:"settings_by_mangest"`
	Isolation         Isolation `json:"isolation"`
}

// Isolation describes observed boundaries, not the configured backend.
type Isolation struct {
	Sandbox        string            `json:"sandbox"`
	Mode           sandbox.Mode      `json:"mode"`
	OSUser         string            `json:"os_user"`
	UID            *int              `json:"uid,omitempty"`
	Network        string            `json:"network"`
	Unit           string            `json:"unit,omitempty"`
	InvocationID   string            `json:"invocation_id,omitempty"`
	TemplateSHA256 string            `json:"template_sha256,omitempty"`
	Properties     map[string]string `json:"properties,omitempty"`
	Note           string            `json:"note"`
	Detail         string            `json:"detail"`
}

// IsolationNote is the plain sentence of Isolation.
const IsolationNote = "No sandbox: Ansible ran as mangest's own OS user, with the network open. The playbook could read and change what that user can, mangest's data folder and the user's home folder included. Run only repositories whose writers you trust as much as whoever runs mangest."

// NotRecorded lists, in plain words, what no run's evidence holds.
var NotRecorded = []string{
	"The collections, roles and Python packages installed on this machine, other than the versions of Ansible, Python and Jinja.",
	"The value of any secret. A credential is named with its value version, which says only whether the value was replaced.",
	"What lookups, plugins, modules and network fetches read while the run went on.",
	"The servers' own state before and after the run.",
	"Anything the playbook did that Ansible did not report.",
}

// ReproductionNote says how far a run can be reproduced from its evidence.
const ReproductionNote = "Not an exact replay. The evidence names the commit, the task version, the values and the servers, so a run of the same inputs can be asked for again while Git still has that commit. The servers, what is installed on this machine and anything read at run time may have changed since."

// LegacyNote is said of a run recorded before mangest kept evidence.
const LegacyNote = "This run started before mangest recorded evidence, so who and what started it is only what the run itself shows."

// EvidenceRecord is a run's evidence as recorded.
type EvidenceRecord struct {
	// Recorded is false for a run recorded before mangest kept evidence.
	Recorded   bool
	Trigger    string
	ScheduleID *int64
	Manifest   json.RawMessage
	// Execution is nil when the run ended before Ansible's process was
	// started: nothing of it reached Ansible.
	Execution json.RawMessage
	// HandedAt is when a bound run passed its last guard, or nil.
	HandedAt *time.Time
}

// recordEvidence writes the run's manifest in tx, the transaction that
// records the run, so no run is recorded without it.
func (s *Service) recordEvidence(ctx context.Context, tx *sql.Tx, id int64, c checked, now time.Time) error {
	m, err := manifestOf(ctx, tx, c)
	if err != nil {
		return err
	}
	body, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("record evidence of run %d: %w", id, err)
	}
	var schedule any
	if m.Trigger.Schedule != nil {
		schedule = m.Trigger.Schedule.ID
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO run_evidence (run_id, trigger, schedule_id, manifest_json, created_at) VALUES (?, ?, ?, ?, ?)`,
		id, m.Trigger.Kind, schedule, string(body), now.Format(time.RFC3339)); err != nil {
		return fmt.Errorf("record evidence of run %d: %w", id, err)
	}
	return nil
}

func manifestOf(ctx context.Context, tx *sql.Tx, c checked) (Manifest, error) {
	p := Provenance{}
	if c.Provenance != nil {
		p = *c.Provenance
	}
	name := c.StartedBy
	if name == "" {
		name = DefaultStartedBy
	}
	runsAs := Actor{Name: name}
	if id, ok := starterID(c.StartedBy).(int64); ok {
		runsAs.UserID = id
	}
	if c.StartedByUserID > 0 {
		runsAs.UserID = c.StartedByUserID
	}
	if p.Trigger == "" {
		p.Trigger, p.By = TriggerPerson, &runsAs
	}
	switch {
	case p.Trigger == TriggerSchedule && p.Schedule == nil:
		return Manifest{}, fmt.Errorf("%w: a schedule's start names no schedule", ErrInvalidRequest)
	case p.Trigger == TriggerApproval && p.Approval == nil:
		return Manifest{}, fmt.Errorf("%w: an approved start names no approval", ErrInvalidRequest)
	}
	if p.Source == "" {
		p.Source = SourceSynced
		if c.UsedLastCommit {
			p.Source = SourceLastCommit
		}
	}
	creds, err := credentialsOf(ctx, tx, c)
	if err != nil {
		return Manifest{}, err
	}
	m := Manifest{
		V:              1,
		MangestVersion: p.MangestVersion,
		Trigger:        TriggerRecord{Kind: p.Trigger, By: p.By, Schedule: p.Schedule},
		RunsAs:         runsAs,
		Approval:       p.Approval,
		Revision: RevisionRecord{
			Bound:        p.Source == SourceSnapshot && c.ApprovalID != 0,
			Source:       p.Source,
			RepositoryID: c.RepositoryID,
			Commit:       c.Commit,
			Playbook:     c.Playbook,
		},
		Inputs: InputsRecord{Values: []ValueRecord{}, DryRun: c.DryRun, ShowDiff: c.ShowDiff, Tags: nonNil(c.Tags), SkipTags: nonNil(c.SkipTags),
			TimeoutSeconds: c.TimeoutSeconds, ConfirmedProtected: c.ConfirmProtected},
		Servers: make([]ServerRecord, 0, len(c.Servers)),
	}
	if c.TaskID != 0 {
		m.Revision.Task = &TaskRecord{ID: c.TaskID, Name: c.TaskName, Version: c.TaskVersion}
	}
	if c.RevisionRole != "" {
		role := c.RevisionRole
		m.Revision.Role = &role
	}
	if c.File != nil {
		inv := &InventoryRecord{Path: c.File.Path, RepositoryID: c.RepositoryID, Commit: c.Commit}
		if c.File.RepositoryID != 0 {
			inv.RepositoryID, inv.Commit = c.File.RepositoryID, c.File.Commit
		}
		m.Revision.Inventory = inv
	}
	names := make([]string, 0, len(c.arguments))
	for k := range c.arguments {
		names = append(names, k)
	}
	for k := range c.SecretFields {
		if !slices.Contains(names, k) {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	for _, k := range names {
		v := ValueRecord{Name: k}
		if cid, ok := c.SecretFields[k]; ok {
			v.Credential = creds.of(cid)
		}
		m.Inputs.Values = append(m.Inputs.Values, v)
	}
	for _, srv := range c.Servers {
		m.Servers = append(m.Servers, serverRecord(srv, c.File, creds))
	}
	return m, nil
}

func nonNil(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}

// credentialSet is the credentials a run names, read with the run.
type credentialSet map[int64]CredentialRecord

func (cs credentialSet) of(id int64) *CredentialRecord {
	r, ok := cs[id]
	if !ok {
		// Deleted meanwhile: the run's preparation refuses it; the evidence
		// still names which one it was.
		return &CredentialRecord{ID: id}
	}
	return &r
}

func (cs credentialSet) ofPtr(id *int64) *CredentialRecord {
	if id == nil {
		return nil
	}
	return cs.of(*id)
}

func credentialsOf(ctx context.Context, tx *sql.Tx, c checked) (credentialSet, error) {
	ids := []int64{}
	add := func(id *int64) {
		if id != nil && !slices.Contains(ids, *id) {
			ids = append(ids, *id)
		}
	}
	for _, id := range c.SecretFields {
		add(&id)
	}
	if c.File != nil {
		add(c.File.SSHCredentialID)
		add(c.File.BecomeCredentialID)
	} else {
		for _, srv := range c.Servers {
			add(srv.SSHCredentialID)
			add(srv.BecomeCredentialID)
		}
	}
	out := credentialSet{}
	if len(ids) == 0 {
		return out, nil
	}
	list, _ := json.Marshal(ids)
	rows, err := tx.QueryContext(ctx, `SELECT id, name, kind, value_version FROM credentials WHERE project_id = ? AND id IN (SELECT value FROM json_each(?))`,
		c.ProjectID, string(list))
	if err != nil {
		return nil, fmt.Errorf("read the run's credentials: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var r CredentialRecord
		if err := rows.Scan(&r.ID, &r.Name, &r.Kind, &r.ValueVersion); err != nil {
			return nil, fmt.Errorf("read the run's credentials: %w", err)
		}
		out[r.ID] = r
	}
	return out, rows.Err()
}

func serverRecord(srv servers.Server, file *File, creds credentialSet) ServerRecord {
	r := ServerRecord{ID: srv.ID, Name: srv.Name, Environment: srv.Environment.Name, Protected: srv.Environment.Protected,
		Connection: srv.Connection, Address: srv.Address, Port: srv.SSHPort, User: srv.SSHUser, KeyFile: "not set",
		Become: srv.UsesSudo, Groups: nonNil(srv.Groups)}
	keyFile := srv.SSHKeyPath
	if file != nil {
		path := file.Path
		r.FromFile = &path
		// The followed file's own settings replace the server's (File).
		if file.User != "" {
			r.User = file.User
		}
		if file.KeyFile != "" {
			keyFile = file.KeyFile
		}
		r.SSHCredential, r.BecomeCredential = creds.ofPtr(file.SSHCredentialID), creds.ofPtr(file.BecomeCredentialID)
	} else {
		r.SSHCredential, r.BecomeCredential = creds.ofPtr(srv.SSHCredentialID), creds.ofPtr(srv.BecomeCredentialID)
	}
	if keyFile != "" {
		r.KeyFile = "set"
	}
	if srv.Connection == servers.ConnectionSSH {
		hk := &HostKeyRecord{State: srv.HostKeyState}
		if srv.HostKeyState == servers.HostKeyConfirmed {
			hk.Fingerprint = srv.HostKeyFingerprint
		}
		r.HostKey = hk
	}
	return r
}

// recordExecution writes what mangest gives Ansible for run id, just
// before its process starts. A run whose evidence cannot be written does
// not start: nothing reaches Ansible unrecorded.
func (s *Service) recordExecution(ctx context.Context, id int64, c checked, call ansible.PlaybookCall) error {
	settings, err := call.SettingNames()
	if err != nil {
		return err
	}
	capability := s.probe()
	e := Execution{V: 2, At: s.now().UTC().Truncate(time.Second), Versions: c.versions, Config: "none", Inventory: "mangest",
		EnvironmentPassed: ansible.PassedEnvNames(), SettingsByMangest: settings,
		Isolation: Isolation{Sandbox: "none", Mode: s.isolation, OSUser: "mangest", Network: "not_restricted", Note: IsolationNote, Detail: capability.Reason}}
	if c.unit {
		e.EnvironmentPassed = []string{}
		e.Isolation.OSUser = "unknown"
		e.Isolation.Network = "unknown"
		e.Isolation.Note = "mangest could not verify this run’s sandbox. Do not assume the run was isolated."
		e.Isolation.Detail = "Unit requested; enforcement not verified."
	}
	if call.Config != "" {
		e.Config = "repository"
	}
	if c.File != nil {
		e.Inventory = "followed_file"
	}
	body, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("record what run %d gives Ansible: %w", id, err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE run_evidence SET execution_json = ? WHERE run_id = ?`, string(body), id); err != nil {
		return fmt.Errorf("record what run %d gives Ansible: %w", id, err)
	}
	return nil
}

// Evidence returns run id's evidence: Recorded false for a run recorded
// before mangest kept it.
func (s *Service) Evidence(ctx context.Context, id int64) (EvidenceRecord, error) {
	var (
		handed            sql.NullString
		trigger, man, exe sql.NullString
		schedule          sql.NullInt64
	)
	err := s.db.QueryRowContext(ctx, `SELECT r.handed_at, e.trigger, e.schedule_id, e.manifest_json, e.execution_json
		FROM runs r LEFT JOIN run_evidence e ON e.run_id = r.id WHERE r.id = ?`, id).Scan(&handed, &trigger, &schedule, &man, &exe)
	if errors.Is(err, sql.ErrNoRows) {
		return EvidenceRecord{}, ErrNotFound
	}
	if err != nil {
		return EvidenceRecord{}, fmt.Errorf("read the evidence of run %d: %w", id, err)
	}
	var r EvidenceRecord
	if handed.Valid {
		t, err := time.Parse(time.RFC3339, handed.String)
		if err != nil {
			return EvidenceRecord{}, fmt.Errorf("run %d: handed_at: %w", id, err)
		}
		r.HandedAt = &t
	}
	if !man.Valid {
		return r, nil
	}
	r.Recorded, r.Trigger, r.Manifest = true, trigger.String, json.RawMessage(man.String)
	if schedule.Valid {
		r.ScheduleID = &schedule.Int64
	}
	if exe.String != "" {
		r.Execution = json.RawMessage(exe.String)
	}
	return r, nil
}
