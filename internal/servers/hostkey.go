package servers

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"mangest/internal/audit"
)

// Host key states of a server (docs/api-slice-7.md, "Host keys").
const (
	// HostKeyConfirmed: an admin confirmed the key for the server's present
	// address and port.
	HostKeyConfirmed = "confirmed"
	// HostKeyChanged: a key was confirmed and the server has since sent a
	// different one; nobody has decided yet (ruling D14).
	HostKeyChanged = "changed"
	// HostKeySeen: mangest had a key for the server from before ruling D13
	// that nobody confirmed.
	HostKeySeen = "seen"
	// HostKeyNone: neither. Always so for a local server.
	HostKeyNone = "none"
)

// ErrKeyscanMissing means ssh-keyscan is not installed on PATH.
var ErrKeyscanMissing = errors.New("ssh-keyscan is not on PATH")

// HostKeyMismatchError reports that the server did not send the key whose
// fingerprint an admin named.
type HostKeyMismatchError struct {
	Expected string
	Actual   []string
}

func (e *HostKeyMismatchError) Error() string {
	return fmt.Sprintf("host key fingerprint mismatch: expected %s, got %s", e.Expected, strings.Join(e.Actual, ", "))
}

// NamedServer names a server in an error's details.
type NamedServer struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// UntrustedError means ssh servers whose host key is not confirmed for
// their present address and port were about to be reached.
type UntrustedError struct {
	Servers []NamedServer
	// Changed is set when Servers are those whose confirmed key changed
	// (ruling D14) rather than those with none confirmed.
	Changed bool
}

func (e *UntrustedError) Error() string {
	names := make([]string, len(e.Servers))
	for i, s := range e.Servers {
		names[i] = s.Name
	}
	if e.Changed {
		return "host key changed: " + strings.Join(names, ", ")
	}
	return "host key not confirmed: " + strings.Join(names, ", ")
}

// ScannedKey is one key a server sent to ssh-keyscan.
type ScannedKey struct {
	Type            string `json:"type"`
	Fingerprint     string `json:"fingerprint"`
	SameAsConfirmed bool   `json:"same_as_confirmed"`
}

// HostKeyProbe is the answer of POST …/servers/{id}/host-key-probe.
type HostKeyProbe struct {
	ServerID             int64        `json:"server_id"`
	Host                 string       `json:"host"`
	Port                 int          `json:"port"`
	Keys                 []ScannedKey `json:"keys"`
	ConfirmedFingerprint string       `json:"confirmed_fingerprint"`
	SeenFingerprint      string       `json:"seen_fingerprint"`
}

// HostKeyResult is the answer of POST …/servers/{id}/trust-host-key.
type HostKeyResult struct {
	ServerID       int64    `json:"server_id"`
	Host           string   `json:"host"`
	Port           int      `json:"port"`
	Fingerprints   []string `json:"fingerprints"`
	HostKeyTrusted bool     `json:"host_key_trusted"`
	Fingerprint    string   `json:"fingerprint"`
	KeyType        string   `json:"key_type"`
	HostKeyState   string   `json:"host_key_state"`
}

var (
	fingerprintPattern = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)
	keyTypePattern     = regexp.MustCompile(`^[A-Za-z0-9@._+-]{1,64}$`)
)

// KeyConfirmed reports whether mangest may reach srv by ssh: a local
// server needs no key; an ssh server needs one confirmed for its present
// address and port.
func (srv Server) KeyConfirmed() bool {
	return srv.Connection != ConnectionSSH || srv.HostKeyState == HostKeyConfirmed
}

// keyState works out a server's host key state from its row. The key
// fields count only for the address and port they were stored for.
func keyState(srv Server, trusted bool) string {
	if srv.Connection != ConnectionSSH || srv.HostKeyFingerprint == "" ||
		srv.keyAddress != srv.Address || srv.keyPort != sshPort(srv.SSHPort) {
		return HostKeyNone
	}
	switch {
	case trusted && srv.HostKeyChangedFingerprint != "":
		return HostKeyChanged
	case trusted:
		return HostKeyConfirmed
	}
	return HostKeySeen
}

// readKeyTimes fills srv's confirmed and changed times from the row, and
// clears the fields its host key state does not show.
func readKeyTimes(srv *Server, confirmedAt, changedAt sql.NullString) error {
	confirmed := srv.HostKeyState == HostKeyConfirmed || srv.HostKeyState == HostKeyChanged
	if !confirmed {
		srv.HostKeyConfirmedBy = ""
	}
	if srv.HostKeyState != HostKeyChanged {
		srv.HostKeyChangedType, srv.HostKeyChangedFingerprint, srv.keyKept = "", "", false
	}
	var err error
	if confirmed {
		if srv.HostKeyConfirmedAt, err = parseTime(confirmedAt); err != nil {
			return fmt.Errorf("server %d: host_key_confirmed_at: %w", srv.ID, err)
		}
	}
	if srv.HostKeyState == HostKeyChanged {
		if srv.HostKeyChangedAt, err = parseTime(changedAt); err != nil {
			return fmt.Errorf("server %d: host_key_changed_at: %w", srv.ID, err)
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

// testAllowed reports whether a connection test may reach srv: its key is
// confirmed, or it changed and an admin kept the old one, against which
// ssh then checks it.
func (srv Server) testAllowed() bool {
	return srv.KeyConfirmed() || (srv.HostKeyState == HostKeyChanged && srv.keyKept)
}

func sshPort(p int) int {
	if p <= 0 {
		return DefaultSSHPort
	}
	return p
}

// knownHostsName is how ssh looks a host up in a known-hosts file.
func knownHostsName(address string, port int) string {
	if port == DefaultSSHPort {
		return address
	}
	return fmt.Sprintf("[%s]:%d", address, port)
}

// KeyFile is the file holding the confirmed host key of server id of
// project.
func KeyFile(dataDir string, project, id int64) string {
	return filepath.Join(dataDir, "projects", strconv.FormatInt(project, 10), "known_hosts.d", strconv.FormatInt(id, 10))
}

func (s *Service) keyFile(project, id int64) string { return KeyFile(s.dataDir, project, id) }

// HostKeyError is the *UntrustedError of a run on list, or nil when every
// ssh server's key is confirmed. Servers whose key changed come first: the
// error then names only them, with Changed set.
func HostKeyError(list []Server) error {
	var changed, unconfirmed []NamedServer
	for _, srv := range list {
		switch {
		case srv.KeyConfirmed():
		case srv.HostKeyState == HostKeyChanged:
			changed = append(changed, NamedServer{ID: srv.ID, Name: srv.Name})
		default:
			unconfirmed = append(unconfirmed, NamedServer{ID: srv.ID, Name: srv.Name})
		}
	}
	switch {
	case len(changed) > 0:
		return &UntrustedError{Servers: changed, Changed: true}
	case len(unconfirmed) > 0:
		return &UntrustedError{Servers: unconfirmed}
	}
	return nil
}

// CheckHostKeys reads each server of list again in tx and returns an
// *UntrustedError naming those whose key is no longer confirmed.
func CheckHostKeys(ctx context.Context, tx *sql.Tx, project int64, list []Server) error {
	now := make([]Server, 0, len(list))
	for _, srv := range list {
		cur, err := get(ctx, tx, project, srv.ID)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		now = append(now, cur)
	}
	return HostKeyError(now)
}

// RunKnownHosts is the known-hosts file of a run on list: the confirmed
// key of each ssh server, from its own file, and nothing else. A server
// whose key is not confirmed, or whose file is gone, makes it an
// *UntrustedError.
func RunKnownHosts(dataDir string, list []Server) ([]byte, error) {
	if err := HostKeyError(list); err != nil {
		return nil, err
	}
	var (
		out bytes.Buffer
		bad []NamedServer
	)
	for _, srv := range list {
		if srv.Connection != ConnectionSSH {
			continue
		}
		line, err := os.ReadFile(KeyFile(dataDir, srv.ProjectID, srv.ID))
		if err != nil || len(bytes.TrimSpace(line)) == 0 {
			bad = append(bad, NamedServer{ID: srv.ID, Name: srv.Name})
			continue
		}
		out.Write(bytes.TrimRight(line, "\n"))
		out.WriteByte('\n')
	}
	if len(bad) > 0 {
		return nil, &UntrustedError{Servers: bad}
	}
	return out.Bytes(), nil
}

// keyLine is one usable line of ssh-keyscan's output or of a known-hosts
// file.
type keyLine struct {
	hosts, typ, blob, fp string
}

// parseKeyLine reads "<hosts> <type> <base64>", or reports false for a
// comment, a marked line (@revoked, @cert-authority) or anything else.
func parseKeyLine(line string) (keyLine, bool) {
	fields := strings.Fields(line)
	if len(fields) < 3 || strings.HasPrefix(fields[0], "#") || strings.HasPrefix(fields[0], "@") {
		return keyLine{}, false
	}
	if !keyTypePattern.MatchString(fields[1]) {
		return keyLine{}, false
	}
	blob, err := base64.StdEncoding.DecodeString(fields[2])
	if err != nil || len(blob) == 0 {
		return keyLine{}, false
	}
	sum := sha256.Sum256(blob)
	return keyLine{hosts: fields[0], typ: fields[1], blob: fields[2],
		fp: "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])}, true
}

// sshServer returns server id of project, its port, or a *FieldError when
// it has no ssh host key.
func (s *Service) sshServer(ctx context.Context, project, id int64) (Server, int, error) {
	srv, err := s.Get(ctx, project, id)
	if err != nil {
		return Server{}, 0, err
	}
	if srv.Connection != ConnectionSSH || srv.Address == "" {
		return Server{}, 0, fieldError("server", "Only an ssh server has a host key to confirm. This one runs on the machine mangest runs on.")
	}
	if !validAddress(srv.Address) {
		return Server{}, 0, badHost()
	}
	return srv, sshPort(srv.SSHPort), nil
}

// scanHostKeys asks the server for its host keys. It writes nothing.
func scanHostKeys(ctx context.Context, address string, port int) ([]keyLine, error) {
	// An address from before the rule, or from a file, could be read by
	// ssh-keyscan as an option or by a known-hosts file as a pattern.
	if !validAddress(address) {
		return nil, badHost()
	}
	path, err := exec.LookPath("ssh-keyscan")
	if err != nil {
		return nil, ErrKeyscanMissing
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	out, runErr := exec.CommandContext(ctx, path, "-p", strconv.Itoa(port), "-T", "10", "--", address).CombinedOutput()
	var keys []keyLine
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		if k, ok := parseKeyLine(sc.Text()); ok {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		if runErr != nil {
			return nil, fieldError("host_key", "mangest could not read a host key from %s on port %d (%s). Check the address and port, and that the server is on.", address, port, truncate(strings.TrimSpace(string(out)), 512))
		}
		return nil, fieldError("host_key", "%s on port %d sent no SSH host key. Check the address and port, and that the server accepts SSH connections.", address, port)
	}
	return keys, nil
}

func badHost() *FieldError {
	return fieldError("address", "address must be a host name or an IP address, such as web-1.example.com or 192.0.2.10.")
}

func fingerprints(keys []keyLine) []string {
	out := []string{}
	for _, k := range keys {
		if !containsString(out, k.fp) {
			out = append(out, k.fp)
		}
	}
	return out
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// scanServerHostKeys asks the server for its host keys. In required or
// configured auto isolation, it always uses a credential-free,
// checkout-free sandbox unit and never falls back to direct ssh-keyscan.
func (s *Service) scanServerHostKeys(ctx context.Context, address string, port int) ([]keyLine, error) {
	if !validAddress(address) {
		return nil, badHost()
	}
	reads, err := s.reads.Select(s.isolation)
	if err != nil {
		return nil, err
	}
	if reads == nil {
		return scanHostKeys(ctx, address, port)
	}
	lines, err := reads.SSHKeyscan(ctx, address, port)
	if err != nil {
		return nil, err
	}
	var keys []keyLine
	for _, line := range lines {
		if k, ok := parseKeyLine(line); ok {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return nil, fieldError("host_key", "%s on port %d sent no SSH host key. Check the address and port, and that the server accepts SSH connections.", address, port)
	}
	return keys, nil
}

// ProbeHostKey scans a server's host keys. It writes no file; a changed key
// it sees is recorded (noteKeys).
func (s *Service) ProbeHostKey(ctx context.Context, project, id int64) (HostKeyProbe, error) {
	srv, port, err := s.sshServer(ctx, project, id)
	if err != nil {
		return HostKeyProbe{}, err
	}
	keys, err := s.scanServerHostKeys(ctx, srv.Address, port)
	if err != nil {
		return HostKeyProbe{}, err
	}
	if err := s.noteKeys(ctx, project, srv, keys, "scan"); err != nil {
		return HostKeyProbe{}, err
	}
	p := HostKeyProbe{ServerID: id, Host: srv.Address, Port: port, Keys: []ScannedKey{}}
	switch srv.HostKeyState {
	case HostKeyConfirmed, HostKeyChanged:
		p.ConfirmedFingerprint = srv.HostKeyFingerprint
	case HostKeySeen:
		p.SeenFingerprint = srv.HostKeyFingerprint
	}
	seen := map[string]bool{}
	for _, k := range keys {
		if !seen[k.fp] {
			seen[k.fp] = true
			p.Keys = append(p.Keys, ScannedKey{Type: k.typ, Fingerprint: k.fp,
				SameAsConfirmed: p.ConfirmedFingerprint != "" && k.fp == p.ConfirmedFingerprint})
		}
	}
	return p, nil
}

// noteKeys records that srv, as read before its scan, changed when keys,
// what the scan returned, hold none of its confirmed key and not the
// changed key already recorded (docs/api-slice-7.md, "A changed key").
// foundBy says how mangest came to scan it.
func (s *Service) noteKeys(ctx context.Context, project int64, srv Server, keys []keyLine, foundBy string) error {
	if srv.HostKeyState != HostKeyConfirmed && srv.HostKeyState != HostKeyChanged {
		return nil
	}
	fps := fingerprints(keys)
	if len(keys) == 0 || containsString(fps, srv.HostKeyFingerprint) ||
		(srv.HostKeyState == HostKeyChanged && containsString(fps, srv.HostKeyChangedFingerprint)) {
		return nil
	}
	key := keys[0]
	for _, k := range keys {
		if k.typ == srv.HostKeyType {
			key = k
			break
		}
	}
	unlock := s.lockKey(srv.ID)
	defer unlock()
	return s.inTx(ctx, func(tx *sql.Tx) error {
		cur, err := get(ctx, tx, project, srv.ID)
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		// Decided, moved or seen by another scan meanwhile: what this scan
		// saw is not news about the key as it is now.
		if cur.HostKeyState != srv.HostKeyState || cur.HostKeyFingerprint != srv.HostKeyFingerprint ||
			cur.HostKeyChangedFingerprint != srv.HostKeyChangedFingerprint {
			return nil
		}
		now := s.now().UTC().Truncate(time.Second)
		if _, err := tx.ExecContext(ctx, `UPDATE servers SET host_key_changed_type = ?, host_key_changed_fingerprint = ?,
			host_key_changed_at = ?, host_key_kept_at = NULL WHERE id = ?`, key.typ, key.fp, now.Format(time.RFC3339), srv.ID); err != nil {
			return fmt.Errorf("servers: record the changed host key of server %d: %w", srv.ID, err)
		}
		return audit.Record(ctx, tx, audit.Event{
			ProjectID:   project,
			Action:      "server.host_key_changed",
			SubjectType: "server",
			SubjectID:   srv.ID,
			SubjectName: cur.Name,
			Changes: audit.Changes{
				"host_key_fingerprint": {cur.HostKeyFingerprint, key.fp},
				"host_key_type":        {cur.HostKeyType, key.typ},
				"found_by":             {nil, foundBy},
			},
			At: now,
		})
	})
}

// SeeHostKeys scans once each server of project in ids whose key is
// confirmed or changed, after ssh refused it over its host key, and
// records a change it finds. foundBy is how mangest came to scan. A scan
// that fails is returned, joined with the others, and changes nothing.
func (s *Service) SeeHostKeys(ctx context.Context, project int64, ids []int64, foundBy string) error {
	var errs []error
	for _, id := range ids {
		errs = append(errs, s.seeHostKey(ctx, project, id, foundBy))
	}
	return errors.Join(errs...)
}

func (s *Service) seeHostKey(ctx context.Context, project, id int64, foundBy string) error {
	srv, err := s.Get(ctx, project, id)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if srv.HostKeyState != HostKeyConfirmed && srv.HostKeyState != HostKeyChanged {
		return nil
	}
	keys, err := s.scanServerHostKeys(ctx, srv.Address, sshPort(srv.SSHPort))
	if err != nil {
		return fmt.Errorf("servers: scan %s after ssh refused its host key: %w", srv.Name, err)
	}
	return s.noteKeys(ctx, project, srv, keys, foundBy)
}

// TrustHostKey confirms the host key of a server whose fingerprint an
// admin named. mangest scans the server again and writes only the line of
// that key, under the server's own address and port, to the server's own
// file; then it records the key on the row with server.host_key_trusted.
func (s *Service) TrustHostKey(ctx context.Context, project, id int64, fingerprint string) (HostKeyResult, error) {
	if fingerprint == "" || strings.TrimSpace(fingerprint) == "" {
		return HostKeyResult{}, fieldError("fingerprint", "fingerprint is required. Give the SHA256 fingerprint of the server's host key, as ssh-keygen -lf prints it on the server.")
	}
	if !fingerprintPattern.MatchString(fingerprint) {
		return HostKeyResult{}, fieldError("fingerprint", "fingerprint must be SHA256: followed by 43 letters, digits, + or /, as ssh-keygen -lf prints it.")
	}
	srv, port, err := s.sshServer(ctx, project, id)
	if err != nil {
		return HostKeyResult{}, err
	}
	// Naming the confirmed key of a changed server keeps it: what the server
	// sends now does not matter (ruling D14).
	if srv.HostKeyState == HostKeyChanged && fingerprint == srv.HostKeyFingerprint {
		return s.keepHostKey(ctx, project, srv, port)
	}
	keys, err := s.scanServerHostKeys(ctx, srv.Address, port)
	if err != nil {
		return HostKeyResult{}, err
	}
	var key *keyLine
	for i := range keys {
		if keys[i].fp == fingerprint {
			key = &keys[i]
			break
		}
	}
	if key == nil {
		return HostKeyResult{}, &HostKeyMismatchError{Expected: fingerprint, Actual: fingerprints(keys)}
	}
	line := knownHostsName(srv.Address, port) + " " + key.typ + " " + key.blob + "\n"

	unlock := s.lockKey(id)
	defer unlock()
	restore, err := writeKeyFile(s.keyFile(project, id), line)
	if err != nil {
		return HostKeyResult{}, err
	}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		cur, err := get(ctx, tx, project, id)
		if err != nil {
			return err
		}
		// The scan took up to 15 seconds; a key scanned at an address the
		// server no longer has is not its key.
		if cur.Connection != ConnectionSSH || cur.Address != srv.Address || sshPort(cur.SSHPort) != port {
			return &HostKeyMismatchError{Expected: fingerprint, Actual: []string{}}
		}
		var old struct {
			fp, typ, address string
			port             int
		}
		if cur.HostKeyState == HostKeyConfirmed || cur.HostKeyState == HostKeyChanged {
			old.fp, old.typ, old.address, old.port = cur.HostKeyFingerprint, cur.HostKeyType, cur.keyAddress, cur.keyPort
		}
		// The subquery leaves confirmed_by NULL for mangest or a person no
		// longer recorded.
		if _, err := tx.ExecContext(ctx, `UPDATE servers SET host_key_trusted = 1, host_key_fingerprint = ?,
			host_key_type = ?, host_key_address = ?, host_key_port = ?, host_key_upgrade = 0,
			host_key_confirmed_at = ?, host_key_confirmed_by = (SELECT id FROM users WHERE id = ?),
			host_key_changed_type = '', host_key_changed_fingerprint = '', host_key_changed_at = NULL, host_key_kept_at = NULL
			WHERE project_id = ? AND id = ?`, fingerprint, key.typ, srv.Address, port,
			s.now().UTC().Truncate(time.Second).Format(time.RFC3339), audit.ActorOf(ctx).UserID, project, id); err != nil {
			return fmt.Errorf("servers: record the confirmed host key: %w", err)
		}
		return audit.Record(ctx, tx, audit.Event{
			ProjectID:   project,
			Action:      "server.host_key_trusted",
			SubjectType: "server",
			SubjectID:   id,
			SubjectName: cur.Name,
			Changes: audit.Changes{
				"host_key_fingerprint": {old.fp, fingerprint},
				"host_key_type":        {old.typ, key.typ},
				"address":              {old.address, srv.Address},
				"ssh_port":             {old.port, port},
			},
			At: s.now(),
		})
	})
	if err != nil {
		if rerr := restore(); rerr != nil {
			err = errors.Join(err, fmt.Errorf("servers: put the previous host key file back: %w", rerr))
		}
		return HostKeyResult{}, err
	}
	return HostKeyResult{
		ServerID:       id,
		Host:           srv.Address,
		Port:           port,
		Fingerprints:   fingerprints(keys),
		HostKeyTrusted: true,
		Fingerprint:    fingerprint,
		KeyType:        key.typ,
		HostKeyState:   HostKeyConfirmed,
	}, nil
}

// keepHostKey records that an admin kept the confirmed key of changed
// server srv, with server.host_key_kept. The server stays changed, so runs
// stay refused; its connection test may run again, against the kept key.
func (s *Service) keepHostKey(ctx context.Context, project int64, srv Server, port int) (HostKeyResult, error) {
	unlock := s.lockKey(srv.ID)
	defer unlock()
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		cur, err := get(ctx, tx, project, srv.ID)
		if err != nil {
			return err
		}
		if cur.HostKeyState != HostKeyChanged || cur.HostKeyFingerprint != srv.HostKeyFingerprint {
			// Moved, or decided by someone else, since it was read.
			return &HostKeyMismatchError{Expected: srv.HostKeyFingerprint, Actual: []string{}}
		}
		now := s.now().UTC().Truncate(time.Second)
		if _, err := tx.ExecContext(ctx, `UPDATE servers SET host_key_kept_at = ? WHERE id = ?`, now.Format(time.RFC3339), srv.ID); err != nil {
			return fmt.Errorf("servers: record the kept host key: %w", err)
		}
		return audit.Record(ctx, tx, audit.Event{
			ProjectID:   project,
			Action:      "server.host_key_kept",
			SubjectType: "server",
			SubjectID:   srv.ID,
			SubjectName: cur.Name,
			Changes: audit.Changes{
				"kept_fingerprint":    {nil, cur.HostKeyFingerprint},
				"refused_fingerprint": {nil, cur.HostKeyChangedFingerprint},
			},
			At: now,
		})
	})
	if err != nil {
		return HostKeyResult{}, err
	}
	return HostKeyResult{ServerID: srv.ID, Host: srv.Address, Port: port, Fingerprints: []string{},
		Fingerprint: srv.HostKeyFingerprint, KeyType: srv.HostKeyType, HostKeyState: HostKeyChanged}, nil
}

// clearChange clears, in tx, the changed mark of server srv after a
// connection test whose login passed following a keep: ssh accepted the
// kept key, so the server sends it again. It records
// server.host_key_change_cleared.
func clearChange(ctx context.Context, tx *sql.Tx, project int64, srv Server, at time.Time) error {
	if _, err := tx.ExecContext(ctx, `UPDATE servers SET host_key_changed_type = '', host_key_changed_fingerprint = '',
		host_key_changed_at = NULL, host_key_kept_at = NULL WHERE id = ?`, srv.ID); err != nil {
		return fmt.Errorf("servers: clear the changed host key of server %d: %w", srv.ID, err)
	}
	return audit.Record(ctx, tx, audit.Event{
		ProjectID:   project,
		Action:      "server.host_key_change_cleared",
		SubjectType: "server",
		SubjectID:   srv.ID,
		SubjectName: srv.Name,
		Changes: audit.Changes{
			"host_key_changed_fingerprint": {srv.HostKeyChangedFingerprint, ""},
			"reason":                       {nil, "connection_test_passed"},
		},
		At: at,
	})
}

// writeKeyFile replaces path with content, through a temporary file in the
// same folder, and returns how to put back what was there before.
func writeKeyFile(path, content string) (restore func() error, err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("servers: create the host key folder: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("servers: host key folder: %w", err)
	}
	prev, err := os.ReadFile(path)
	had := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("servers: read the host key file: %w", err)
	}
	if err := replaceFile(path, []byte(content)); err != nil {
		return nil, err
	}
	return func() error {
		if had {
			return replaceFile(path, prev)
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}, nil
}

func replaceFile(path string, content []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".key-*")
	if err != nil {
		return fmt.Errorf("servers: write the host key file: %w", err)
	}
	name := tmp.Name()
	_, werr := tmp.Write(content)
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr); err != nil {
		_ = os.Remove(name)
		return fmt.Errorf("servers: write the host key file: %w", err)
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return fmt.Errorf("servers: write the host key file: %w", err)
	}
	return nil
}

// lockKey holds the key file of server id until the returned function is
// called, so two writers of it never interleave.
func (s *Service) lockKey(id int64) func() {
	m, _ := s.keyLocks.LoadOrStore(id, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// DropHostKeys deletes the key file of each server of project in ids that
// no longer exists or whose key is not confirmed. A caller that cleared
// keys in a transaction calls it once that transaction is committed.
func (s *Service) DropHostKeys(ctx context.Context, project int64, ids ...int64) error {
	var errs []error
	for _, id := range ids {
		errs = append(errs, s.dropHostKey(ctx, project, id))
	}
	return errors.Join(errs...)
}

func (s *Service) dropHostKey(ctx context.Context, project, id int64) error {
	unlock := s.lockKey(id)
	defer unlock()
	srv, err := s.Get(ctx, project, id)
	switch {
	case errors.Is(err, ErrNotFound):
	case err != nil:
		return err
	case srv.HostKeyState == HostKeyConfirmed:
		// Confirmed again since the change that cleared it.
		return nil
	}
	if err := os.Remove(s.keyFile(project, id)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("servers: delete the host key file of server %d: %w", id, err)
	}
	return nil
}

// keyPlace is what a host key belongs to.
type keyPlace struct {
	connection, address string
	port                int
}

// lostReason is why a server whose place changed from a to b loses its
// key, or "" when it does not.
func lostReason(a, b keyPlace) string {
	switch {
	case a.connection != b.connection:
		return "connection_changed"
	case a.address != b.address:
		return "address_changed"
	case sshPort(a.port) != sshPort(b.port) && a.connection == ConnectionSSH:
		return "port_changed"
	}
	return ""
}

// loseHostKey clears the key fields of server id in tx when its place
// changed from before to after, with server.host_key_invalidated when it
// had a key to lose. It reports whether it cleared them; the caller then
// drops the server's file once tx is committed.
func loseHostKey(ctx context.Context, tx *sql.Tx, project, id int64, name string, before, after keyPlace, at time.Time) (bool, error) {
	reason := lostReason(before, after)
	if reason == "" {
		return false, nil
	}
	var (
		trusted bool
		fp      string
	)
	if err := tx.QueryRowContext(ctx, `SELECT host_key_trusted, host_key_fingerprint FROM servers WHERE id = ?`, id).
		Scan(&trusted, &fp); err != nil {
		return false, fmt.Errorf("servers: read the host key of server %d: %w", id, err)
	}
	// The facts were read from the old place, so they go with the key
	// (docs/api-slice-8.md, "Lost with the host key").
	if _, err := tx.ExecContext(ctx, `UPDATE servers SET host_key_trusted = 0, host_key_fingerprint = '',
		host_key_type = '', host_key_address = '', host_key_port = 0, facts_json = NULL,
		host_key_confirmed_at = NULL, host_key_confirmed_by = NULL, host_key_changed_type = '',
		host_key_changed_fingerprint = '', host_key_changed_at = NULL, host_key_kept_at = NULL WHERE id = ?`, id); err != nil {
		return false, fmt.Errorf("servers: clear the host key of server %d: %w", id, err)
	}
	if !trusted && fp == "" {
		return true, nil
	}
	return true, audit.Record(ctx, tx, audit.Event{
		ProjectID:   project,
		Action:      "server.host_key_invalidated",
		SubjectType: "server",
		SubjectID:   id,
		SubjectName: name,
		Changes:     audit.Changes{"reason": {nil, reason}, "host_key_fingerprint": {fp, ""}},
		At:          at,
	})
}

// oldServer is an ssh server from before migration 0027, for the
// upgrade to look at.
type oldServer struct {
	id, project int64
	address     string
	port        int
	trusted     bool
	fp          string
}

// upgradeHostKeys looks once at each ssh server from before migration
// 0027 (docs/api-slice-7.md, "Upgrade"). The old project-wide file is
// read, never written. A trusted row whose key is on its address's line
// keeps that one line in its own file; any other line found makes the
// server "seen"; no line, "none".
func (s *Service) upgradeHostKeys(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `SELECT id, project_id, address, ssh_port, host_key_trusted, host_key_fingerprint
		FROM servers WHERE host_key_upgrade = 1 AND connection = 'ssh' ORDER BY id`)
	if err != nil {
		return fmt.Errorf("servers: find servers from before host keys: %w", err)
	}
	var list []oldServer
	for rows.Next() {
		var l oldServer
		if err := rows.Scan(&l.id, &l.project, &l.address, &l.port, &l.trusted, &l.fp); err != nil {
			rows.Close()
			return fmt.Errorf("servers: find servers from before host keys: %w", err)
		}
		list = append(list, l)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("servers: find servers from before host keys: %w", err)
	}
	rows.Close()
	if len(list) == 0 {
		return nil
	}
	files := map[int64][]keyLine{}
	need := 0
	for _, l := range list {
		lines, ok := files[l.project]
		if !ok {
			if lines, err = s.oldKnownHosts(l.project); err != nil {
				return err
			}
			files[l.project] = lines
		}
		confirmed, err := s.upgradeOne(ctx, l, lines)
		if err != nil {
			return err
		}
		if !confirmed {
			need++
		}
	}
	s.log.Info(fmt.Sprintf("host keys: %d of %d servers from before need their host key confirmed on the Servers page", need, len(list)))
	return nil
}

// oldKnownHosts reads the key lines of project's old project-wide file.
// Hashed host names are kept as they are and so match no server.
func (s *Service) oldKnownHosts(project int64) ([]keyLine, error) {
	lines, err := readKnownHosts(filepath.Join(s.dataDir, "projects", strconv.FormatInt(project, 10), "known_hosts"))
	if err != nil {
		return nil, fmt.Errorf("servers: read the old known_hosts of project %d: %w", project, err)
	}
	return lines, nil
}

// readKnownHosts reads the key lines of the known-hosts file at path; a
// missing file holds none.
func readKnownHosts(path string) ([]keyLine, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []keyLine
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		if k, ok := parseKeyLine(sc.Text()); ok {
			out = append(out, k)
		}
	}
	return out, sc.Err()
}

// upgradeOne looks at one server and reports whether it stays confirmed.
func (s *Service) upgradeOne(ctx context.Context, l oldServer, lines []keyLine) (bool, error) {
	port := sshPort(l.port)
	name := knownHostsName(l.address, port)
	var found []keyLine
	for _, k := range lines {
		if containsString(strings.Split(k.hosts, ","), name) {
			found = append(found, k)
		}
	}
	var keep *keyLine
	for i := range found {
		if l.trusted && l.fp != "" && found[i].fp == l.fp {
			keep = &found[i]
			break
		}
	}
	unlock := s.lockKey(l.id)
	defer unlock()
	path := s.keyFile(l.project, l.id)
	if keep == nil {
		fp, typ, address := "", "", ""
		kport := 0
		if len(found) > 0 {
			fp, typ, address, kport = found[0].fp, found[0].typ, l.address, port
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE servers SET host_key_trusted = 0, host_key_fingerprint = ?,
			host_key_type = ?, host_key_address = ?, host_key_port = ?, host_key_upgrade = 0 WHERE id = ?`,
			fp, typ, address, kport, l.id); err != nil {
			return false, fmt.Errorf("servers: upgrade the host key of server %d: %w", l.id, err)
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, fmt.Errorf("servers: upgrade the host key of server %d: %w", l.id, err)
		}
		return false, nil
	}
	restore, err := writeKeyFile(path, name+" "+keep.typ+" "+keep.blob+"\n")
	if err != nil {
		return false, err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE servers SET host_key_type = ?, host_key_address = ?, host_key_port = ?,
		host_key_upgrade = 0 WHERE id = ?`, keep.typ, l.address, port, l.id); err != nil {
		if rerr := restore(); rerr != nil {
			err = errors.Join(err, rerr)
		}
		return false, fmt.Errorf("servers: upgrade the host key of server %d: %w", l.id, err)
	}
	return true, nil
}

// ValidHost reports whether a is a host name or an IP address.
func ValidHost(a string) bool { return validAddress(a) }
