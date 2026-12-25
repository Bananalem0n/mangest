// Package auth handles local password authentication, session cookies, and
// first-run owner setup.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"mangest/internal/access"
	"mangest/internal/audit"
	"mangest/internal/store"
)

const (
	// CookieName is the HTTP-only session cookie name.
	CookieName = "mangest_session"
	// SessionLifetime is how long a sign-in session remains valid.
	SessionLifetime = 7 * 24 * time.Hour
	// LastSeenUpdateInterval bounds how often Identify writes last_seen_at.
	LastSeenUpdateInterval = 5 * time.Minute
	// MaxEmail matches internal/people.MaxEmail.
	MaxEmail = 254
	// MaxDisplayName matches internal/people.MaxDisplayName.
	MaxDisplayName = 80
)

var (
	// ErrUnauthenticated means sign-in is active and the request has no valid session.
	ErrUnauthenticated = errors.New("auth: sign-in required")
	// ErrInvalidCredentials means email or password did not match an active account.
	ErrInvalidCredentials = errors.New("auth: email or password did not match")
	// ErrAlreadyConfigured means at least one user already has a password.
	ErrAlreadyConfigured = errors.New("auth: sign-in is already set up")
	// ErrInvalidSetupToken means the one-time setup token did not match.
	ErrInvalidSetupToken = errors.New("auth: setup token did not match")
	// ErrUserNotFound means no user has that id or email.
	ErrUserNotFound = errors.New("auth: no such user")
)

// RateLimitError means too many failed sign-in attempts occurred recently.
type RateLimitError struct {
	RetryAfter time.Duration
}

func (e *RateLimitError) Error() string {
	return fmt.Sprintf("auth: too many failed sign-in attempts; wait %s", e.RetryAfter)
}

// Config configures a Service.
type Config struct {
	// RequireAuth enforces sign-in even before a password has been set
	// (used when --allow-remote, --public-url or --require-auth is enabled).
	RequireAuth bool
	// SetupToken is an optional one-time token required by SetupOwner when
	// set. Cleared automatically once setup succeeds.
	SetupToken string
	// RemoteEnabled reports whether non-loopback access is enabled.
	RemoteEnabled bool
	// Iterations overrides DefaultIterations for faster unit tests.
	Iterations int
	// Now returns the current time. Nil means time.Now.
	Now func() time.Time
}

// Status describes the current authentication state for the web app.
type Status struct {
	AuthEnabled        bool `json:"auth_enabled"`
	NeedsSetup         bool `json:"needs_setup"`
	SetupTokenRequired bool `json:"setup_token_required"`
	Authenticated      bool `json:"authenticated"`
	RemoteEnabled      bool `json:"remote_enabled"`
}

// SetupInput holds the fields for claiming the owner account on first setup.
type SetupInput struct {
	Email       *string
	DisplayName *string
	Password    string
	SetupToken  string
}

// Service manages passwords and session cookies.
type Service struct {
	db            *sql.DB
	requireAuth   bool
	remoteEnabled bool
	iterations    int
	now           func() time.Time
	limiter       *rateLimiter

	mu             sync.Mutex
	setupTokenHash [32]byte
	hasSetupToken  bool
}

// New returns an auth Service using db.
func New(db *sql.DB, cfg Config) *Service {
	iter := cfg.Iterations
	if iter <= 0 {
		iter = DefaultIterations
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	s := &Service{
		db:            db,
		requireAuth:   cfg.RequireAuth,
		remoteEnabled: cfg.RemoteEnabled,
		iterations:    iter,
		now:           now,
		limiter:       newRateLimiter(),
	}
	if cfg.SetupToken != "" {
		s.setupTokenHash = sha256.Sum256([]byte(cfg.SetupToken))
		s.hasSetupToken = true
	}
	return s
}

// InitSetupToken generates a random one-time setup token, stores only its
// SHA-256 hash in memory, and returns the raw token to print once.
func (s *Service) InitSetupToken() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("auth: generate setup token: %w", err)
	}
	tok := base64.RawURLEncoding.EncodeToString(b)
	sum := sha256.Sum256([]byte(tok))
	s.mu.Lock()
	s.setupTokenHash = sum
	s.hasSetupToken = true
	s.mu.Unlock()
	return tok, nil
}

// HasPassword reports whether any user already has a password configured.
func (s *Service) HasPassword(ctx context.Context) (bool, error) {
	var has bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE password_hash != '')`).Scan(&has); err != nil {
		return false, fmt.Errorf("auth: check passwords: %w", err)
	}
	return has, nil
}

// AuthEnabled reports whether API requests require a valid session cookie.
func (s *Service) AuthEnabled(ctx context.Context) (bool, error) {
	if s.requireAuth {
		return true, nil
	}
	return s.HasPassword(ctx)
}

// Status inspects the database and r's session cookie to report auth state.
func (s *Service) Status(ctx context.Context, r *http.Request) (Status, error) {
	hasPw, err := s.HasPassword(ctx)
	if err != nil {
		return Status{}, err
	}
	enabled := s.requireAuth || hasPw
	s.mu.Lock()
	tokenReq := !hasPw && s.hasSetupToken
	s.mu.Unlock()
	st := Status{
		AuthEnabled:        enabled,
		NeedsSetup:         !hasPw,
		SetupTokenRequired: tokenReq,
		RemoteEnabled:      s.remoteEnabled,
	}
	if !enabled {
		st.Authenticated = true
		return st, nil
	}
	if _, err := s.identifyCookie(ctx, r); err == nil {
		st.Authenticated = true
	} else if !errors.Is(err, ErrUnauthenticated) {
		return Status{}, err
	}
	return st, nil
}

// Identify satisfies access.Identify. When authentication is disabled, every
// request acts as the default owner (user 1), matching slice 2 and slice 3.
func (s *Service) Identify(r *http.Request) (int64, error) {
	ctx := r.Context()
	enabled, err := s.AuthEnabled(ctx)
	if err != nil {
		return 0, err
	}
	if !enabled {
		return store.AdminUserID, nil
	}
	return s.identifyCookie(ctx, r)
}

func (s *Service) identifyCookie(ctx context.Context, r *http.Request) (int64, error) {
	c, err := r.Cookie(CookieName)
	if err != nil || strings.TrimSpace(c.Value) == "" {
		return 0, ErrUnauthenticated
	}
	hash := hashToken(c.Value)
	now := s.now().UTC()
	var (
		sessionID  int64
		userID     int64
		lastSeenAt string
		expiresAt  string
		disabledAt sql.NullString
	)
	err = s.db.QueryRowContext(ctx, `SELECT s.id, s.user_id, s.last_seen_at, s.expires_at, u.disabled_at
		FROM sessions s
		JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = ?`, hash).Scan(&sessionID, &userID, &lastSeenAt, &expiresAt, &disabledAt)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrUnauthenticated
	}
	if err != nil {
		return 0, fmt.Errorf("auth: look up session: %w", err)
	}
	if disabledAt.Valid {
		return 0, ErrUnauthenticated
	}
	exp, err := time.Parse(time.RFC3339, expiresAt)
	if err != nil || !exp.After(now) {
		return 0, ErrUnauthenticated
	}
	if seen, err := time.Parse(time.RFC3339, lastSeenAt); err == nil && now.Sub(seen) >= LastSeenUpdateInterval {
		_, _ = s.db.ExecContext(ctx, `UPDATE sessions SET last_seen_at = ? WHERE id = ?`,
			now.Truncate(time.Second).Format(time.RFC3339), sessionID)
	}
	return userID, nil
}

// SetupOwner configures the owner password for the first time, updates optional
// owner email/display name, creates a session, and clears any setup token.
func (s *Service) SetupOwner(ctx context.Context, in SetupInput) (access.Person, string, time.Time, error) {
	if ferr := ValidatePassword("password", in.Password); ferr != nil {
		return access.Person{}, "", time.Time{}, ferr
	}
	var email string
	if in.Email != nil {
		var ferr *FieldError
		if email, ferr = cleanEmail(*in.Email); ferr != nil {
			return access.Person{}, "", time.Time{}, ferr
		}
	}
	var displayName string
	if in.DisplayName != nil {
		var ferr *FieldError
		if displayName, ferr = cleanDisplayName(*in.DisplayName); ferr != nil {
			return access.Person{}, "", time.Time{}, ferr
		}
	}

	s.mu.Lock()
	expectedHash := s.setupTokenHash
	needToken := s.hasSetupToken
	s.mu.Unlock()
	if needToken {
		gotHash := sha256.Sum256([]byte(in.SetupToken))
		if subtle.ConstantTimeCompare(gotHash[:], expectedHash[:]) != 1 {
			return access.Person{}, "", time.Time{}, ErrInvalidSetupToken
		}
	}

	pwHash, err := HashPassword(in.Password, s.iterations)
	if err != nil {
		return access.Person{}, "", time.Time{}, err
	}
	rawToken, tokenHash, err := newSessionToken()
	if err != nil {
		return access.Person{}, "", time.Time{}, err
	}
	now := s.now().UTC().Truncate(time.Second)
	expires := now.Add(SessionLifetime)

	var person access.Person
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		var hasPw bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE password_hash != '')`).Scan(&hasPw); err != nil {
			return fmt.Errorf("auth: check setup state: %w", err)
		}
		if hasPw {
			return ErrAlreadyConfigured
		}
		before, err := access.ScanPerson(tx.QueryRowContext(ctx, `SELECT `+access.PersonColumns+` FROM users WHERE id = ?`, store.AdminUserID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUserNotFound
		}
		if err != nil {
			return fmt.Errorf("auth: read owner: %w", err)
		}
		if email == "" {
			email = before.Email
		}
		if displayName == "" {
			displayName = before.DisplayName
		}
		if _, err := tx.ExecContext(ctx, `UPDATE users SET email = ?, display_name = ?, password_hash = ? WHERE id = ?`,
			email, displayName, pwHash, before.ID); err != nil {
			if isUniqueViolation(err) {
				return fieldError("email", "An account with that email already exists.")
			}
			return fmt.Errorf("auth: update owner: %w", err)
		}
		if err := insertSession(ctx, tx, before.ID, tokenHash, now, expires); err != nil {
			return err
		}
		changes := audit.Changes{}
		changes.Note("email", before.Email, email)
		changes.Note("display_name", before.DisplayName, displayName)
		ctxWithActor := audit.WithActor(ctx, audit.Actor{UserID: before.ID, Name: displayName})
		if err := audit.Record(ctxWithActor, tx, audit.Event{
			Action:      "user.password_set",
			SubjectType: "user",
			SubjectID:   before.ID,
			SubjectName: displayName,
			Changes:     changes,
			At:          now,
		}); err != nil {
			return err
		}
		person = before
		person.Email = email
		person.DisplayName = displayName
		return nil
	})
	if err != nil {
		return access.Person{}, "", time.Time{}, err
	}
	s.mu.Lock()
	s.setupTokenHash = [32]byte{}
	s.hasSetupToken = false
	s.mu.Unlock()
	return person, rawToken, expires, nil
}

// Login checks email and password, enforcing rate limits, and returns the
// active user with a fresh session cookie token.
func (s *Service) Login(ctx context.Context, ip, email, password string) (access.Person, string, time.Time, error) {
	norm := strings.ToLower(strings.TrimSpace(email))
	if norm == "" {
		return access.Person{}, "", time.Time{}, fieldError("email", "email is required.")
	}
	if password == "" {
		return access.Person{}, "", time.Time{}, fieldError("password", "password is required.")
	}
	now := s.now().UTC().Truncate(time.Second)
	// Counted before the password is checked, in the same step as the
	// limit, so attempts sent at once cannot all pass before any is
	// counted. Only a wrong guess keeps its count.
	if ok, wait := s.limiter.reserve(now, ip, norm); !ok {
		return access.Person{}, "", time.Time{}, &RateLimitError{RetryAfter: wait}
	}
	wrongGuess := false
	defer func() {
		if !wrongGuess {
			s.limiter.release(now, ip, norm)
		}
	}()

	var (
		p          access.Person
		created    string
		disabled   sql.NullString
		storedHash string
	)
	err := s.db.QueryRowContext(ctx, `SELECT `+access.PersonColumns+`, password_hash FROM users WHERE email = ?`, norm).
		Scan(&p.ID, &p.Email, &p.DisplayName, &p.IsOwner, &created, &disabled, &storedHash)
	if errors.Is(err, sql.ErrNoRows) {
		DummyVerify(password, s.iterations)
		wrongGuess = true
		return access.Person{}, "", time.Time{}, ErrInvalidCredentials
	}
	if err != nil {
		return access.Person{}, "", time.Time{}, fmt.Errorf("auth: look up user: %w", err)
	}
	p.Disabled = disabled.Valid
	if p.CreatedAt, err = time.Parse(time.RFC3339, created); err != nil {
		return access.Person{}, "", time.Time{}, fmt.Errorf("auth: user %d created_at: %w", p.ID, err)
	}
	if p.Disabled || storedHash == "" {
		DummyVerify(password, s.iterations)
		wrongGuess = true
		return access.Person{}, "", time.Time{}, ErrInvalidCredentials
	}
	if !VerifyPassword(storedHash, password) {
		wrongGuess = true
		return access.Person{}, "", time.Time{}, ErrInvalidCredentials
	}

	rawToken, tokenHash, err := newSessionToken()
	if err != nil {
		return access.Person{}, "", time.Time{}, err
	}
	expires := now.Add(SessionLifetime)
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, now.Format(time.RFC3339)); err != nil {
			return fmt.Errorf("auth: prune sessions: %w", err)
		}
		return insertSession(ctx, tx, p.ID, tokenHash, now, expires)
	})
	if err != nil {
		return access.Person{}, "", time.Time{}, err
	}
	s.limiter.clearEmail(norm)
	return p, rawToken, expires, nil
}

// Logout removes the session for rawToken if present.
func (s *Service) Logout(ctx context.Context, rawToken string) error {
	if strings.TrimSpace(rawToken) == "" {
		return nil
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, hashToken(rawToken)); err != nil {
		return fmt.Errorf("auth: delete session: %w", err)
	}
	return nil
}

// ChangeOwnPassword verifies currentPassword, updates the user's password, and
// revokes every session except the one matching keepRawToken (when non-empty).
func (s *Service) ChangeOwnPassword(ctx context.Context, userID int64, currentPassword, newPassword, keepRawToken string) error {
	if currentPassword == "" {
		return fieldError("current_password", "current_password is required.")
	}
	if ferr := ValidatePassword("new_password", newPassword); ferr != nil {
		return ferr
	}
	newHash, err := HashPassword(newPassword, s.iterations)
	if err != nil {
		return err
	}
	keepHash := ""
	if strings.TrimSpace(keepRawToken) != "" {
		keepHash = hashToken(keepRawToken)
	}
	now := s.now().UTC().Truncate(time.Second)

	return s.inTx(ctx, func(tx *sql.Tx) error {
		var (
			name       string
			storedHash string
			disabledAt sql.NullString
		)
		err := tx.QueryRowContext(ctx, `SELECT display_name, password_hash, disabled_at FROM users WHERE id = ?`, userID).
			Scan(&name, &storedHash, &disabledAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUserNotFound
		}
		if err != nil {
			return fmt.Errorf("auth: read user %d: %w", userID, err)
		}
		if disabledAt.Valid || storedHash == "" || !VerifyPassword(storedHash, currentPassword) {
			return ErrInvalidCredentials
		}
		if _, err := tx.ExecContext(ctx, `UPDATE users SET password_hash = ? WHERE id = ?`, newHash, userID); err != nil {
			return fmt.Errorf("auth: update password: %w", err)
		}
		if keepHash != "" {
			if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ? AND token_hash != ?`, userID, keepHash); err != nil {
				return fmt.Errorf("auth: revoke other sessions: %w", err)
			}
		} else {
			if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, userID); err != nil {
				return fmt.Errorf("auth: revoke sessions: %w", err)
			}
		}
		return audit.Record(ctx, tx, audit.Event{
			Action:      "user.password_changed",
			SubjectType: "user",
			SubjectID:   userID,
			SubjectName: name,
			At:          now,
		})
	})
}

// SetUserPassword sets a user's password (owner action or user creation) and
// revokes all existing sessions for that user.
func (s *Service) SetUserPassword(ctx context.Context, userID int64, password string) error {
	if ferr := ValidatePassword("password", password); ferr != nil {
		return ferr
	}
	hash, err := HashPassword(password, s.iterations)
	if err != nil {
		return err
	}
	now := s.now().UTC().Truncate(time.Second)
	return s.inTx(ctx, func(tx *sql.Tx) error {
		var name string
		err := tx.QueryRowContext(ctx, `SELECT display_name FROM users WHERE id = ?`, userID).Scan(&name)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUserNotFound
		}
		if err != nil {
			return fmt.Errorf("auth: read user %d: %w", userID, err)
		}
		return applyUserPassword(ctx, tx, userID, name, hash, now)
	})
}

// SetPasswordByEmail sets the password for the user with email (CLI reset) and
// revokes all of their sessions.
func (s *Service) SetPasswordByEmail(ctx context.Context, email, password string) (access.Person, error) {
	norm := strings.ToLower(strings.TrimSpace(email))
	if norm == "" {
		return access.Person{}, fieldError("email", "email is required.")
	}
	if ferr := ValidatePassword("password", password); ferr != nil {
		return access.Person{}, ferr
	}
	hash, err := HashPassword(password, s.iterations)
	if err != nil {
		return access.Person{}, err
	}
	now := s.now().UTC().Truncate(time.Second)
	var p access.Person
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		var err error
		p, err = access.ScanPerson(tx.QueryRowContext(ctx, `SELECT `+access.PersonColumns+` FROM users WHERE email = ?`, norm))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUserNotFound
		}
		if err != nil {
			return fmt.Errorf("auth: read user %s: %w", norm, err)
		}
		return applyUserPassword(audit.WithActor(ctx, audit.Mangest), tx, p.ID, p.DisplayName, hash, now)
	})
	if err != nil {
		return access.Person{}, err
	}
	return p, nil
}

func applyUserPassword(ctx context.Context, tx *sql.Tx, userID int64, displayName, hash string, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `UPDATE users SET password_hash = ? WHERE id = ?`, hash, userID); err != nil {
		return fmt.Errorf("auth: set password for user %d: %w", userID, err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, userID); err != nil {
		return fmt.Errorf("auth: revoke sessions for user %d: %w", userID, err)
	}
	return audit.Record(ctx, tx, audit.Event{
		Action:      "user.password_set",
		SubjectType: "user",
		SubjectID:   userID,
		SubjectName: displayName,
		At:          now,
	})
}

func insertSession(ctx context.Context, tx *sql.Tx, userID int64, tokenHash string, now, expires time.Time) error {
	nowStr := now.UTC().Truncate(time.Second).Format(time.RFC3339)
	expStr := expires.UTC().Truncate(time.Second).Format(time.RFC3339)
	if _, err := tx.ExecContext(ctx, `INSERT INTO sessions (user_id, token_hash, created_at, last_seen_at, expires_at)
		VALUES (?, ?, ?, ?, ?)`, userID, tokenHash, nowStr, nowStr, expStr); err != nil {
		return fmt.Errorf("auth: insert session: %w", err)
	}
	return nil
}

func newSessionToken() (raw, hashed string, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", fmt.Errorf("auth: generate session token: %w", err)
	}
	raw = base64.RawURLEncoding.EncodeToString(b)
	return raw, hashToken(raw), nil
}

func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func (s *Service) inTx(ctx context.Context, fn func(*sql.Tx) error) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("auth: begin: %w", err)
	}
	defer func() {
		if err != nil {
			if rerr := tx.Rollback(); rerr != nil && !errors.Is(rerr, sql.ErrTxDone) {
				err = errors.Join(err, rerr)
			}
		}
	}()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func cleanEmail(email string) (string, *FieldError) {
	switch n := utf8.RuneCountInString(email); {
	case !utf8.ValidString(email):
		return "", fieldError("email", "email must be valid UTF-8 text.")
	case n == 0:
		return "", fieldError("email", "email is required.")
	case n > MaxEmail:
		return "", fieldError("email", "email is %d characters long; it may be at most %d.", n, MaxEmail)
	}
	local, domain, _ := strings.Cut(email, "@")
	if strings.Count(email, "@") != 1 || local == "" || domain == "" {
		return "", fieldError("email", "email must hold one @ with text on both sides, such as sari@example.test.")
	}
	if strings.IndexFunc(email, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return "", fieldError("email", "email may not hold a space, a tab or a line break.")
	}
	return strings.ToLower(email), nil
}

func cleanDisplayName(name string) (string, *FieldError) {
	if !utf8.ValidString(name) {
		return "", fieldError("display_name", "display_name must be valid UTF-8 text.")
	}
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "", fieldError("display_name", "display_name is required.")
	}
	if n := utf8.RuneCountInString(trimmed); n > MaxDisplayName {
		return "", fieldError("display_name", "display_name is %d characters long; it may be at most %d.", n, MaxDisplayName)
	}
	if strings.IndexFunc(trimmed, unicode.IsControl) >= 0 {
		return "", fieldError("display_name", "display_name cannot hold a control character such as a line break.")
	}
	return trimmed, nil
}

func isUniqueViolation(err error) bool {
	var se *sqlite.Error
	return errors.As(err, &se) && (se.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE || se.Code() == sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY)
}
