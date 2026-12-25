// Package webhooks manages outbound run completion notifications backed by
// encrypted project credentials.
package webhooks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"mangest/internal/audit"
	"mangest/internal/credentials"
)

const (
	KindGeneric = "generic"
	KindSlack   = "slack"
	KindTeams   = "teams"
)

var AllKinds = []string{KindGeneric, KindSlack, KindTeams}

var ErrNotFound = errors.New("webhooks: not found")

type FieldError struct {
	Field   string
	Message string
}

func (e *FieldError) Error() string { return e.Message }

type Webhook struct {
	ID                    int64      `json:"id"`
	ProjectID             int64      `json:"project_id"`
	Name                  string     `json:"name"`
	Kind                  string     `json:"kind"`
	URLCredentialID       int64      `json:"url_credential_id"`
	URLCredentialName     string     `json:"url_credential_name"`
	SigningCredentialID   *int64     `json:"signing_credential_id"`
	SigningCredentialName string     `json:"signing_credential_name"`
	OnSucceeded           bool       `json:"on_succeeded"`
	OnFailed              bool       `json:"on_failed"`
	OnCancelled           bool       `json:"on_cancelled"`
	ProtectedOnly         bool       `json:"protected_only"`
	Enabled               bool       `json:"enabled"`
	LastSentAt            *time.Time `json:"last_sent_at"`
	LastStatusCode        *int       `json:"last_status_code"`
	LastError             string     `json:"last_error"`
	// Attempts are the last 20 tries to send, newest first.
	Attempts  []Attempt `json:"attempts"`
	CreatedBy *int64    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type Input struct {
	Name                string
	Kind                string
	URLCredentialID     int64
	SigningCredentialID *int64
	OnSucceeded         *bool
	OnFailed            *bool
	OnCancelled         *bool
	ProtectedOnly       bool
	Enabled             *bool
}

type Change struct {
	Name                   *string
	Kind                   *string
	URLCredentialID        *int64
	SigningCredentialID    *int64
	HasSigningCredentialID bool
	OnSucceeded            *bool
	OnFailed               *bool
	OnCancelled            *bool
	ProtectedOnly          *bool
	Enabled                *bool
}

type Config struct {
	Credentials *credentials.Service
	// Transport stands in for the network in tests. Without it, deliveries
	// go through the guarded client (delivery.go).
	Transport http.RoundTripper
	// AllowLoopback lets loopback addresses through both checks
	// (--allow-loopback-webhooks), for tests and demos on one machine.
	AllowLoopback bool
	// Timeout is how long one attempt waits for an answer. Default 10s.
	Timeout time.Duration
	// RetryDelays are the waits before each retry. Default 10s, 1m, 5m.
	RetryDelays []time.Duration
	// LookupIP resolves a host name; tests point names at loopback.
	LookupIP func(ctx context.Context, host string) ([]net.IPAddr, error)
	// PublicURL starts the link to a run: --public-url, or the address
	// mangest listens on.
	PublicURL string
	// Version goes into the User-Agent, mangest/<version>.
	Version string
	// Log is where an attempt that cannot be stored is written. Default:
	// slog's default logger.
	Log *slog.Logger
}

type Service struct {
	db            *sql.DB
	creds         *credentials.Service
	client        *http.Client
	allowLoopback bool
	timeout       time.Duration
	retryDelays   []time.Duration
	publicURL     string
	version       string
	now           func() time.Time
	log           *slog.Logger

	mu      sync.Mutex
	stopped bool
	wg      sync.WaitGroup
	quit    context.Context
	cancel  context.CancelFunc
}

func New(db *sql.DB, cfg Config) *Service {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	delays := cfg.RetryDelays
	if delays == nil {
		delays = defaultRetryDelays
	}
	version := cfg.Version
	if version == "" {
		version = "dev"
	}
	log := cfg.Log
	if log == nil {
		log = slog.Default()
	}
	quit, cancel := context.WithCancel(context.Background())
	return &Service{
		log:           log,
		db:            db,
		creds:         cfg.Credentials,
		client:        newClient(cfg),
		allowLoopback: cfg.AllowLoopback,
		timeout:       timeout,
		retryDelays:   delays,
		publicURL:     cfg.PublicURL,
		version:       version,
		now:           time.Now,
		quit:          quit,
		cancel:        cancel,
	}
}

func (s *Service) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.stopped = true
	s.mu.Unlock()
	s.cancel()
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) Create(ctx context.Context, project int64, in Input) (Webhook, error) {
	name, err := cleanName(in.Name)
	if err != nil {
		return Webhook{}, err
	}
	kind := in.Kind
	if kind == "" {
		kind = KindGeneric
	}
	if !slices.Contains(AllKinds, kind) {
		return Webhook{}, &FieldError{Field: "kind", Message: "Choose generic, slack, or teams."}
	}
	if in.URLCredentialID < 1 {
		return Webhook{}, &FieldError{Field: "url_credential_id", Message: "Choose a secret credential holding the webhook URL."}
	}
	if err := s.validateURLCredential(ctx, project, in.URLCredentialID); err != nil {
		return Webhook{}, err
	}
	if in.SigningCredentialID != nil {
		if *in.SigningCredentialID < 1 {
			return Webhook{}, &FieldError{Field: "signing_credential_id", Message: "Signing credential id must be a positive whole number."}
		}
		if s.creds == nil {
			return Webhook{}, errors.New("webhooks: credentials service is required")
		}
		if _, err := s.creds.ValidateRef(ctx, project, *in.SigningCredentialID, credentials.KindSecret); err != nil {
			return Webhook{}, mapCredErr("signing_credential_id", err)
		}
	}

	onSucceeded := false
	if in.OnSucceeded != nil {
		onSucceeded = *in.OnSucceeded
	}
	onFailed := true
	if in.OnFailed != nil {
		onFailed = *in.OnFailed
	}
	onCancelled := true
	if in.OnCancelled != nil {
		onCancelled = *in.OnCancelled
	}
	if !onSucceeded && !onFailed && !onCancelled {
		return Webhook{}, &FieldError{Field: "events", Message: "Enable at least one run outcome (succeeded, failed, or cancelled)."}
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}

	now := s.now().UTC().Truncate(time.Second)
	nowStr := now.Format(time.RFC3339)
	actor := audit.ActorOf(ctx)
	var createdBy any
	if actor.UserID != 0 {
		createdBy = actor.UserID
	}
	var sigArg any
	if in.SigningCredentialID != nil {
		sigArg = *in.SigningCredentialID
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Webhook{}, fmt.Errorf("webhooks: begin create: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `INSERT INTO project_webhooks
		(project_id, name, kind, url_credential_id, signing_credential_id, on_succeeded, on_failed, on_cancelled, protected_only, enabled, created_by, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		project, name, kind, in.URLCredentialID, sigArg,
		boolInt(onSucceeded), boolInt(onFailed), boolInt(onCancelled), boolInt(in.ProtectedOnly), boolInt(enabled),
		createdBy, nowStr, nowStr)
	if err != nil {
		return Webhook{}, fmt.Errorf("webhooks: insert: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Webhook{}, fmt.Errorf("webhooks: read inserted id: %w", err)
	}
	if err := audit.Record(ctx, tx, audit.Event{
		ProjectID:   project,
		Action:      "project.webhook_created",
		SubjectType: "project",
		SubjectID:   project,
		SubjectName: name,
		Changes:     audit.Changes{"kind": [2]any{nil, kind}},
		At:          now,
	}); err != nil {
		return Webhook{}, err
	}
	if err := tx.Commit(); err != nil {
		return Webhook{}, fmt.Errorf("webhooks: commit create: %w", err)
	}
	return s.Get(ctx, project, id)
}

func (s *Service) List(ctx context.Context, project int64) ([]Webhook, error) {
	rows, err := s.db.QueryContext(ctx, selectCols+` WHERE w.project_id = ? ORDER BY w.id`, project)
	if err != nil {
		return nil, fmt.Errorf("webhooks: list: %w", err)
	}
	defer rows.Close()
	out := []Webhook{}
	for rows.Next() {
		wh, err := scanWebhook(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, wh)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	for i := range out {
		if out[i].Attempts, err = s.attempts(ctx, out[i].ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Service) Get(ctx context.Context, project, id int64) (Webhook, error) {
	wh, err := scanWebhook(s.db.QueryRowContext(ctx, selectCols+` WHERE w.project_id = ? AND w.id = ?`, project, id))
	if err != nil {
		return Webhook{}, err
	}
	if wh.Attempts, err = s.attempts(ctx, wh.ID); err != nil {
		return Webhook{}, err
	}
	return wh, nil
}

func (s *Service) Update(ctx context.Context, project, id int64, ch Change) (Webhook, error) {
	cur, err := s.Get(ctx, project, id)
	if err != nil {
		return Webhook{}, err
	}
	changes := audit.Changes{}
	if ch.Name != nil {
		n, err := cleanName(*ch.Name)
		if err != nil {
			return Webhook{}, err
		}
		changes.Note("name", cur.Name, n)
		cur.Name = n
	}
	if ch.Kind != nil {
		if !slices.Contains(AllKinds, *ch.Kind) {
			return Webhook{}, &FieldError{Field: "kind", Message: "Choose generic, slack, or teams."}
		}
		changes.Note("kind", cur.Kind, *ch.Kind)
		cur.Kind = *ch.Kind
	}
	if ch.URLCredentialID != nil {
		if *ch.URLCredentialID < 1 {
			return Webhook{}, &FieldError{Field: "url_credential_id", Message: "Choose a secret credential holding the webhook URL."}
		}
		if err := s.validateURLCredential(ctx, project, *ch.URLCredentialID); err != nil {
			return Webhook{}, err
		}
		// The credential's id, never its value: the address is a secret.
		changes.Note("url_credential_id", cur.URLCredentialID, *ch.URLCredentialID)
		cur.URLCredentialID = *ch.URLCredentialID
	}
	if ch.HasSigningCredentialID {
		if ch.SigningCredentialID != nil {
			if *ch.SigningCredentialID < 1 {
				return Webhook{}, &FieldError{Field: "signing_credential_id", Message: "Signing credential id must be a positive whole number."}
			}
			if _, err := s.creds.ValidateRef(ctx, project, *ch.SigningCredentialID, credentials.KindSecret); err != nil {
				return Webhook{}, mapCredErr("signing_credential_id", err)
			}
			v := *ch.SigningCredentialID
			changes.Note("signing_credential_id", idOrNil(cur.SigningCredentialID), v)
			cur.SigningCredentialID = &v
		} else {
			changes.Note("signing_credential_id", idOrNil(cur.SigningCredentialID), nil)
			cur.SigningCredentialID = nil
		}
	}
	if ch.OnSucceeded != nil {
		changes.Note("on_succeeded", cur.OnSucceeded, *ch.OnSucceeded)
		cur.OnSucceeded = *ch.OnSucceeded
	}
	if ch.OnFailed != nil {
		changes.Note("on_failed", cur.OnFailed, *ch.OnFailed)
		cur.OnFailed = *ch.OnFailed
	}
	if ch.OnCancelled != nil {
		changes.Note("on_cancelled", cur.OnCancelled, *ch.OnCancelled)
		cur.OnCancelled = *ch.OnCancelled
	}
	if !cur.OnSucceeded && !cur.OnFailed && !cur.OnCancelled {
		return Webhook{}, &FieldError{Field: "events", Message: "Enable at least one run outcome (succeeded, failed, or cancelled)."}
	}
	if ch.ProtectedOnly != nil {
		changes.Note("protected_only", cur.ProtectedOnly, *ch.ProtectedOnly)
		cur.ProtectedOnly = *ch.ProtectedOnly
	}
	if ch.Enabled != nil {
		changes.Note("enabled", cur.Enabled, *ch.Enabled)
		cur.Enabled = *ch.Enabled
	}

	var sigArg any
	if cur.SigningCredentialID != nil {
		sigArg = *cur.SigningCredentialID
	}
	now := s.now().UTC().Truncate(time.Second)
	nowStr := now.Format(time.RFC3339)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Webhook{}, fmt.Errorf("webhooks: begin update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `UPDATE project_webhooks
		SET name = ?, kind = ?, url_credential_id = ?, signing_credential_id = ?, on_succeeded = ?, on_failed = ?, on_cancelled = ?, protected_only = ?, enabled = ?, updated_at = ?
		WHERE project_id = ? AND id = ?`,
		cur.Name, cur.Kind, cur.URLCredentialID, sigArg,
		boolInt(cur.OnSucceeded), boolInt(cur.OnFailed), boolInt(cur.OnCancelled), boolInt(cur.ProtectedOnly), boolInt(cur.Enabled),
		nowStr, project, id); err != nil {
		return Webhook{}, fmt.Errorf("webhooks: update: %w", err)
	}
	if len(changes) > 0 {
		if err := audit.Record(ctx, tx, audit.Event{
			ProjectID:   project,
			Action:      "project.webhook_updated",
			SubjectType: "project",
			SubjectID:   project,
			SubjectName: cur.Name,
			Changes:     changes,
			At:          now,
		}); err != nil {
			return Webhook{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Webhook{}, fmt.Errorf("webhooks: commit update: %w", err)
	}
	return s.Get(ctx, project, id)
}

func (s *Service) Delete(ctx context.Context, project, id int64) error {
	cur, err := s.Get(ctx, project, id)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("webhooks: begin delete: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `DELETE FROM webhook_attempts WHERE webhook_id = ?`, id); err != nil {
		return fmt.Errorf("webhooks: delete attempts: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM project_webhooks WHERE project_id = ? AND id = ?`, project, id); err != nil {
		return fmt.Errorf("webhooks: delete: %w", err)
	}
	if err := audit.Record(ctx, tx, audit.Event{
		ProjectID:   project,
		Action:      "project.webhook_deleted",
		SubjectType: "project",
		SubjectID:   project,
		SubjectName: cur.Name,
		At:          s.now().UTC().Truncate(time.Second),
	}); err != nil {
		return err
	}
	return tx.Commit()
}

// runSummary is what a delivery needs to know about a run: which project,
// how it ended, and whether it touched a protected environment.
type runSummary struct {
	ID        int64
	ProjectID int64
	Status    string
	Protected bool
}

func matchesOutcome(wh Webhook, status string) bool {
	switch status {
	case "succeeded":
		return wh.OnSucceeded
	case "cancelled":
		return wh.OnCancelled
	case "failed", "timed_out":
		return wh.OnFailed
	default:
		return false
	}
}

func (s *Service) loadRunSummary(ctx context.Context, runID int64) (runSummary, error) {
	rs := runSummary{ID: runID}
	var confirmed int
	if err := s.db.QueryRowContext(ctx, `SELECT project_id, status, confirmed_protected FROM runs WHERE id = ?`, runID).
		Scan(&rs.ProjectID, &rs.Status, &confirmed); err != nil {
		return runSummary{}, err
	}
	rs.Protected = confirmed != 0
	if !rs.Protected {
		var touched int
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM run_servers rs
			JOIN servers sv ON sv.id = rs.server_id JOIN environments e ON e.id = sv.environment_id
			WHERE rs.run_id = ? AND e.protected = 1)`, runID).Scan(&touched); err != nil {
			return runSummary{}, err
		}
		rs.Protected = touched != 0
	}
	return rs, nil
}

func (s *Service) validateURLCredential(ctx context.Context, project, credID int64) error {
	if s.creds == nil {
		return errors.New("webhooks: credentials service is required")
	}
	_, rawURL, err := s.creds.Resolve(ctx, project, credID, credentials.KindSecret)
	if err != nil {
		return mapCredErr("url_credential_id", err)
	}
	if err := validateTargetURL(strings.TrimSpace(rawURL), s.allowLoopback); err != nil {
		return &FieldError{Field: "url_credential_id", Message: err.Error()}
	}
	return nil
}

func mapCredErr(field string, err error) error {
	if errors.Is(err, credentials.ErrNotFound) {
		return &FieldError{Field: field, Message: "There is no secret credential with that id in this project."}
	}
	var km *credentials.KindMismatchError
	if errors.As(err, &km) {
		return &FieldError{Field: field, Message: "Webhook credentials must be of kind \"secret\"."}
	}
	return err
}

func validateTargetURL(raw string, allowLoopback bool) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return errors.New("Webhook URL credential must hold a valid http:// or https:// URL.")
	}
	if u.User != nil {
		return errors.New("Webhook URL must not embed username:password credentials in the authority.")
	}
	host := strings.ToLower(u.Hostname())
	if host == "metadata.google.internal" || strings.HasSuffix(host, ".internal") {
		return errors.New("Webhook URL cannot target internal metadata endpoints.")
	}
	if !allowLoopback && (host == "localhost" || strings.HasSuffix(host, ".localhost")) {
		return errors.New("Webhook URL cannot target localhost.")
	}
	if ip := net.ParseIP(host); ip != nil && checkIP(ip, allowLoopback) != nil {
		return errors.New("Webhook URL cannot target a loopback, link-local, unspecified or multicast address.")
	}
	return nil
}

const selectCols = `SELECT w.id, w.project_id, w.name, w.kind, w.url_credential_id, uc.name,
	w.signing_credential_id, COALESCE(sc.name, ''),
	w.on_succeeded, w.on_failed, w.on_cancelled, w.protected_only, w.enabled,
	w.last_sent_at, w.last_status_code, w.last_error, w.created_by, w.created_at, w.updated_at
	FROM project_webhooks w
	JOIN credentials uc ON uc.id = w.url_credential_id
	LEFT JOIN credentials sc ON sc.id = w.signing_credential_id`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanWebhook(row rowScanner) (Webhook, error) {
	var (
		wh                                  Webhook
		sigID, statusCode, createdBy        sql.NullInt64
		onSucc, onFail, onCanc, prot, enInt int
		lastSentStr                         sql.NullString
		createdStr, updatedStr              string
	)
	err := row.Scan(
		&wh.ID, &wh.ProjectID, &wh.Name, &wh.Kind, &wh.URLCredentialID, &wh.URLCredentialName,
		&sigID, &wh.SigningCredentialName,
		&onSucc, &onFail, &onCanc, &prot, &enInt,
		&lastSentStr, &statusCode, &wh.LastError, &createdBy, &createdStr, &updatedStr,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Webhook{}, ErrNotFound
	}
	if err != nil {
		return Webhook{}, fmt.Errorf("webhooks: scan: %w", err)
	}
	if sigID.Valid {
		v := sigID.Int64
		wh.SigningCredentialID = &v
	}
	wh.OnSucceeded = onSucc != 0
	wh.OnFailed = onFail != 0
	wh.OnCancelled = onCanc != 0
	wh.ProtectedOnly = prot != 0
	wh.Enabled = enInt != 0
	if lastSentStr.Valid && lastSentStr.String != "" {
		if t, err := time.Parse(time.RFC3339, lastSentStr.String); err == nil {
			wh.LastSentAt = &t
		}
	}
	if statusCode.Valid {
		v := int(statusCode.Int64)
		wh.LastStatusCode = &v
	}
	if createdBy.Valid {
		v := createdBy.Int64
		wh.CreatedBy = &v
	}
	wh.CreatedAt, _ = time.Parse(time.RFC3339, createdStr)
	wh.UpdatedAt, _ = time.Parse(time.RFC3339, updatedStr)
	return wh, nil
}

func cleanName(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", &FieldError{Field: "name", Message: "Webhook name must be valid UTF-8 text."}
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", &FieldError{Field: "name", Message: "Give the webhook a name."}
	}
	if utf8.RuneCountInString(trimmed) > 120 {
		return "", &FieldError{Field: "name", Message: "Use a webhook name of 120 characters or fewer."}
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) {
			return "", &FieldError{Field: "name", Message: "Webhook name cannot contain control characters."}
		}
	}
	return trimmed, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func idOrNil(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}
