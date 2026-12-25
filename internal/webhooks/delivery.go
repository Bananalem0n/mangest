package webhooks

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"syscall"
	"time"

	"mangest/internal/audit"
	"mangest/internal/credentials"
)

// Delivery, as docs/api-slice-7.md "The address", "What is sent" and "Tries" say.

// keptAttempts is how many attempts a webhook keeps (contract, `attempts`).
const keptAttempts = 20

// defaultRetryDelays are the waits before the 2nd, 3rd and 4th attempt.
var defaultRetryDelays = []time.Duration{10 * time.Second, time.Minute, 5 * time.Minute}

// Attempt is one try to send a delivery. It never holds the address.
type Attempt struct {
	At         time.Time `json:"at"`
	RunID      *int64    `json:"run_id"`
	DeliveryID string    `json:"delivery_id"`
	Attempt    int       `json:"attempt"`
	StatusCode *int      `json:"status_code"`
	Error      string    `json:"error"`
}

// errRefusedAddress is an address mangest does not send to.
var errRefusedAddress = errors.New("webhooks: refused address")

// checkIP refuses loopback (unless allowed), link-local, unspecified and
// multicast addresses, written as IPv4, IPv6 or IPv4 inside IPv6.
func checkIP(ip net.IP, allowLoopback bool) error {
	if ip == nil {
		return errRefusedAddress
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	switch {
	case ip.IsLoopback():
		if allowLoopback {
			return nil
		}
		return errRefusedAddress
	case ip.IsUnspecified(), ip.IsLinkLocalUnicast(), ip.IsLinkLocalMulticast(),
		ip.IsInterfaceLocalMulticast(), ip.IsMulticast():
		return errRefusedAddress
	}
	return nil
}

// newClient is the HTTP client deliveries use: it never goes through a
// proxy (the check must see the real address), checks every address the
// host name resolves to at the moment of connecting, and follows no
// redirect.
func newClient(cfg Config) *http.Client {
	if cfg.Transport != nil {
		// A test that stands in for the network.
		return &http.Client{Transport: cfg.Transport, CheckRedirect: noRedirect}
	}
	lookup := cfg.LookupIP
	if lookup == nil {
		lookup = net.DefaultResolver.LookupIPAddr
	}
	dialer := &net.Dialer{
		Timeout: 10 * time.Second,
		// The last word: whatever address is about to be connected to.
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return errRefusedAddress
			}
			return checkIP(net.ParseIP(host), cfg.AllowLoopback)
		},
	}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			var ips []net.IPAddr
			if ip := net.ParseIP(host); ip != nil {
				ips = []net.IPAddr{{IP: ip}}
			} else if ips, err = lookup(ctx, host); err != nil {
				return nil, err
			}
			lastErr := errors.New("webhooks: the name resolves to no address")
			for _, ip := range ips {
				if err := checkIP(ip.IP, cfg.AllowLoopback); err != nil {
					lastErr = err
					continue
				}
				conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port))
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			return nil, lastErr
		},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          10,
		IdleConnTimeout:       30 * time.Second,
	}
	return &http.Client{Transport: transport, CheckRedirect: noRedirect}
}

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// NotifyRunAsync sends the run's deliveries in the background. Each runs on
// its own and is dropped when the service stops.
func (s *Service) NotifyRunAsync(runID int64) {
	if !s.track() {
		return
	}
	go func() {
		defer s.wg.Done()
		_ = s.notify(s.quit, runID, true)
	}()
}

// NotifyRun sends the run's deliveries, each on its own, and returns once
// every one has ended, retries included.
func (s *Service) NotifyRun(ctx context.Context, runID int64) error {
	return s.notify(ctx, runID, false)
}

// track counts a goroutine Shutdown must wait for, unless stopped.
func (s *Service) track() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return false
	}
	s.wg.Add(1)
	return true
}

func (s *Service) notify(ctx context.Context, runID int64, background bool) error {
	if s.creds == nil {
		return nil
	}
	rs, err := s.loadRunSummary(ctx, runID)
	if err != nil {
		return err
	}
	hooks, err := s.List(ctx, rs.ProjectID)
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	for _, wh := range hooks {
		if !wh.Enabled || (wh.ProtectedOnly && !rs.Protected) || !matchesOutcome(wh, rs.Status) {
			continue
		}
		if !s.track() {
			break
		}
		wg.Add(1)
		go func(wh Webhook) {
			defer s.wg.Done()
			defer wg.Done()
			s.deliver(ctx, wh, rs)
		}(wh)
	}
	if !background {
		wg.Wait()
	}
	return nil
}

// deliver makes up to 1 + len(retry delays) attempts of one delivery of a
// run's end.
func (s *Service) deliver(ctx context.Context, wh Webhook, rs runSummary) {
	s.deliverEach(ctx, wh, func(ctx context.Context, wh Webhook, delivery string, n int) bool {
		return s.attempt(ctx, wh, rs, delivery, n)
	})
}

// deliverEach makes up to 1 + len(retry delays) attempts of one delivery.
func (s *Service) deliverEach(ctx context.Context, wh Webhook, attempt func(ctx context.Context, wh Webhook, delivery string, n int) bool) {
	delivery := newDeliveryID()
	for n := 1; n <= 1+len(s.retryDelays); n++ {
		if n > 1 {
			select {
			case <-time.After(s.retryDelays[n-2]):
			case <-ctx.Done():
				return
			case <-s.quit.Done():
				return
			}
			// A webhook disabled or deleted since gets no further attempt.
			cur, err := s.Get(ctx, wh.ProjectID, wh.ID)
			if err != nil || !cur.Enabled {
				return
			}
			wh = cur
		}
		if attempt(ctx, wh, delivery, n) {
			return
		}
	}
}

// The notices about the rule itself (ruling D10, docs/api-slice-7.md,
// "Notices").
const (
	NoticeSwitchedOff = "approval.switched_off"
	NoticeServerLeft  = "approval.server_left"
	// NoticeSelfReviewOn: an environment that requires approval now lets
	// the asker approve their own run (docs/api-execution.md, 19).
	NoticeSelfReviewOn = "approval.self_review_on"
)

var noticeWords = map[string]string{
	NoticeSwitchedOff:  "two-person approval was switched off for an environment",
	NoticeServerLeft:   "a server left an environment that needs two-person approval",
	NoticeSelfReviewOn: "an environment that needs approval now lets people approve their own runs",
}

// NotifyProjectAsync sends notice, one of the Notice names, to every
// enabled webhook of project, whatever its result switches say, in the
// background. The body is the notice's name and a link to the project's
// History page, nothing else (D4's shape).
func (s *Service) NotifyProjectAsync(project int64, notice string) {
	if s.creds == nil || noticeWords[notice] == "" || !s.track() {
		return
	}
	go func() {
		defer s.wg.Done()
		hooks, err := s.List(s.quit, project)
		if err != nil {
			return
		}
		link := fmt.Sprintf("%s/projects/%d/history", strings.TrimRight(s.publicURL, "/"), project)
		body := func(kind string) ([]byte, error) {
			switch kind {
			case KindSlack, KindTeams:
				return json.Marshal(map[string]string{"text": "mangest: " + noticeWords[notice] + ". " + link})
			}
			return json.Marshal(map[string]string{"event": notice, "link": link})
		}
		for _, wh := range hooks {
			if !wh.Enabled || !s.track() {
				continue
			}
			go func(wh Webhook) {
				defer s.wg.Done()
				s.deliverEach(s.quit, wh, func(ctx context.Context, wh Webhook, delivery string, n int) bool {
					at := s.now().UTC().Truncate(time.Second)
					b, err := body(wh.Kind)
					var (
						code *int
						msg  string
					)
					if err != nil {
						msg = "mangest could not write the webhook's body."
					} else {
						code, msg = s.send(ctx, wh, notice, b, delivery)
					}
					s.recordAttempt(wh.ID, at, 0, delivery, n, code, msg)
					return msg == ""
				})
			}(wh)
		}
	}()
}

// attempt sends once and records it. It reports whether it succeeded.
func (s *Service) attempt(ctx context.Context, wh Webhook, rs runSummary, delivery string, n int) bool {
	at := s.now().UTC().Truncate(time.Second)
	body, err := buildPayload(wh.Kind, rs.Status, s.runLink(rs))
	var (
		code *int
		msg  string
	)
	if err != nil {
		msg = "mangest could not write the webhook's body."
	} else {
		code, msg = s.send(ctx, wh, "run.finished", body, delivery)
	}
	s.recordAttempt(wh.ID, at, rs.ID, delivery, n, code, msg)
	return msg == ""
}

// send makes one request. It returns the status code, if anything
// answered, and a plain sentence when the attempt failed. The sentence
// never holds the address or the signing key.
func (s *Service) send(ctx context.Context, wh Webhook, event string, body []byte, delivery string) (*int, string) {
	_, rawURL, err := s.creds.Resolve(ctx, wh.ProjectID, wh.URLCredentialID, credentials.KindSecret)
	if err != nil {
		return nil, "mangest could not read the webhook's address credential."
	}
	target := strings.TrimSpace(rawURL)
	if err := validateTargetURL(target, s.allowLoopback); err != nil {
		return nil, err.Error()
	}
	actx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(actx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return nil, "The webhook's address is not a valid URL."
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "mangest/"+s.version)
	req.Header.Set("X-Mangest-Event", event)
	req.Header.Set("X-Mangest-Delivery", delivery)
	if wh.SigningCredentialID != nil {
		_, key, err := s.creds.Resolve(ctx, wh.ProjectID, *wh.SigningCredentialID, credentials.KindSecret)
		if err != nil {
			return nil, "mangest could not read the webhook's signing credential."
		}
		mac := hmac.New(sha256.New, []byte(key))
		mac.Write(body)
		req.Header.Set("X-Mangest-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	resp, err := s.client.Do(req)
	if err != nil {
		switch {
		case errors.Is(err, errRefusedAddress):
			return nil, "The webhook's address resolves to a loopback, link-local, unspecified or multicast address, which mangest does not send to."
		case actx.Err() != nil:
			return nil, fmt.Sprintf("The webhook's address did not answer within %s.", s.timeout)
		}
		return nil, "mangest could not reach the webhook's address."
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	code := resp.StatusCode
	switch {
	case code >= 200 && code < 300:
		return &code, ""
	case code >= 300 && code < 400:
		return &code, fmt.Sprintf("The webhook's address answered with a redirect (HTTP %d), which mangest does not follow.", code)
	}
	return &code, fmt.Sprintf("The webhook's address answered HTTP %d.", code)
}

// recordAttempt keeps the attempt, trims the webhook's to the last 20 and
// sets its last_… fields. It uses its own context, so the attempt that was
// running when mangest began to stop is still kept.
func (s *Service) recordAttempt(id int64, at time.Time, runID int64, delivery string, n int, code *int, msg string) {
	if err := s.storeAttempt(id, at, runID, delivery, n, code, msg); err != nil {
		// Never the address or a secret: the webhook's id and the error.
		s.log.Warn("a webhook attempt could not be stored", "webhook", id, "delivery", delivery, "attempt", n, "error", err)
	}
}

// storeAttempt keeps the attempt, drops the oldest beyond keptAttempts, and
// sets the webhook's last_… fields, in one transaction.
func (s *Service) storeAttempt(id int64, at time.Time, runID int64, delivery string, n int, code *int, msg string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var codeArg, runArg any
	if code != nil {
		codeArg = *code
	}
	if runID != 0 {
		runArg = runID
	}
	atStr := at.Format(time.RFC3339)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("webhooks: begin storing an attempt: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO webhook_attempts (webhook_id, at, run_id, delivery_id, attempt, status_code, error)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, id, atStr, runArg, delivery, n, codeArg, msg); err != nil {
		return fmt.Errorf("webhooks: store an attempt: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM webhook_attempts WHERE webhook_id = ? AND id NOT IN
		(SELECT id FROM webhook_attempts WHERE webhook_id = ? ORDER BY id DESC LIMIT ?)`, id, id, keptAttempts); err != nil {
		return fmt.Errorf("webhooks: drop old attempts: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE project_webhooks SET last_sent_at = ?, last_status_code = ?, last_error = ? WHERE id = ?`,
		atStr, codeArg, msg, id); err != nil {
		return fmt.Errorf("webhooks: record the last attempt: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("webhooks: commit an attempt: %w", err)
	}
	return nil
}

// attempts reads a webhook's kept attempts, newest first.
func (s *Service) attempts(ctx context.Context, id int64) ([]Attempt, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT at, run_id, delivery_id, attempt, status_code, error
		FROM webhook_attempts WHERE webhook_id = ? ORDER BY id DESC LIMIT ?`, id, keptAttempts)
	if err != nil {
		return nil, fmt.Errorf("webhooks: read attempts: %w", err)
	}
	defer rows.Close()
	out := []Attempt{}
	for rows.Next() {
		var (
			a        Attempt
			at       string
			run, cde sql.NullInt64
		)
		if err := rows.Scan(&at, &run, &a.DeliveryID, &a.Attempt, &cde, &a.Error); err != nil {
			return nil, fmt.Errorf("webhooks: read attempts: %w", err)
		}
		a.At, _ = time.Parse(time.RFC3339, at)
		if run.Valid {
			v := run.Int64
			a.RunID = &v
		}
		if cde.Valid {
			v := int(cde.Int64)
			a.StatusCode = &v
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// runLink is the run's page: the public address mangest was given, then
// /projects/{id}/runs/{id}.
func (s *Service) runLink(rs runSummary) string {
	return fmt.Sprintf("%s/projects/%d/runs/%d", strings.TrimRight(s.publicURL, "/"), rs.ProjectID, rs.ID)
}

// resultWords is how a result reads in "mangest: a run … ."
var resultWords = map[string]string{
	"succeeded": "succeeded",
	"failed":    "failed",
	"timed_out": "timed out",
	"cancelled": "was cancelled",
}

// buildPayload is the body, by kind (D4: the link and the result, nothing
// else).
func buildPayload(kind, result, link string) ([]byte, error) {
	switch kind {
	case KindSlack, KindTeams:
		words := resultWords[result]
		if words == "" {
			words = "ended"
		}
		return json.Marshal(map[string]string{"text": fmt.Sprintf("mangest: a run %s. %s", words, link)})
	}
	return json.Marshal(map[string]string{"event": "run.finished", "result": result, "link": link})
}

func newDeliveryID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// SendTest sends one test message to the webhook: one attempt, no retry,
// through the same checks as a run's delivery, kept in its attempts with
// no run (docs/api-slice-7.md, "Send a test"). It answers with the attempt.
func (s *Service) SendTest(ctx context.Context, project, id int64) (Attempt, error) {
	wh, err := s.Get(ctx, project, id)
	if err != nil {
		return Attempt{}, err
	}
	link := fmt.Sprintf("%s/projects/%d/settings/webhooks", strings.TrimRight(s.publicURL, "/"), project)
	body, err := buildTestPayload(wh.Kind, link)
	if err != nil {
		return Attempt{}, err
	}
	delivery := newDeliveryID()
	at := s.now().UTC().Truncate(time.Second)
	code, msg := s.send(ctx, wh, "test", body, delivery)
	s.recordAttempt(wh.ID, at, 0, delivery, 1, code, msg)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Attempt{}, fmt.Errorf("webhooks: begin test event: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := audit.Record(ctx, tx, audit.Event{
		ProjectID:   project,
		Action:      "project.webhook_tested",
		SubjectType: "project",
		SubjectID:   project,
		SubjectName: wh.Name,
		Changes:     audit.Changes{"status_code": [2]any{nil, intOrNil(code)}},
		At:          at,
	}); err != nil {
		return Attempt{}, err
	}
	if err := tx.Commit(); err != nil {
		return Attempt{}, fmt.Errorf("webhooks: commit test event: %w", err)
	}
	return Attempt{At: at, DeliveryID: delivery, Attempt: 1, StatusCode: code, Error: msg}, nil
}

// buildTestPayload is the test's body (D4: a result and a link).
func buildTestPayload(kind, link string) ([]byte, error) {
	switch kind {
	case KindSlack, KindTeams:
		return json.Marshal(map[string]string{"text": "mangest: a test message. " + link})
	}
	return json.Marshal(map[string]string{"event": "test", "result": "succeeded", "link": link})
}

func intOrNil(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}
