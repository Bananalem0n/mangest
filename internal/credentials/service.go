package credentials

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"mangest/internal/audit"
	"mangest/internal/secrets"
)

const (
	KindSSHKey         = "ssh_key"
	KindBecomePassword = "become_password"
	KindVaultPassword  = "vault_password"
	KindGitSSHKey      = "git_ssh_key"
	KindGitToken       = "git_token"
	KindSecret         = "secret"
)

// AllKinds lists every supported credential kind.
var AllKinds = []string{
	KindSSHKey,
	KindBecomePassword,
	KindVaultPassword,
	KindGitSSHKey,
	KindGitToken,
	KindSecret,
}

// ValidKind reports whether kind is one of the 6 supported credential kinds.
func ValidKind(kind string) bool {
	return slices.Contains(AllKinds, kind)
}

// IsSSHKeyKind reports whether kind stores an SSH private key.
func IsSSHKeyKind(kind string) bool {
	return kind == KindSSHKey || kind == KindGitSSHKey
}

var (
	// ErrNotFound means the project has no credential with the id.
	ErrNotFound = errors.New("no such credential")
)

// FieldError reports invalid caller input for a credential field.
type FieldError struct {
	Field   string
	Message string
}

func (e *FieldError) Error() string { return e.Message }

// NameTakenError reports a duplicate credential name within the project.
type NameTakenError struct {
	Name string
}

func (e *NameTakenError) Error() string {
	return fmt.Sprintf("a credential named %q already exists in this project", e.Name)
}

// UsedBy counts project resources referencing a credential.
type UsedBy struct {
	Servers          int `json:"servers"`
	InventorySources int `json:"inventory_sources"`
	Repositories     int `json:"repositories"`
	TaskFields       int `json:"task_fields"`
	Webhooks         int `json:"webhooks"`
}

// Total returns the total number of references to the credential.
func (u UsedBy) Total() int {
	return u.Servers + u.InventorySources + u.Repositories + u.TaskFields + u.Webhooks
}

// InUseError prevents deleting a credential still referenced by project objects.
type InUseError struct {
	UsedBy UsedBy
}

func (e *InUseError) Error() string {
	return "credential is still in use"
}

// KindMismatchError indicates a credential exists in the project but has the wrong kind.
type KindMismatchError struct {
	Expected []string
	Actual   string
}

func (e *KindMismatchError) Error() string {
	return fmt.Sprintf("credential has kind %s, expected %s", e.Actual, strings.Join(e.Expected, " or "))
}

// Credential is the public metadata view of a stored credential. It never
// contains plaintext or ciphertext.
type Credential struct {
	ID          int64     `json:"id"`
	ProjectID   int64     `json:"project_id"`
	Name        string    `json:"name"`
	Kind        string    `json:"kind"`
	Fingerprint string    `json:"fingerprint"`
	CreatedBy   *int64    `json:"created_by"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
	UsedBy      *UsedBy   `json:"used_by,omitempty"`
}

// Service manages encrypted credentials in SQLite.
type Service struct {
	db  *sql.DB
	key *secrets.Key
	now func() time.Time
}

// New constructs a credential Service backed by db and sealed with key.
func New(db *sql.DB, key *secrets.Key) (*Service, error) {
	if key == nil {
		return nil, errors.New("credentials: master key is required")
	}
	return &Service{db: db, key: key, now: time.Now}, nil
}

// Create stores a new encrypted credential in project.
func (s *Service) Create(ctx context.Context, project int64, name, kind, value string) (Credential, error) {
	cleanName, err := validateName(name)
	if err != nil {
		return Credential{}, err
	}
	if !ValidKind(kind) {
		return Credential{}, &FieldError{
			Field:   "kind",
			Message: "Choose one of ssh_key, become_password, vault_password, git_ssh_key, git_token, or secret.",
		}
	}
	plainBytes, fingerprint, err := prepareSecret(kind, value)
	if err != nil {
		return Credential{}, err
	}
	defer secrets.Zero(plainBytes)

	now := s.now().UTC().Truncate(time.Second)
	nowStr := now.Format(time.RFC3339)
	actor := audit.ActorOf(ctx)
	var createdBy any
	var createdByPtr *int64
	if actor.UserID != 0 {
		uid := actor.UserID
		createdBy = uid
		createdByPtr = &uid
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Credential{}, fmt.Errorf("credentials: begin create: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `INSERT INTO credentials
		(project_id, name, kind, ciphertext, nonce, fingerprint, created_by, created_at, updated_at)
		VALUES (?, ?, ?, X'', X'', ?, ?, ?, ?)`,
		project, cleanName, kind, fingerprint, createdBy, nowStr, nowStr)
	if err != nil {
		if isUniqueConstraint(err) {
			return Credential{}, &NameTakenError{Name: cleanName}
		}
		return Credential{}, fmt.Errorf("credentials: insert: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Credential{}, fmt.Errorf("credentials: read inserted id: %w", err)
	}
	ct, nonce, err := s.key.Seal(plainBytes, secrets.AAD(project, id, kind))
	if err != nil {
		return Credential{}, fmt.Errorf("credentials: seal: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE credentials SET ciphertext = ?, nonce = ? WHERE id = ?`, ct, nonce, id); err != nil {
		return Credential{}, fmt.Errorf("credentials: save ciphertext: %w", err)
	}
	if err := audit.Record(ctx, tx, audit.Event{
		ProjectID:   project,
		Action:      "credential.created",
		SubjectType: "credential",
		SubjectID:   id,
		SubjectName: cleanName,
		Changes:     audit.Changes{"kind": [2]any{nil, kind}},
		At:          now,
	}); err != nil {
		return Credential{}, err
	}
	if err := tx.Commit(); err != nil {
		return Credential{}, fmt.Errorf("credentials: commit create: %w", err)
	}
	return Credential{
		ID:          id,
		ProjectID:   project,
		Name:        cleanName,
		Kind:        kind,
		Fingerprint: fingerprint,
		CreatedBy:   createdByPtr,
		CreatedAt:   now,
		UpdatedAt:   now,
	}, nil
}

// List returns metadata for credentials in project, optionally filtered by kind.
func (s *Service) List(ctx context.Context, project int64, kind string) ([]Credential, error) {
	if kind != "" && !ValidKind(kind) {
		return nil, &FieldError{Field: "kind", Message: "Unknown credential kind filter."}
	}
	query := `SELECT id, project_id, name, kind, fingerprint, created_by, created_at, updated_at
		FROM credentials WHERE project_id = ?`
	args := []any{project}
	if kind != "" {
		query += ` AND kind = ?`
		args = append(args, kind)
	}
	query += ` ORDER BY name, id`

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("credentials: list: %w", err)
	}
	defer rows.Close()
	out := []Credential{}
	for rows.Next() {
		c, err := scanCredential(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("credentials: list: %w", err)
	}
	return out, nil
}

// Get returns metadata and reference counts for one credential in project.
func (s *Service) Get(ctx context.Context, project, id int64) (Credential, error) {
	row := s.db.QueryRowContext(ctx, `SELECT id, project_id, name, kind, fingerprint, created_by, created_at, updated_at
		FROM credentials WHERE project_id = ? AND id = ?`, project, id)
	c, err := scanCredential(row)
	if err != nil {
		return Credential{}, err
	}
	used, err := s.usedBy(ctx, s.db, id)
	if err != nil {
		return Credential{}, err
	}
	c.UsedBy = &used
	return c, nil
}

// Update changes a credential's name and/or rotates its stored secret value.
func (s *Service) Update(ctx context.Context, project, id int64, name, value *string) (Credential, error) {
	if name == nil && value == nil {
		return s.Get(ctx, project, id)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Credential{}, fmt.Errorf("credentials: begin update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	row := tx.QueryRowContext(ctx, `SELECT id, project_id, name, kind, fingerprint, created_by, created_at, updated_at
		FROM credentials WHERE project_id = ? AND id = ?`, project, id)
	c, err := scanCredential(row)
	if err != nil {
		return Credential{}, err
	}

	changes := audit.Changes{}
	newName := c.Name
	if name != nil {
		cleanName, err := validateName(*name)
		if err != nil {
			return Credential{}, err
		}
		changes.Note("name", c.Name, cleanName)
		newName = cleanName
	}

	now := s.now().UTC().Truncate(time.Second)
	nowStr := now.Format(time.RFC3339)

	if value != nil {
		plainBytes, fingerprint, err := prepareSecret(c.Kind, *value)
		if err != nil {
			return Credential{}, err
		}
		ct, nonce, sealErr := s.key.Seal(plainBytes, secrets.AAD(project, id, c.Kind))
		secrets.Zero(plainBytes)
		if sealErr != nil {
			return Credential{}, fmt.Errorf("credentials: seal: %w", sealErr)
		}
		// A new value moves value_version, which bindings hold: an approval
		// made with the old value holds (docs/api-execution.md, O3). The
		// value itself is never part of a binding.
		if _, err := tx.ExecContext(ctx, `UPDATE credentials SET name = ?, ciphertext = ?, nonce = ?, fingerprint = ?, updated_at = ?,
			value_version = value_version + 1
			WHERE project_id = ? AND id = ?`, newName, ct, nonce, fingerprint, nowStr, project, id); err != nil {
			if isUniqueConstraint(err) {
				return Credential{}, &NameTakenError{Name: newName}
			}
			return Credential{}, fmt.Errorf("credentials: update: %w", err)
		}
		c.Fingerprint = fingerprint
		changes["rotated"] = [2]any{false, true}
	} else {
		if _, err := tx.ExecContext(ctx, `UPDATE credentials SET name = ?, updated_at = ? WHERE project_id = ? AND id = ?`,
			newName, nowStr, project, id); err != nil {
			if isUniqueConstraint(err) {
				return Credential{}, &NameTakenError{Name: newName}
			}
			return Credential{}, fmt.Errorf("credentials: rename: %w", err)
		}
	}

	if len(changes) > 0 {
		if err := audit.Record(ctx, tx, audit.Event{
			ProjectID:   project,
			Action:      "credential.updated",
			SubjectType: "credential",
			SubjectID:   id,
			SubjectName: newName,
			Changes:     changes,
			At:          now,
		}); err != nil {
			return Credential{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Credential{}, fmt.Errorf("credentials: commit update: %w", err)
	}
	c.Name = newName
	c.UpdatedAt = now
	return c, nil
}

// Delete removes an unused credential from project.
func (s *Service) Delete(ctx context.Context, project, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("credentials: begin delete: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var name string
	err = tx.QueryRowContext(ctx, `SELECT name FROM credentials WHERE project_id = ? AND id = ?`, project, id).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("credentials: read before delete: %w", err)
	}
	used, err := s.usedBy(ctx, tx, id)
	if err != nil {
		return err
	}
	if used.Total() > 0 {
		return &InUseError{UsedBy: used}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM credentials WHERE project_id = ? AND id = ?`, project, id); err != nil {
		return fmt.Errorf("credentials: delete: %w", err)
	}
	if err := audit.Record(ctx, tx, audit.Event{
		ProjectID:   project,
		Action:      "credential.deleted",
		SubjectType: "credential",
		SubjectID:   id,
		SubjectName: name,
	}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("credentials: commit delete: %w", err)
	}
	return nil
}

// ValidateRef verifies that credential id exists in project and, if allowedKinds
// is non-empty, matches one of them. Returns its kind.
func (s *Service) ValidateRef(ctx context.Context, project, id int64, allowedKinds ...string) (string, error) {
	var kind string
	err := s.db.QueryRowContext(ctx, `SELECT kind FROM credentials WHERE project_id = ? AND id = ?`, project, id).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("credentials: check reference: %w", err)
	}
	if len(allowedKinds) > 0 && !slices.Contains(allowedKinds, kind) {
		return "", &KindMismatchError{Expected: allowedKinds, Actual: kind}
	}
	return kind, nil
}

// Resolve decrypts and returns a credential's (kind, plaintext) for runtime execution.
func (s *Service) Resolve(ctx context.Context, project, id int64, allowedKinds ...string) (string, string, error) {
	var (
		kind string
		ct   []byte
		n    []byte
	)
	err := s.db.QueryRowContext(ctx, `SELECT kind, ciphertext, nonce FROM credentials WHERE project_id = ? AND id = ?`, project, id).
		Scan(&kind, &ct, &n)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", ErrNotFound
	}
	if err != nil {
		return "", "", fmt.Errorf("credentials: load secret: %w", err)
	}
	if len(allowedKinds) > 0 && !slices.Contains(allowedKinds, kind) {
		return "", "", &KindMismatchError{Expected: allowedKinds, Actual: kind}
	}
	plain, err := s.key.Open(ct, n, secrets.AAD(project, id, kind))
	if err != nil {
		return "", "", fmt.Errorf("credentials: %w", err)
	}
	out := string(plain)
	secrets.Zero(plain)
	return kind, out, nil
}

type queryRower interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func (s *Service) usedBy(ctx context.Context, q queryRower, id int64) (UsedBy, error) {
	var u UsedBy
	if err := q.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM servers WHERE ssh_credential_id = ?1 OR become_credential_id = ?1),
		(SELECT COUNT(*) FROM inventory_sources WHERE ssh_credential_id = ?1 OR become_credential_id = ?1),
		(SELECT COUNT(*) FROM repositories WHERE auth_credential_id = ?1),
		(SELECT COUNT(*) FROM task_fields WHERE credential_id = ?1),
		(SELECT COUNT(*) FROM project_webhooks WHERE url_credential_id = ?1 OR signing_credential_id = ?1)`, id).
		Scan(&u.Servers, &u.InventorySources, &u.Repositories, &u.TaskFields, &u.Webhooks); err != nil {
		return UsedBy{}, fmt.Errorf("credentials: count references: %w", err)
	}
	return u, nil
}

type scanner interface {
	Scan(dest ...any) error
}

func scanCredential(row scanner) (Credential, error) {
	var (
		c          Credential
		createdBy  sql.NullInt64
		createdStr string
		updatedStr string
	)
	err := row.Scan(&c.ID, &c.ProjectID, &c.Name, &c.Kind, &c.Fingerprint, &createdBy, &createdStr, &updatedStr)
	if errors.Is(err, sql.ErrNoRows) {
		return Credential{}, ErrNotFound
	}
	if err != nil {
		return Credential{}, fmt.Errorf("credentials: scan: %w", err)
	}
	if createdBy.Valid {
		v := createdBy.Int64
		c.CreatedBy = &v
	}
	if c.CreatedAt, err = time.Parse(time.RFC3339, createdStr); err != nil {
		return Credential{}, fmt.Errorf("credentials: parse created_at: %w", err)
	}
	if c.UpdatedAt, err = time.Parse(time.RFC3339, updatedStr); err != nil {
		return Credential{}, fmt.Errorf("credentials: parse updated_at: %w", err)
	}
	return c, nil
}

const maxSecretBytes = 64 << 10

func validateName(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", &FieldError{Field: "name", Message: "Credential name must be valid UTF-8 text."}
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", &FieldError{Field: "name", Message: "Give the credential a name."}
	}
	if utf8.RuneCountInString(trimmed) > 120 {
		return "", &FieldError{Field: "name", Message: "Use a name of 120 characters or fewer."}
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) {
			return "", &FieldError{Field: "name", Message: "Credential name cannot contain control characters."}
		}
	}
	return trimmed, nil
}

func prepareSecret(kind, value string) ([]byte, string, error) {
	if value == "" {
		return nil, "", &FieldError{Field: "value", Message: "Enter a credential value."}
	}
	if !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
		return nil, "", &FieldError{Field: "value", Message: "Credential value must be valid UTF-8 text without null bytes."}
	}
	if len(value) > maxSecretBytes {
		return nil, "", &FieldError{Field: "value", Message: "Credential value must be 64 KB or smaller."}
	}
	if IsSSHKeyKind(kind) {
		fp, err := ValidateSSHPrivateKey(value)
		if err != nil {
			return nil, "", err
		}
		return []byte(normalizeSSHKey(value)), fp, nil
	}
	if (kind == KindGitToken || kind == KindBecomePassword || kind == KindVaultPassword) && strings.ContainsAny(value, "\r\n") {
		return nil, "", &FieldError{Field: "value", Message: "Passwords and tokens must be a single line without line breaks."}
	}
	return []byte(value), "", nil
}

func isUniqueConstraint(err error) bool {
	var se *sqlite.Error
	return errors.As(err, &se) && se.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE
}
