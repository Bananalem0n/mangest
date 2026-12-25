package revisions

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
)

// Querier is a database or a transaction.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// SyncIncompleteError is sync_incomplete: the last sync's follow-up reads
// did not all finish at its commit, or a followed file in use was not read
// at it (finding B2). Why is for the log, never a value.
type SyncIncompleteError struct{ Why string }

func (e *SyncIncompleteError) Error() string { return "revisions: sync incomplete: " + e.Why }

// Change is one difference between a binding and the live state: a server
// and a category of docs/api-execution.md, section 5. It never holds a
// value.
type Change struct {
	ServerID int64  `json:"server_id"`
	What     string `json:"what"`
}

// DriftError is approval_inputs_changed.
type DriftError struct{ Changes []Change }

func (e *DriftError) Error() string {
	return fmt.Sprintf("revisions: %d bound inputs changed", len(e.Changes))
}

// Input is what a binding is read for. ValueCredentials are the
// credentials the values name, through the task's credential fields.
type Input struct {
	ProjectID        int64
	TaskID           int64
	TaskVersion      int64
	RepositoryID     int64
	ServerIDs        []int64
	Values           map[string]any
	DryRun           bool
	ShowDiff         bool
	ValueCredentials []int64
}

// OtherInventory is the followed file in another repository the servers
// come from.
type OtherInventory struct {
	RepositoryID int64  `json:"repository_id"`
	SourceID     int64  `json:"source_id"`
	Path         string `json:"path"`
	Commit       string `json:"commit"`
}

type credRef struct {
	ID           int64 `json:"id"`
	ValueVersion int64 `json:"value_version"`
}

type hostKey struct {
	Type        string `json:"type"`
	Fingerprint string `json:"fingerprint"`
	Address     string `json:"address"`
	Port        int64  `json:"port"`
	Trusted     bool   `json:"trusted"`
	Changed     string `json:"changed"`
	ConfirmedAt string `json:"confirmed_at"`
}

type fileRef struct {
	SourceID       int64    `json:"inventory_source_id"`
	RepositoryID   int64    `json:"repository_id"`
	Path           string   `json:"path"`
	SSHUser        string   `json:"ssh_user"`
	KeyPathSet     bool     `json:"ssh_key_path_set"`
	KeyPath        string   `json:"ssh_key_path"`
	UsesSudo       bool     `json:"uses_sudo"`
	EnvironmentID  int64    `json:"environment_id"`
	SSHCredential  *credRef `json:"ssh_credential"`
	BecomeCredenti *credRef `json:"become_credential"`
}

type boundServer struct {
	ID                int64    `json:"id"`
	Name              string   `json:"name"`
	EnvironmentID     int64    `json:"environment_id"`
	EnvironmentPolicy int64    `json:"environment_policy_version"`
	Connection        string   `json:"connection"`
	Address           string   `json:"address"`
	Port              int64    `json:"port"`
	SSHUser           string   `json:"ssh_user"`
	KeyPathSet        bool     `json:"ssh_key_path_set"`
	KeyPath           string   `json:"ssh_key_path"`
	UsesSudo          bool     `json:"uses_sudo"`
	Groups            []string `json:"groups"`
	Source            *fileRef `json:"source"`
	SSHCredential     *credRef `json:"ssh_credential"`
	BecomeCredential  *credRef `json:"become_credential"`
	HostKey           hostKey  `json:"host_key"`
}

// record is binding_json. It is internal: the API returns none of it but
// what docs/api-execution.md, section 9, allows.
type record struct {
	V          int `json:"v"`
	Repository struct {
		ID     int64  `json:"id"`
		Commit string `json:"commit"`
	} `json:"repository"`
	Task struct {
		ID      int64 `json:"id"`
		Version int64 `json:"version"`
	} `json:"task"`
	OtherInventory   *OtherInventory `json:"other_inventory"`
	Servers          []boundServer   `json:"servers"`
	ValueCredentials []credRef       `json:"value_credentials"`
}

// Binding is the binding of a request, or one read from the live rows to
// compare with it.
type Binding struct {
	Input
	// Commit is the task repository's commit: the last complete sync.
	Commit string
	Other  *OtherInventory
	// JSON is binding_json; Key is binding_key, a SHA-256 over what may
	// not drift (the servers, the value credentials, the values and the
	// switches): no commit, so a sync that changes nothing bound keeps it.
	JSON string
	Key  string
	rec  record
}

// Read reads the binding of in from the live rows through q. atRequest
// adds the coherence checks of a request (section 4.1): the repository's
// last sync is complete, and each followed file in use was read at it.
// A server that is gone or no longer in its inventory is a *DriftError
// at launch, and sync_incomplete at a request.
func Read(ctx context.Context, q Querier, in Input, atRequest bool) (Binding, error) {
	b := Binding{Input: in}
	var commit, inputs string
	err := q.QueryRowContext(ctx, `SELECT commit_hash, inputs_commit FROM repositories WHERE project_id = ? AND id = ?`,
		in.ProjectID, in.RepositoryID).Scan(&commit, &inputs)
	if errors.Is(err, sql.ErrNoRows) {
		return Binding{}, ErrUnavailable
	}
	if err != nil {
		return Binding{}, fmt.Errorf("revisions: read repository %d: %w", in.RepositoryID, err)
	}
	if atRequest && (commit == "" || inputs != commit) {
		return Binding{}, &SyncIncompleteError{Why: "the repository's last sync did not finish reading its files"}
	}
	if atRequest {
		// A file task whose file the last sync could
		// not read keeps an older definition. Bound to the files at commit,
		// that would be a revision that never existed in Git.
		var origin, sourceError string
		err := q.QueryRowContext(ctx, `SELECT origin, source_error FROM tasks WHERE project_id = ? AND id = ?`, in.ProjectID, in.TaskID).
			Scan(&origin, &sourceError)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return Binding{}, fmt.Errorf("revisions: read task %d: %w", in.TaskID, err)
		}
		if origin == "file" && sourceError != "" {
			return Binding{}, &SyncIncompleteError{Why: "the task's file could not be read at the last sync"}
		}
	}
	b.Commit = commit
	rec := record{V: 1}
	rec.Repository.ID, rec.Repository.Commit = in.RepositoryID, commit
	rec.Task.ID, rec.Task.Version = in.TaskID, in.TaskVersion

	ids := slices.Clone(in.ServerIDs)
	slices.Sort(ids)
	var drift []Change
	for _, id := range ids {
		srv, ok, err := readServer(ctx, q, in.ProjectID, id)
		if err != nil {
			return Binding{}, err
		}
		if !ok {
			if atRequest {
				return Binding{}, &SyncIncompleteError{Why: fmt.Sprintf("server %d is gone or no longer in its inventory", id)}
			}
			drift = append(drift, Change{ServerID: id, What: "removed"})
			continue
		}
		if srv.Source != nil {
			src := srv.Source
			var status, readCommit string
			if err := q.QueryRowContext(ctx, `SELECT status, read_commit FROM inventory_sources WHERE id = ?`, src.SourceID).
				Scan(&status, &readCommit); err != nil {
				return Binding{}, fmt.Errorf("revisions: read followed file %d: %w", src.SourceID, err)
			}
			if src.RepositoryID == in.RepositoryID {
				if atRequest && (status != "read" || readCommit != commit) {
					return Binding{}, &SyncIncompleteError{Why: fmt.Sprintf("followed file %d was not read at the last sync", src.SourceID)}
				}
			} else {
				var oc, oi string
				if err := q.QueryRowContext(ctx, `SELECT commit_hash, inputs_commit FROM repositories WHERE id = ?`, src.RepositoryID).
					Scan(&oc, &oi); err != nil {
					return Binding{}, fmt.Errorf("revisions: read repository %d: %w", src.RepositoryID, err)
				}
				if atRequest && (status != "read" || readCommit == "" || readCommit != oc || oc != oi) {
					return Binding{}, &SyncIncompleteError{Why: fmt.Sprintf("followed file %d in repository %d was not read at its last complete sync", src.SourceID, src.RepositoryID)}
				}
				other := &OtherInventory{RepositoryID: src.RepositoryID, SourceID: src.SourceID, Path: src.Path, Commit: readCommit}
				if b.Other != nil && (b.Other.SourceID != other.SourceID) {
					return Binding{}, &SyncIncompleteError{Why: "the servers come from more than one followed file"}
				}
				b.Other = other
			}
		}
		rec.Servers = append(rec.Servers, srv)
	}
	creds := slices.Clone(in.ValueCredentials)
	slices.Sort(creds)
	creds = slices.Compact(creds)
	rec.ValueCredentials = []credRef{}
	for _, id := range creds {
		ref, err := readCred(ctx, q, id)
		if err != nil {
			return Binding{}, err
		}
		rec.ValueCredentials = append(rec.ValueCredentials, *ref)
	}
	if rec.Servers == nil {
		rec.Servers = []boundServer{}
	}
	rec.OtherInventory = b.Other
	b.rec = rec
	raw, err := json.Marshal(rec)
	if err != nil {
		return Binding{}, fmt.Errorf("revisions: encode binding: %w", err)
	}
	b.JSON = string(raw)
	if b.Key, err = key(rec, in); err != nil {
		return Binding{}, err
	}
	if len(drift) > 0 {
		return b, &DriftError{Changes: drift}
	}
	return b, nil
}

// key hashes what may not drift: never a commit, a read commit, or a
// secret; only ids, versions and settings.
func key(rec record, in Input) (string, error) {
	view := struct {
		Repository int64           `json:"repository"`
		Task       int64           `json:"task"`
		Servers    []boundServer   `json:"servers"`
		Creds      []credRef       `json:"value_credentials"`
		Values     map[string]any  `json:"values"`
		DryRun     bool            `json:"dry_run"`
		ShowDiff   bool            `json:"show_diff"`
		Other      *OtherInventory `json:"other_inventory"`
	}{Repository: rec.Repository.ID, Task: rec.Task.ID, Servers: rec.Servers, Creds: rec.ValueCredentials,
		Values: in.Values, DryRun: in.DryRun, ShowDiff: in.ShowDiff}
	if rec.OtherInventory != nil {
		o := *rec.OtherInventory
		o.Commit = ""
		view.Other = &o
	}
	// The values as stored and read back, so a request's values and the
	// same values read from its row hash alike.
	vals, err := json.Marshal(in.Values)
	if err != nil {
		return "", fmt.Errorf("revisions: binding key: %w", err)
	}
	view.Values = map[string]any{}
	if string(vals) != "null" {
		dec := json.NewDecoder(bytes.NewReader(vals))
		dec.UseNumber()
		if err := dec.Decode(&view.Values); err != nil {
			return "", fmt.Errorf("revisions: binding key: %w", err)
		}
	}
	raw, err := json.Marshal(view)
	if err != nil {
		return "", fmt.Errorf("revisions: binding key: %w", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func readServer(ctx context.Context, q Querier, project, id int64) (boundServer, bool, error) {
	var (
		s                         boundServer
		groups                    string
		source, sshCred, becCred  sql.NullInt64
		inInv, sudo, trusted      int
		confirmedAt               sql.NullString
		hkType, hkFP, hkAddr, chg string
		hkPort                    int64
	)
	err := q.QueryRowContext(ctx, `SELECT s.id, s.name, s.environment_id, e.policy_version, s.connection, s.address, s.ssh_port,
		s.ssh_user, s.ssh_key_path, s.uses_sudo,
		(SELECT COALESCE(json_group_array(g.name), '[]') FROM (SELECT name FROM server_groups WHERE server_id = s.id ORDER BY name) g),
		s.inventory_source_id, s.in_inventory, s.ssh_credential_id,
		s.become_credential_id, s.host_key_type, s.host_key_fingerprint, s.host_key_address, s.host_key_port, s.host_key_trusted,
		s.host_key_changed_fingerprint, s.host_key_confirmed_at
		FROM servers s JOIN environments e ON e.project_id = s.project_id AND e.id = s.environment_id
		WHERE s.project_id = ? AND s.id = ?`, project, id).Scan(&s.ID, &s.Name, &s.EnvironmentID, &s.EnvironmentPolicy,
		&s.Connection, &s.Address, &s.Port, &s.SSHUser, &s.KeyPath, &sudo, &groups, &source, &inInv, &sshCred, &becCred,
		&hkType, &hkFP, &hkAddr, &hkPort, &trusted, &chg, &confirmedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return boundServer{}, false, nil
	}
	if err != nil {
		return boundServer{}, false, fmt.Errorf("revisions: read server %d: %w", id, err)
	}
	if inInv == 0 {
		return boundServer{}, false, nil
	}
	s.UsesSudo = sudo != 0
	s.KeyPathSet = s.KeyPath != ""
	s.Groups = []string{}
	if err := json.Unmarshal([]byte(groups), &s.Groups); err != nil {
		return boundServer{}, false, fmt.Errorf("revisions: server %d groups: %w", id, err)
	}
	sort.Strings(s.Groups)
	s.HostKey = hostKey{Type: hkType, Fingerprint: hkFP, Address: hkAddr, Port: hkPort, Trusted: trusted != 0, Changed: chg, ConfirmedAt: confirmedAt.String}
	if s.SSHCredential, err = readOptionalCred(ctx, q, sshCred); err != nil {
		return boundServer{}, false, err
	}
	if s.BecomeCredential, err = readOptionalCred(ctx, q, becCred); err != nil {
		return boundServer{}, false, err
	}
	if source.Valid {
		f := &fileRef{SourceID: source.Int64}
		var fSudo int
		var fSSH, fBec sql.NullInt64
		if err := q.QueryRowContext(ctx, `SELECT repository_id, path, ssh_user, ssh_key_path, uses_sudo, environment_id, ssh_credential_id, become_credential_id
			FROM inventory_sources WHERE id = ?`, source.Int64).Scan(&f.RepositoryID, &f.Path, &f.SSHUser, &f.KeyPath, &fSudo,
			&f.EnvironmentID, &fSSH, &fBec); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return boundServer{}, false, nil
			}
			return boundServer{}, false, fmt.Errorf("revisions: read followed file %d: %w", source.Int64, err)
		}
		f.UsesSudo = fSudo != 0
		f.KeyPathSet = f.KeyPath != ""
		if f.SSHCredential, err = readOptionalCred(ctx, q, fSSH); err != nil {
			return boundServer{}, false, err
		}
		if f.BecomeCredenti, err = readOptionalCred(ctx, q, fBec); err != nil {
			return boundServer{}, false, err
		}
		s.Source = f
	}
	return s, true, nil
}

func readOptionalCred(ctx context.Context, q Querier, id sql.NullInt64) (*credRef, error) {
	if !id.Valid {
		return nil, nil
	}
	return readCred(ctx, q, id.Int64)
}

// readCred reads a credential's id and value version: never its value. A
// credential that is gone has version 0, which never matches.
func readCred(ctx context.Context, q Querier, id int64) (*credRef, error) {
	ref := &credRef{ID: id}
	err := q.QueryRowContext(ctx, `SELECT value_version FROM credentials WHERE id = ?`, id).Scan(&ref.ValueVersion)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("revisions: read credential %d: %w", id, err)
	}
	return ref, nil
}

// Diff names what differs between a request's binding_json and live, by
// server and category, never by value.
func Diff(boundJSON string, live Binding) []Change {
	var was record
	if err := json.Unmarshal([]byte(boundJSON), &was); err != nil {
		return []Change{{What: "binding"}}
	}
	now := map[int64]boundServer{}
	for _, s := range live.rec.Servers {
		now[s.ID] = s
	}
	var out []Change
	add := func(id int64, what string) { out = append(out, Change{ServerID: id, What: what}) }
	seen := map[int64]bool{}
	for _, a := range was.Servers {
		seen[a.ID] = true
		b, ok := now[a.ID]
		if !ok {
			add(a.ID, "removed")
			continue
		}
		if a.Address != b.Address {
			add(a.ID, "address")
		}
		if a.Port != b.Port {
			add(a.ID, "port")
		}
		if a.SSHUser != b.SSHUser || srcUser(a) != srcUser(b) {
			add(a.ID, "user")
		}
		if a.KeyPath != b.KeyPath || srcKey(a) != srcKey(b) {
			add(a.ID, "key_file")
		}
		if a.UsesSudo != b.UsesSudo || srcSudo(a) != srcSudo(b) {
			add(a.ID, "become")
		}
		if a.Connection != b.Connection {
			add(a.ID, "connection")
		}
		if !slices.Equal(a.Groups, b.Groups) {
			add(a.ID, "groups")
		}
		if a.EnvironmentID != b.EnvironmentID {
			add(a.ID, "environment")
		} else if a.EnvironmentPolicy != b.EnvironmentPolicy {
			add(a.ID, "policy")
		}
		if credID(a.SSHCredential) != credID(b.SSHCredential) || credID(a.BecomeCredential) != credID(b.BecomeCredential) ||
			srcCredIDs(a) != srcCredIDs(b) {
			add(a.ID, "credential")
		} else if fmt.Sprint(a.SSHCredential, a.BecomeCredential, srcCreds(a)) != fmt.Sprint(b.SSHCredential, b.BecomeCredential, srcCreds(b)) {
			add(a.ID, "credential_value")
		}
		if a.HostKey != b.HostKey {
			add(a.ID, "host_key")
		}
		if (a.Source == nil) != (b.Source == nil) || (a.Source != nil && (a.Source.SourceID != b.Source.SourceID ||
			a.Source.Path != b.Source.Path || a.Source.RepositoryID != b.Source.RepositoryID || a.Source.EnvironmentID != b.Source.EnvironmentID)) {
			add(a.ID, "inventory_file")
		}
	}
	for id := range now {
		if !seen[id] {
			add(id, "added")
		}
	}
	if fmt.Sprint(was.ValueCredentials) != fmt.Sprint(live.rec.ValueCredentials) {
		add(0, "credential_value")
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ServerID != out[j].ServerID {
			return out[i].ServerID < out[j].ServerID
		}
		return out[i].What < out[j].What
	})
	return out
}

func srcUser(s boundServer) string {
	if s.Source == nil {
		return ""
	}
	return s.Source.SSHUser
}

func srcKey(s boundServer) string {
	if s.Source == nil {
		return ""
	}
	return s.Source.KeyPath
}

func srcSudo(s boundServer) bool { return s.Source != nil && s.Source.UsesSudo }

func credID(c *credRef) int64 {
	if c == nil {
		return 0
	}
	return c.ID
}

func srcCredIDs(s boundServer) string {
	if s.Source == nil {
		return ""
	}
	return fmt.Sprint(credID(s.Source.SSHCredential), credID(s.Source.BecomeCredenti))
}

func srcCreds(s boundServer) string {
	if s.Source == nil {
		return ""
	}
	return fmt.Sprint(s.Source.SSHCredential, s.Source.BecomeCredenti)
}

// Summary is the part of a binding the API may return: each server's id,
// name and environment id.
type Summary struct {
	ServerID      int64  `json:"server_id"`
	Name          string `json:"name"`
	EnvironmentID int64  `json:"environment_id"`
}

// Summarize reads the summary of a binding_json, or nil for none.
func Summarize(boundJSON string) []Summary {
	if boundJSON == "" {
		return nil
	}
	var rec record
	if err := json.Unmarshal([]byte(boundJSON), &rec); err != nil {
		return nil
	}
	out := make([]Summary, 0, len(rec.Servers))
	for _, s := range rec.Servers {
		out = append(out, Summary{ServerID: s.ID, Name: s.Name, EnvironmentID: s.EnvironmentID})
	}
	return out
}

// OtherOf reads the other repository's followed file of a binding_json.
func OtherOf(boundJSON string) *OtherInventory {
	var rec record
	if err := json.Unmarshal([]byte(boundJSON), &rec); err != nil {
		return nil
	}
	return rec.OtherInventory
}

// InventoryPaths are the paths of the followed inventory files in the
// binding's own repository its servers come from.
func InventoryPaths(boundJSON string) []string {
	var rec record
	if err := json.Unmarshal([]byte(boundJSON), &rec); err != nil {
		return nil
	}
	var out []string
	for _, s := range rec.Servers {
		if s.Source != nil && s.Source.RepositoryID == rec.Repository.ID && !slices.Contains(out, s.Source.Path) {
			out = append(out, s.Source.Path)
		}
	}
	return out
}

// ServerNames are the names of a binding's servers.
func ServerNames(boundJSON string) []string {
	var rec record
	if err := json.Unmarshal([]byte(boundJSON), &rec); err != nil {
		return nil
	}
	out := make([]string, 0, len(rec.Servers))
	for _, s := range rec.Servers {
		out = append(out, s.Name)
	}
	return out
}

// Subjects are the ids a binding runs on, by kind: what a target change
// must touch to matter to it (docs/api-execution.md, 23).
type Subjects struct {
	Servers, Sources, Credentials []int64
}

// SubjectsOf reads the subjects of a binding_json: its servers, the
// followed files they come from, and every credential it names (the
// servers', the files', and the values'). An empty or unreadable binding
// has none and an error, so a caller can fail closed.
func SubjectsOf(boundJSON string) (Subjects, error) {
	out := Subjects{Servers: []int64{}, Sources: []int64{}, Credentials: []int64{}}
	if boundJSON == "" {
		return out, errors.New("revisions: the binding is empty")
	}
	var rec record
	if err := json.Unmarshal([]byte(boundJSON), &rec); err != nil {
		return out, fmt.Errorf("revisions: read the binding: %w", err)
	}
	addCred := func(c *credRef) {
		if c != nil && !slices.Contains(out.Credentials, c.ID) {
			out.Credentials = append(out.Credentials, c.ID)
		}
	}
	for _, s := range rec.Servers {
		out.Servers = append(out.Servers, s.ID)
		addCred(s.SSHCredential)
		addCred(s.BecomeCredential)
		if s.Source != nil {
			if !slices.Contains(out.Sources, s.Source.SourceID) {
				out.Sources = append(out.Sources, s.Source.SourceID)
			}
			addCred(s.Source.SSHCredential)
			addCred(s.Source.BecomeCredenti)
		}
	}
	for _, c := range rec.ValueCredentials {
		addCred(&c)
	}
	return out, nil
}

// Has reports whether s names subject id of kind "server",
// "inventory_source" or "credential" (the subject_type of target_changes).
func (s Subjects) Has(kind string, id int64) bool {
	switch kind {
	case "server":
		return slices.Contains(s.Servers, id)
	case "inventory_source":
		return slices.Contains(s.Sources, id)
	case "credential":
		return slices.Contains(s.Credentials, id)
	}
	return false
}

// ValueCredentialsOf reads the value credential ids of a binding_json.
func ValueCredentialsOf(boundJSON string) []int64 {
	var rec record
	if err := json.Unmarshal([]byte(boundJSON), &rec); err != nil {
		return nil
	}
	out := []int64{}
	for _, c := range rec.ValueCredentials {
		out = append(out, c.ID)
	}
	return out
}
