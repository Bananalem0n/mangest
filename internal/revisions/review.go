package revisions

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// The review display of a binding (docs/api-execution.md, 8.1, stage S1):
// the bound values of each server beside the live ones. It shows no key
// file path (only whether one is set), no digest, no key and no secret.

// TargetField is one field of a server: in the approved revision
// (baseline, "" when there is none or the server was not in it), as the
// request binds it (candidate, "" when the request dropped the server) and
// as it is live now (actual, "" when the server is gone). Changed is true
// when the three that exist do not all agree.
type TargetField struct {
	Field     string `json:"field"`
	Baseline  string `json:"baseline"`
	Candidate string `json:"candidate"`
	Actual    string `json:"actual"`
	Changed   bool   `json:"changed"`
}

// Target is one server of a review. EnvironmentID is the bound one; the
// API names it.
type Target struct {
	ServerID      int64         `json:"server_id"`
	Name          string        `json:"name"`
	EnvironmentID int64         `json:"-"`
	Fields        []TargetField `json:"fields"`
	Provenance    string        `json:"provenance"`
	Flags         []string      `json:"flags"`
}

// The flags of a target.
const (
	FlagRemoved          = "removed"
	FlagSameNameEndpoint = "same_name_different_endpoint"
	FlagAdded            = "added"
	FlagNotInRequest     = "not_in_this_request"
)

var targetFields = []string{"environment", "connection", "address", "port", "user", "become", "groups", "key_file", "host_key"}

// showTarget is a server's fields as words: the key file only as set or
// not set, never its path.
func showTarget(s boundServer) []string {
	return []string{fmt.Sprint(s.EnvironmentID), s.Connection, s.Address, fmt.Sprint(s.Port), effectiveUser(s),
		yesNo(s.UsesSudo || srcSudo(s)), strings.Join(s.Groups, ", "), setOrNot(s.KeyPathSet || (s.Source != nil && s.Source.KeyPathSet)),
		hostKeyText(s.HostKey)}
}

func serversOf(boundJSON string) (record, bool) {
	var rec record
	if boundJSON == "" {
		return rec, false
	}
	if err := json.Unmarshal([]byte(boundJSON), &rec); err != nil {
		return rec, false
	}
	return rec, true
}

// ReviewTargets reads the servers of boundJSON beside live, which may be
// nil when the live binding could not be read.
func ReviewTargets(boundJSON string, live *Binding) []Target {
	return CompareTargets("", boundJSON, live)
}

// CompareTargets reads the servers of the approved revision's baseJSON ("" for
// none), the request's boundJSON and live, side by side (owner ruling 4C).
// Servers that differ come first.
func CompareTargets(baseJSON, boundJSON string, live *Binding) []Target {
	cand, ok := serversOf(boundJSON)
	if !ok {
		return []Target{}
	}
	base, hasBase := serversOf(baseJSON)
	was := map[int64]boundServer{}
	for _, s := range base.Servers {
		was[s.ID] = s
	}
	now := map[int64]boundServer{}
	if live != nil {
		for _, s := range live.rec.Servers {
			now[s.ID] = s
		}
	}
	empty := make([]string, len(targetFields))
	out := make([]Target, 0, len(cand.Servers)+len(base.Servers))
	inCand := map[int64]bool{}
	for _, a := range cand.Servers {
		inCand[a.ID] = true
		t := Target{ServerID: a.ID, Name: a.Name, EnvironmentID: a.EnvironmentID, Flags: []string{}, Provenance: provenance(cand, a)}
		bs, inBase := was[a.ID]
		ls, isLive := now[a.ID]
		b, l := empty, empty
		if inBase {
			b = showTarget(bs)
		} else if hasBase {
			t.Flags = append(t.Flags, FlagAdded)
		}
		if isLive {
			l = showTarget(ls)
		} else {
			t.Flags = append(t.Flags, FlagRemoved)
		}
		c := showTarget(a)
		for i, n := range targetFields {
			t.Fields = append(t.Fields, TargetField{Field: n, Baseline: b[i], Candidate: c[i], Actual: l[i],
				Changed: (inBase && b[i] != c[i]) || (isLive && l[i] != c[i])})
		}
		endpoint := func(x boundServer) bool { return x.Name == a.Name && (x.Address != a.Address || x.Port != a.Port) }
		if (inBase && endpoint(bs)) || (isLive && endpoint(ls)) {
			t.Flags = append(t.Flags, FlagSameNameEndpoint)
		}
		out = append(out, t)
	}
	for _, bs := range base.Servers {
		if inCand[bs.ID] {
			continue
		}
		t := Target{ServerID: bs.ID, Name: bs.Name, EnvironmentID: bs.EnvironmentID, Flags: []string{FlagNotInRequest}, Provenance: provenance(base, bs)}
		b := showTarget(bs)
		for i, n := range targetFields {
			t.Fields = append(t.Fields, TargetField{Field: n, Baseline: b[i], Changed: true})
		}
		out = append(out, t)
	}
	differs := func(t Target) bool {
		if len(t.Flags) > 0 {
			return true
		}
		for _, f := range t.Fields {
			if f.Changed {
				return true
			}
		}
		return false
	}
	sort.SliceStable(out, func(i, j int) bool {
		di, dj := differs(out[i]), differs(out[j])
		if di != dj {
			return di
		}
		return out[i].ServerID < out[j].ServerID
	})
	return out
}

// provenance says where a server's fields come from: typed in mangest, or a
// followed inventory file at the commit it was read at.
func provenance(rec record, s boundServer) string {
	if s.Source == nil {
		return "typed in mangest"
	}
	commit := rec.Repository.Commit
	if s.Source.RepositoryID != rec.Repository.ID && rec.OtherInventory != nil {
		commit = rec.OtherInventory.Commit
	}
	if len(commit) > 12 {
		commit = commit[:12]
	}
	if commit == "" {
		return "from the inventory file " + s.Source.Path
	}
	return "from the inventory file " + s.Source.Path + " at " + commit
}

// IdentityRow is one credential a server runs with, by role, with what
// happened to it since the approved revision (SinceBaseline: unchanged,
// added, replaced, value_replaced or removed; "" with no baseline) and
// since the request (SinceRequest: unchanged, replaced, value_replaced or
// removed). ID is the request's credential, or the baseline's for a removed
// one; the API names it. Never a value.
type IdentityRow struct {
	ServerID      int64  `json:"server_id"`
	Role          string `json:"role"`
	ID            int64  `json:"-"`
	SinceBaseline string `json:"since_baseline"`
	SinceRequest  string `json:"since_request"`
}

func credsOf(rec record) (map[[2]string]credRef, [][2]string) {
	out := map[[2]string]credRef{}
	var order [][2]string
	add := func(server int64, role string, c *credRef) {
		if c == nil {
			return
		}
		k := [2]string{fmt.Sprint(server), role}
		if _, ok := out[k]; !ok {
			order = append(order, k)
		}
		out[k] = *c
	}
	for _, s := range rec.Servers {
		add(s.ID, "login", s.SSHCredential)
		add(s.ID, "become", s.BecomeCredential)
		if s.Source != nil {
			add(s.ID, "login, from the inventory file", s.Source.SSHCredential)
			add(s.ID, "become, from the inventory file", s.Source.BecomeCredenti)
		}
	}
	for i := range rec.ValueCredentials {
		c := rec.ValueCredentials[i]
		add(0, fmt.Sprintf("value %d", c.ID), &c)
	}
	return out, order
}

func credChange(was, now credRef, ok bool) string {
	switch {
	case !ok:
		return "removed"
	case was.ID != now.ID:
		return "replaced"
	case was.ValueVersion != now.ValueVersion:
		return "value_replaced"
	}
	return "unchanged"
}

// CompareIdentity reads the credentials of baseJSON ("" for none), boundJSON
// and live, by server and role.
func CompareIdentity(baseJSON, boundJSON string, live *Binding) []IdentityRow {
	cand, ok := serversOf(boundJSON)
	if !ok {
		return []IdentityRow{}
	}
	base, hasBase := serversOf(baseJSON)
	cc, order := credsOf(cand)
	bc, border := credsOf(base)
	var lc map[[2]string]credRef
	if live != nil {
		lc, _ = credsOf(live.rec)
	}
	role := func(k [2]string) string {
		if strings.HasPrefix(k[1], "value ") {
			return "value"
		}
		return k[1]
	}
	out := []IdentityRow{}
	for _, k := range order {
		c := cc[k]
		r := IdentityRow{Role: role(k), ID: c.ID, SinceRequest: "removed"}
		fmt.Sscan(k[0], &r.ServerID)
		if hasBase {
			r.SinceBaseline = "added"
			if b, ok := bc[k]; ok {
				r.SinceBaseline = credChange(b, c, true)
			}
		}
		if l, ok := lc[k]; ok {
			r.SinceRequest = credChange(c, l, true)
		}
		out = append(out, r)
	}
	for _, k := range border {
		if _, ok := cc[k]; ok {
			continue
		}
		r := IdentityRow{Role: role(k), ID: bc[k].ID, SinceBaseline: "removed", SinceRequest: ""}
		fmt.Sscan(k[0], &r.ServerID)
		out = append(out, r)
	}
	return out
}

func effectiveUser(s boundServer) string {
	if s.Source != nil && s.Source.SSHUser != "" {
		return s.Source.SSHUser + " (set by the inventory file)"
	}
	return s.SSHUser
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func setOrNot(b bool) string {
	if b {
		return "set"
	}
	return "not set"
}

// hostKeyText is a confirmed host key's fingerprint and the address it was
// confirmed for: the fingerprint is public, as the host keys page shows.
func hostKeyText(k hostKey) string {
	if k.Fingerprint == "" {
		return "none confirmed"
	}
	return fmt.Sprintf("%s for %s:%d", k.Fingerprint, k.Address, k.Port)
}

// CredentialUse is one credential a binding names: by a server (login or
// become, set on the server or on its inventory file) or by the values.
type CredentialUse struct {
	ServerID int64
	Role     string
	ID       int64
}

// CredentialUses reads the credentials boundJSON names, never a value.
func CredentialUses(boundJSON string) []CredentialUse {
	var rec record
	if err := json.Unmarshal([]byte(boundJSON), &rec); err != nil {
		return nil
	}
	var out []CredentialUse
	add := func(server int64, role string, c *credRef) {
		if c != nil {
			out = append(out, CredentialUse{ServerID: server, Role: role, ID: c.ID})
		}
	}
	for _, s := range rec.Servers {
		add(s.ID, "login", s.SSHCredential)
		add(s.ID, "become", s.BecomeCredential)
		if s.Source != nil {
			add(s.ID, "login, from the inventory file", s.Source.SSHCredential)
			add(s.ID, "become, from the inventory file", s.Source.BecomeCredenti)
		}
	}
	for i := range rec.ValueCredentials {
		add(0, "value", &rec.ValueCredentials[i])
	}
	return out
}
