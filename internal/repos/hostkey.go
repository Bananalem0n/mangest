package repos

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"mangest/internal/audit"
	"mangest/internal/servers"
)

// Host key states, as for a server (docs/api-slice-7.md, "Host keys").
const (
	hostKeyConfirmed = servers.HostKeyConfirmed
	hostKeySeen      = servers.HostKeySeen
	hostKeyNone      = servers.HostKeyNone
)

// RepoRef names a repository in an error's details.
type RepoRef struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// UntrustedHostError means git was about to reach, by ssh, an address and
// port whose host key no admin confirmed. Repository is nil for a connect.
type UntrustedHostError struct {
	Host       string
	Port       int
	Repository *RepoRef
	// Changed is set when the confirmed key changed and nobody decided yet
	// (ruling D14), rather than when none is confirmed.
	Changed bool
}

func (e *UntrustedHostError) Error() string {
	return fmt.Sprintf("git host key not confirmed: %s port %d", e.Host, e.Port)
}

// GitHostKeyProbe is the answer of a git host's scan.
type GitHostKeyProbe struct {
	RepositoryID         *int64               `json:"repository_id"`
	Host                 string               `json:"host"`
	Port                 int                  `json:"port"`
	Keys                 []servers.ScannedKey `json:"keys"`
	ConfirmedFingerprint string               `json:"confirmed_fingerprint"`
	SeenFingerprint      string               `json:"seen_fingerprint"`
}

// GitHostKeyResult is the answer of a git host's confirm.
type GitHostKeyResult struct {
	RepositoryID   *int64   `json:"repository_id"`
	Host           string   `json:"host"`
	Port           int      `json:"port"`
	Fingerprints   []string `json:"fingerprints"`
	HostKeyTrusted bool     `json:"host_key_trusted"`
	Fingerprint    string   `json:"fingerprint"`
	KeyType        string   `json:"key_type"`
	HostKeyState   string   `json:"host_key_state"`
}

// sshHost returns the address, in lower case as ssh compares it, and the
// port git reaches url at by ssh, or false for a url git does not reach by
// ssh.
func sshHost(u string) (string, int, bool) {
	if scheme, _, ok := strings.Cut(u, "://"); ok {
		switch strings.ToLower(scheme) {
		case "ssh", "git+ssh", "ssh+git":
		default:
			return "", 0, false
		}
		parsed, err := url.Parse(u)
		if err != nil || parsed.Hostname() == "" {
			return "", 0, false
		}
		port := 22
		if p := parsed.Port(); p != "" {
			if port, err = strconv.Atoi(p); err != nil || port < 1 || port > 65535 {
				return "", 0, false
			}
		}
		return strings.ToLower(parsed.Hostname()), port, true
	}
	if filepath.IsAbs(u) || transportPrefix.MatchString(u) || !scpLike.MatchString(u) {
		return "", 0, false
	}
	rest := u
	if at := strings.IndexByte(rest, '@'); at >= 0 && at < strings.IndexByte(rest, ':') {
		rest = rest[at+1:]
	}
	var host string
	if strings.HasPrefix(rest, "[") {
		end := strings.IndexByte(rest, ']')
		host = rest[1:end]
	} else {
		host, _, _ = strings.Cut(rest, ":")
	}
	if host == "" {
		return "", 0, false
	}
	return strings.ToLower(host), 22, true
}

// gitKeyFile holds the confirmed git host keys of project, one line per
// address and port.
func (s *Service) gitKeyFile(project int64) string {
	return filepath.Join(s.dataDir, "projects", strconv.FormatInt(project, 10), "known_hosts.d", "git")
}

func (s *Service) lockGitKeys(project int64) func() {
	m, _ := s.gitKeyLocks.LoadOrStore(project, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// gitKey is the record of a git host key.
type gitKey struct {
	trusted bool
	typ, fp string
	// confirmedBy is the confirmer's display name, "" when not known.
	confirmedBy            string
	confirmedAt, changedAt sql.NullString
	// changedTyp and changedFP are the key the host sent instead of the
	// confirmed one (ruling D14); kept is set once an admin kept the old.
	changedTyp, changedFP string
	kept                  bool
}

// state is the record's host key state.
func (k gitKey) state() string {
	switch {
	case k.trusted && k.changedFP != "":
		return servers.HostKeyChanged
	case k.trusted:
		return hostKeyConfirmed
	}
	return hostKeySeen
}

func readGitKey(ctx context.Context, q querier, project int64, host string, port int) (gitKey, bool, error) {
	var k gitKey
	err := q.QueryRowContext(ctx, `SELECT trusted, key_type, fingerprint, confirmed_at,
		COALESCE((SELECT u.display_name FROM users u WHERE u.id = confirmed_by), ''),
		changed_type, changed_fingerprint, changed_at, kept_at IS NOT NULL FROM git_host_keys
		WHERE project_id = ? AND address = ? AND port = ?`, project, host, port).Scan(&k.trusted, &k.typ, &k.fp,
		&k.confirmedAt, &k.confirmedBy, &k.changedTyp, &k.changedFP, &k.changedAt, &k.kept)
	if errors.Is(err, sql.ErrNoRows) {
		return gitKey{}, false, nil
	}
	if err != nil {
		return gitKey{}, false, fmt.Errorf("repos: read the git host key of %s: %w", host, err)
	}
	return k, true, nil
}

// withHostKey fills r's ssh and host key fields.
func (s *Service) withHostKey(ctx context.Context, r *Repository) error {
	r.SSHHost, r.SSHPort, r.HostKeyState, r.HostKeyType, r.HostKeyFingerprint = "", 0, hostKeyNone, "", ""
	r.HostKeyConfirmedAt, r.HostKeyConfirmedBy = nil, ""
	r.HostKeyChangedFingerprint, r.HostKeyChangedType, r.HostKeyChangedAt = "", "", nil
	host, port, ok := sshHost(r.URL)
	if !ok {
		return nil
	}
	r.SSHHost, r.SSHPort = host, port
	k, found, err := readGitKey(ctx, s.db, r.ProjectID, host, port)
	if err != nil || !found {
		return err
	}
	r.HostKeyState, r.HostKeyType, r.HostKeyFingerprint = k.state(), k.typ, k.fp
	if !k.trusted {
		return nil
	}
	r.HostKeyConfirmedBy = k.confirmedBy
	if r.HostKeyConfirmedAt, err = parseTime(k.confirmedAt); err != nil {
		return fmt.Errorf("repos: git host key confirmed_at: %w", err)
	}
	if k.changedFP != "" {
		r.HostKeyChangedFingerprint, r.HostKeyChangedType = k.changedFP, k.changedTyp
		if r.HostKeyChangedAt, err = parseTime(k.changedAt); err != nil {
			return fmt.Errorf("repos: git host key changed_at: %w", err)
		}
	}
	return nil
}

func parseTime(v sql.NullString) (*time.Time, error) {
	if !v.Valid {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339, v.String)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// checkGitHost returns an *UntrustedHostError unless git may reach u: it
// is not ssh, or its address and port have a confirmed key whose line is
// in the git file. A changed key is refused too, except for a sync by hand
// (byHand) after an admin kept the old key: ssh then checks it against the
// kept key.
func (s *Service) checkGitHost(ctx context.Context, project int64, u string, byHand bool) error {
	host, port, ok := sshHost(u)
	if !ok {
		return nil
	}
	k, found, err := readGitKey(ctx, s.db, project, host, port)
	if err != nil {
		return err
	}
	if found && k.state() == servers.HostKeyChanged && !(byHand && k.kept) {
		return &UntrustedHostError{Host: host, Port: port, Changed: true}
	}
	if found && k.trusted {
		lines, err := servers.KnownHostsLines(s.gitKeyFile(project), host, port)
		if err != nil {
			return fmt.Errorf("repos: read the git host key file: %w", err)
		}
		for _, l := range lines {
			if l.Fingerprint == k.fp {
				return nil
			}
		}
	}
	return &UntrustedHostError{Host: host, Port: port}
}

// CheckGitTrust returns the *GitError a sync of repository id would refuse
// with over its git host's key, without reaching the host. A bound start
// runs files mangest already has, but only while their host is still
// trusted: a trust change fails closed (docs/api-execution.md, section 3).
func (s *Service) CheckGitTrust(ctx context.Context, project, id int64) error {
	repo, err := s.Get(ctx, project, id)
	if err != nil {
		return err
	}
	if err := s.checkGitHost(ctx, repo.ProjectID, repo.URL, false); err != nil {
		var u *UntrustedHostError
		if errors.As(err, &u) {
			u.Repository = &RepoRef{ID: repo.ID, Name: repo.Name}
			return &GitError{Op: OpSync, HostKey: u, Message: untrustedMessage(u, "try again")}
		}
		return err
	}
	return nil
}

func untrustedMessage(u *UntrustedHostError, then string) string {
	if u.Changed {
		return fmt.Sprintf("The host key of the git host %s changed, so mangest did not reach the repository. Look at the new key in the repository's settings, then %s.", u.Host, then)
	}
	return fmt.Sprintf("The host key of the git host %s is not confirmed, so mangest did not reach the repository. Confirm the key in the repository's settings, then %s.", u.Host, then)
}

// hostKeyRefused reports whether git's text says ssh refused the host over
// its host key.
func hostKeyRefused(output string) bool {
	l := strings.ToLower(output)
	return strings.Contains(l, "host key verification failed") || strings.Contains(l, "remote host identification has changed")
}

// gitTarget is the address and port of repository id of project, or of u
// when id is 0. Errors: ErrNotFound, or a *FieldError (url) for a url
// that is not reached by ssh.
func (s *Service) gitTarget(ctx context.Context, project, id int64, u string) (host string, port int, repoID *int64, err error) {
	if id != 0 {
		r, err := s.Get(ctx, project, id)
		if err != nil {
			return "", 0, nil, err
		}
		u, repoID = r.URL, &r.ID
	} else {
		if u == "" {
			return "", 0, nil, fieldError("url", "url is required. Give the git url of the repository whose host key to confirm, such as git@example.com:team/ops.git.")
		}
		if ferr := checkURL(u); ferr != nil {
			return "", 0, nil, ferr
		}
	}
	host, port, ok := sshHost(u)
	if !ok {
		return "", 0, nil, fieldError("url", "This repository is not reached by SSH, so it has no host key to confirm.")
	}
	if !servers.ValidHost(host) {
		return "", 0, nil, badHostURL()
	}
	return host, port, repoID, nil
}

// ProbeGitHostKey scans the host keys of the address and port git reaches
// repository id of project at, or u when id is 0. It writes no file; a
// changed key it sees is recorded (noteGitKeys).
func (s *Service) ProbeGitHostKey(ctx context.Context, project, id int64, u string) (GitHostKeyProbe, error) {
	host, port, repoID, err := s.gitTarget(ctx, project, id, u)
	if err != nil {
		return GitHostKeyProbe{}, err
	}
	keys, err := servers.ScanHostKeys(ctx, host, port)
	if err != nil {
		return GitHostKeyProbe{}, err
	}
	k, found, err := readGitKey(ctx, s.db, project, host, port)
	if err != nil {
		return GitHostKeyProbe{}, err
	}
	if found {
		if err := s.noteGitKeys(ctx, project, host, port, k, keys, "scan"); err != nil {
			return GitHostKeyProbe{}, err
		}
	}
	p := GitHostKeyProbe{RepositoryID: repoID, Host: host, Port: port, Keys: []servers.ScannedKey{}}
	switch {
	case found && k.trusted:
		p.ConfirmedFingerprint = k.fp
	case found:
		p.SeenFingerprint = k.fp
	}
	seen := map[string]bool{}
	for _, key := range keys {
		if !seen[key.Fingerprint] {
			seen[key.Fingerprint] = true
			p.Keys = append(p.Keys, servers.ScannedKey{Type: key.Type, Fingerprint: key.Fingerprint,
				SameAsConfirmed: p.ConfirmedFingerprint != "" && key.Fingerprint == p.ConfirmedFingerprint})
		}
	}
	return p, nil
}

// noteGitKeys records that the git host key of host and port, k as read
// before the scan, changed when keys hold none of its confirmed key and
// not the changed key already recorded (docs/api-slice-7.md, "A changed git
// host key"). foundBy says how mangest came to scan it.
func (s *Service) noteGitKeys(ctx context.Context, project int64, host string, port int, k gitKey, keys []servers.HostKeyLine, foundBy string) error {
	if !k.trusted || len(keys) == 0 {
		return nil
	}
	var key *servers.HostKeyLine
	for i := range keys {
		if keys[i].Fingerprint == k.fp || keys[i].Fingerprint == k.changedFP {
			return nil
		}
		if key == nil && keys[i].Type == k.typ {
			key = &keys[i]
		}
	}
	if key == nil {
		key = &keys[0]
	}
	unlock := s.lockGitKeys(project)
	defer unlock()
	return s.inTx(ctx, func(tx *sql.Tx) error {
		cur, found, err := readGitKey(ctx, tx, project, host, port)
		if err != nil || !found {
			return err
		}
		if cur.trusted != k.trusted || cur.fp != k.fp || cur.changedFP != k.changedFP {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE git_host_keys SET changed_type = ?, changed_fingerprint = ?, changed_at = ?,
			kept_at = NULL WHERE project_id = ? AND address = ? AND port = ?`, key.Type, key.Fingerprint,
			s.now().UTC().Truncate(time.Second).Format(time.RFC3339), project, host, port); err != nil {
			return fmt.Errorf("repos: record the changed git host key of %s: %w", host, err)
		}
		return s.recordProjectEvent(ctx, tx, project, "project.git_host_key_changed", audit.Changes{
			"address":              {nil, host},
			"port":                 {nil, port},
			"host_key_fingerprint": {cur.fp, key.Fingerprint},
			"host_key_type":        {cur.typ, key.Type},
			"found_by":             {nil, foundBy},
		})
	})
}

// seeGitHostKey scans the git host of u once, after ssh refused it over
// its host key, and records a change it finds. A scan that fails changes
// nothing and is logged, not returned: git's own failure is what the
// caller reports.
func (s *Service) seeGitHostKey(ctx context.Context, project int64, u, foundBy string) {
	host, port, ok := sshHost(u)
	if !ok || !servers.ValidHost(host) {
		return
	}
	k, found, err := readGitKey(ctx, s.db, project, host, port)
	if err != nil || !found || !k.trusted {
		return
	}
	keys, err := servers.ScanHostKeys(ctx, host, port)
	if err == nil {
		err = s.noteGitKeys(ctx, project, host, port, k, keys, foundBy)
	}
	if err != nil {
		s.log.Warn("mangest could not scan a git host whose host key ssh refused", "host", host, "port", port, "error", err)
	}
}

// clearGitChange clears the changed mark of the git host of u after a
// sync by hand that succeeded following a keep: ssh accepted the kept key,
// so the host sends it again. It records project.git_host_key_change_cleared.
func (s *Service) clearGitChange(ctx context.Context, project int64, u string) error {
	host, port, ok := sshHost(u)
	if !ok {
		return nil
	}
	unlock := s.lockGitKeys(project)
	defer unlock()
	return s.inTx(ctx, func(tx *sql.Tx) error {
		k, found, err := readGitKey(ctx, tx, project, host, port)
		if err != nil || !found || k.state() != servers.HostKeyChanged || !k.kept {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE git_host_keys SET changed_type = '', changed_fingerprint = '', changed_at = NULL,
			kept_at = NULL WHERE project_id = ? AND address = ? AND port = ?`, project, host, port); err != nil {
			return fmt.Errorf("repos: clear the changed git host key of %s: %w", host, err)
		}
		return s.recordProjectEvent(ctx, tx, project, "project.git_host_key_change_cleared", audit.Changes{
			"address":                      {nil, host},
			"port":                         {nil, port},
			"host_key_changed_fingerprint": {k.changedFP, ""},
			"reason":                       {nil, "sync_passed"},
		})
	})
}

// TrustGitHostKey confirms the git host key whose fingerprint an admin
// named, for the address and port of repository id of project, or of u
// when id is 0. mangest scans again and writes only that key's line to the
// git file, in place of that address and port's line, then records it with
// project.git_host_key_trusted.
func (s *Service) TrustGitHostKey(ctx context.Context, project, id int64, u, fingerprint string) (GitHostKeyResult, error) {
	if strings.TrimSpace(fingerprint) == "" {
		return GitHostKeyResult{}, fieldError("fingerprint", "fingerprint is required. Give the SHA256 fingerprint of the git host's key, as its provider publishes it or ssh-keygen -lf prints it.")
	}
	if !servers.ValidFingerprint(fingerprint) {
		return GitHostKeyResult{}, fieldError("fingerprint", "fingerprint must be SHA256: followed by 43 letters, digits, + or /, as ssh-keygen -lf prints it.")
	}
	host, port, repoID, err := s.gitTarget(ctx, project, id, u)
	if err != nil {
		return GitHostKeyResult{}, err
	}
	if k, found, err := readGitKey(ctx, s.db, project, host, port); err != nil {
		return GitHostKeyResult{}, err
	} else if found && k.state() == servers.HostKeyChanged && fingerprint == k.fp {
		return s.keepGitHostKey(ctx, project, host, port, repoID, k)
	}
	keys, err := servers.ScanHostKeys(ctx, host, port)
	if err != nil {
		return GitHostKeyResult{}, err
	}
	var (
		key *servers.HostKeyLine
		fps []string
	)
	for i := range keys {
		if !containsString(fps, keys[i].Fingerprint) {
			fps = append(fps, keys[i].Fingerprint)
		}
		if key == nil && keys[i].Fingerprint == fingerprint {
			key = &keys[i]
		}
	}
	if key == nil {
		return GitHostKeyResult{}, &servers.HostKeyMismatchError{Expected: fingerprint, Actual: fps}
	}
	name := servers.KnownHostsName(host, port)

	unlock := s.lockGitKeys(project)
	defer unlock()
	path := s.gitKeyFile(project)
	others, err := linesWithout(path, name)
	if err != nil {
		return GitHostKeyResult{}, err
	}
	restore, err := servers.WriteKeyFile(path, others+name+" "+key.Type+" "+key.Blob+"\n")
	if err != nil {
		return GitHostKeyResult{}, err
	}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		old, found, err := readGitKey(ctx, tx, project, host, port)
		if err != nil {
			return err
		}
		if !found || !old.trusted {
			old = gitKey{}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO git_host_keys (project_id, address, port, trusted, key_type, fingerprint,
			confirmed_at, confirmed_by) VALUES (?, ?, ?, 1, ?, ?, ?, (SELECT id FROM users WHERE id = ?))
			ON CONFLICT (project_id, address, port) DO UPDATE SET trusted = 1, key_type = excluded.key_type,
			fingerprint = excluded.fingerprint, confirmed_at = excluded.confirmed_at, confirmed_by = excluded.confirmed_by,
			changed_type = '', changed_fingerprint = '', changed_at = NULL, kept_at = NULL`,
			project, host, port, key.Type, fingerprint, s.now().UTC().Truncate(time.Second).Format(time.RFC3339),
			audit.ActorOf(ctx).UserID); err != nil {
			return fmt.Errorf("repos: record the git host key: %w", err)
		}
		changes := audit.Changes{
			"address":              {nil, host},
			"port":                 {nil, port},
			"host_key_fingerprint": {old.fp, fingerprint},
			"host_key_type":        {old.typ, key.Type},
		}
		if repoID != nil {
			var repoName string
			if err := tx.QueryRowContext(ctx, `SELECT name FROM repositories WHERE id = ?`, *repoID).Scan(&repoName); err == nil {
				changes["repository"] = [2]any{nil, repoName}
			}
		}
		return s.recordProjectEvent(ctx, tx, project, "project.git_host_key_trusted", changes)
	})
	if err != nil {
		if rerr := restore(); rerr != nil {
			err = errors.Join(err, fmt.Errorf("repos: put the previous git host key file back: %w", rerr))
		}
		return GitHostKeyResult{}, err
	}
	return GitHostKeyResult{RepositoryID: repoID, Host: host, Port: port, Fingerprints: fps,
		HostKeyTrusted: true, Fingerprint: fingerprint, KeyType: key.Type, HostKeyState: hostKeyConfirmed}, nil
}

// keepGitHostKey records that an admin kept the confirmed git host key k
// of host and port after it changed, with project.git_host_key_kept. The
// record stays changed; only a sync by hand may run again.
func (s *Service) keepGitHostKey(ctx context.Context, project int64, host string, port int, repoID *int64, k gitKey) (GitHostKeyResult, error) {
	unlock := s.lockGitKeys(project)
	defer unlock()
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		cur, found, err := readGitKey(ctx, tx, project, host, port)
		if err != nil {
			return err
		}
		if !found || cur.state() != servers.HostKeyChanged || cur.fp != k.fp {
			return &servers.HostKeyMismatchError{Expected: k.fp, Actual: []string{}}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE git_host_keys SET kept_at = ? WHERE project_id = ? AND address = ? AND port = ?`,
			s.now().UTC().Truncate(time.Second).Format(time.RFC3339), project, host, port); err != nil {
			return fmt.Errorf("repos: record the kept git host key: %w", err)
		}
		return s.recordProjectEvent(ctx, tx, project, "project.git_host_key_kept", audit.Changes{
			"address":             {nil, host},
			"port":                {nil, port},
			"kept_fingerprint":    {nil, cur.fp},
			"refused_fingerprint": {nil, cur.changedFP},
		})
	})
	if err != nil {
		return GitHostKeyResult{}, err
	}
	return GitHostKeyResult{RepositoryID: repoID, Host: host, Port: port, Fingerprints: []string{},
		Fingerprint: k.fp, KeyType: k.typ, HostKeyState: servers.HostKeyChanged}, nil
}

// linesWithout returns the lines of the git file at path not for host name
// name, each ending in a newline. A missing file has none.
func linesWithout(path, name string) (string, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("repos: read the git host key file: %w", err)
	}
	var out strings.Builder
	sc := bufio.NewScanner(strings.NewReader(string(b)))
	for sc.Scan() {
		line := sc.Text()
		if f := strings.Fields(line); len(f) == 0 || f[0] == name {
			continue
		}
		out.WriteString(line + "\n")
	}
	return out.String(), sc.Err()
}

func (s *Service) recordProjectEvent(ctx context.Context, tx *sql.Tx, project int64, action string, changes audit.Changes) error {
	var name string
	if err := tx.QueryRowContext(ctx, `SELECT name FROM projects WHERE id = ?`, project).Scan(&name); err != nil {
		return fmt.Errorf("repos: read the project's name: %w", err)
	}
	return audit.Record(ctx, tx, audit.Event{ProjectID: project, Action: action, SubjectType: "project",
		SubjectID: project, SubjectName: name, Changes: changes, At: s.now()})
}

func (s *Service) inTx(ctx context.Context, f func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("repos: begin: %w", err)
	}
	if err := f(tx); err != nil {
		if rerr := tx.Rollback(); rerr != nil && !errors.Is(rerr, sql.ErrTxDone) {
			err = errors.Join(err, rerr)
		}
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("repos: commit: %w", err)
	}
	return nil
}

// gitHostPort is a git host key's address and port.
type gitHostPort struct {
	host string
	port int
}

// loseGitHostKey removes, in tx, the git host key of the address and port
// of deleted repository u when no other repository of project is there,
// with project.git_host_key_invalidated when there was one. It returns
// the address and port whose line the caller drops from the git file once
// tx is committed, or nil.
func (s *Service) loseGitHostKey(ctx context.Context, tx *sql.Tx, project int64, u string) (*gitHostPort, error) {
	host, port, ok := sshHost(u)
	if !ok {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT url FROM repositories WHERE project_id = ?`, project)
	if err != nil {
		return nil, fmt.Errorf("repos: list the project's repositories: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var other string
		if err := rows.Scan(&other); err != nil {
			return nil, fmt.Errorf("repos: list the project's repositories: %w", err)
		}
		if h, p, ok := sshHost(other); ok && h == host && p == port {
			return nil, nil
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("repos: list the project's repositories: %w", err)
	}
	k, found, err := readGitKey(ctx, tx, project, host, port)
	if err != nil || !found {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM git_host_keys WHERE project_id = ? AND address = ? AND port = ?`, project, host, port); err != nil {
		return nil, fmt.Errorf("repos: remove the git host key of %s: %w", host, err)
	}
	if err := s.recordProjectEvent(ctx, tx, project, "project.git_host_key_invalidated", audit.Changes{
		"reason":               {nil, "repository_deleted"},
		"address":              {host, nil},
		"port":                 {port, nil},
		"host_key_fingerprint": {k.fp, ""},
	}); err != nil {
		return nil, err
	}
	return &gitHostPort{host, port}, nil
}

// dropGitLine removes the line of hp from project's git file, unless the
// key was confirmed again since the transaction that removed it.
func (s *Service) dropGitLine(ctx context.Context, project int64, hp gitHostPort) error {
	unlock := s.lockGitKeys(project)
	defer unlock()
	k, found, err := readGitKey(ctx, s.db, project, hp.host, hp.port)
	if err != nil {
		return err
	}
	if found && k.trusted {
		return nil
	}
	path := s.gitKeyFile(project)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	rest, err := linesWithout(path, servers.KnownHostsName(hp.host, hp.port))
	if err != nil {
		return err
	}
	_, err = servers.WriteKeyFile(path, rest)
	return err
}

// upgradeGitHostKeys looks once at each repository from before migration
// 0028 (docs/api-slice-7.md, "The repository's git host", "Upgrade"). No
// git host key was ever confirmed before D13, so a line in the old
// project-wide file makes the key seen, never confirmed. The old file is
// only read.
func (s *Service) upgradeGitHostKeys(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `SELECT id, project_id, url FROM repositories WHERE host_key_upgrade = 1 ORDER BY id`)
	if err != nil {
		return fmt.Errorf("repos: find repositories from before git host keys: %w", err)
	}
	type target struct {
		project int64
		gitHostPort
	}
	var (
		ids     []int64
		targets []target
		seen    = map[target]bool{}
	)
	for rows.Next() {
		var (
			id, project int64
			u           string
		)
		if err := rows.Scan(&id, &project, &u); err != nil {
			rows.Close()
			return fmt.Errorf("repos: find repositories from before git host keys: %w", err)
		}
		ids = append(ids, id)
		if host, port, ok := sshHost(u); ok {
			t := target{project, gitHostPort{host, port}}
			if !seen[t] {
				seen[t] = true
				targets = append(targets, t)
			}
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return fmt.Errorf("repos: find repositories from before git host keys: %w", err)
	}
	if len(ids) == 0 {
		return nil
	}
	need := 0
	for _, t := range targets {
		old := filepath.Join(s.dataDir, "projects", strconv.FormatInt(t.project, 10), "known_hosts")
		lines, err := servers.KnownHostsLines(old, t.host, t.port)
		if err != nil {
			return fmt.Errorf("repos: read the old known_hosts of project %d: %w", t.project, err)
		}
		if len(lines) > 0 {
			if _, err := s.db.ExecContext(ctx, `INSERT INTO git_host_keys (project_id, address, port, trusted, key_type, fingerprint)
				VALUES (?, ?, ?, 0, ?, ?) ON CONFLICT DO NOTHING`, t.project, t.host, t.port, lines[0].Type, lines[0].Fingerprint); err != nil {
				return fmt.Errorf("repos: upgrade the git host key of %s: %w", t.host, err)
			}
		}
		k, found, err := readGitKey(ctx, s.db, t.project, t.host, t.port)
		if err != nil {
			return err
		}
		if !found || !k.trusted {
			need++
		}
	}
	for _, id := range ids {
		if _, err := s.db.ExecContext(ctx, `UPDATE repositories SET host_key_upgrade = 0 WHERE id = ?`, id); err != nil {
			return fmt.Errorf("repos: upgrade repository %d: %w", id, err)
		}
	}
	if len(targets) > 0 {
		s.log.Info(fmt.Sprintf("host keys: %d git hosts from before need their host key confirmed in the repository's settings", need))
	}
	return nil
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
