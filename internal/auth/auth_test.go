package auth

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"mangest/internal/people"
	"mangest/internal/store"
)

func openAuthStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestPasswordHashAndVerify(t *testing.T) {
	pw := "correct horse battery staple"
	hash, err := HashPassword(pw, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hash, "pbkdf2-sha256$1000$") {
		t.Fatalf("unexpected hash format %q", hash)
	}
	if !VerifyPassword(hash, pw) {
		t.Error("VerifyPassword returned false for matching password")
	}
	if VerifyPassword(hash, pw+"!") {
		t.Error("VerifyPassword returned true for wrong password")
	}
	for _, bad := range []string{"", "bcrypt$1$x$y", "pbkdf2-sha256$0$aa$bb", "pbkdf2-sha256$10$notbase64!$bb"} {
		if VerifyPassword(bad, pw) {
			t.Errorf("VerifyPassword accepted malformed hash %q", bad)
		}
	}

	var fe *FieldError
	for _, badPw := range []string{"", "short", "         \t ", "has\nnewline123", strings.Repeat("a", 129)} {
		if err := ValidatePassword("password", badPw); !errors.As(err, &fe) || fe.Field != "password" {
			t.Errorf("ValidatePassword(%q): got %v, want *FieldError", badPw, err)
		}
	}
}

func TestDefaultIterationsWork(t *testing.T) {
	hash, err := HashPassword("strong password 2026", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hash, "pbkdf2-sha256$600000$") {
		t.Fatalf("default iterations not applied: %q", hash)
	}
	if !VerifyPassword(hash, "strong password 2026") {
		t.Fatal("default iterations verify failed")
	}
}

func TestAuthDisabledUntilPasswordOrRequireAuth(t *testing.T) {
	st := openAuthStore(t)
	ctx := context.Background()

	svc := New(st.DB(), Config{Iterations: 1000})
	req := httptest.NewRequest("GET", "/api/me", nil)
	id, err := svc.Identify(req)
	if err != nil || id != store.AdminUserID {
		t.Fatalf("Identify with auth off: got (%d, %v), want (%d, nil)", id, err, store.AdminUserID)
	}
	status, err := svc.Status(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if status.AuthEnabled || !status.NeedsSetup || !status.Authenticated {
		t.Fatalf("unexpected status when auth off: %+v", status)
	}

	strict := New(st.DB(), Config{RequireAuth: true, RemoteEnabled: true, Iterations: 1000})
	tok, err := strict.InitSetupToken()
	if err != nil || tok == "" {
		t.Fatalf("InitSetupToken: %q, %v", tok, err)
	}
	if _, err := strict.Identify(req); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("Identify with RequireAuth and no cookie: got %v, want ErrUnauthenticated", err)
	}
	status, err = strict.Status(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if !status.AuthEnabled || !status.NeedsSetup || !status.SetupTokenRequired || status.Authenticated || !status.RemoteEnabled {
		t.Fatalf("unexpected status with RequireAuth: %+v", status)
	}
}

func TestSetupLoginIdentifyLogoutAndPasswordChange(t *testing.T) {
	st := openAuthStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 2, 0, 0, 0, time.UTC)
	svc := New(st.DB(), Config{
		RequireAuth: true,
		Iterations:  1000,
		Now:         func() time.Time { return now },
	})
	tok, err := svc.InitSetupToken()
	if err != nil {
		t.Fatal(err)
	}
	if !svc.hasSetupToken || svc.setupTokenHash == ([32]byte{}) {
		t.Fatal("expected hashed setup token in Service")
	}

	// Wrong setup token is refused.
	if _, _, _, err := svc.SetupOwner(ctx, SetupInput{Password: "owner-password-1", SetupToken: "wrong"}); !errors.Is(err, ErrInvalidSetupToken) {
		t.Fatalf("bad setup token: got %v, want ErrInvalidSetupToken", err)
	}

	// Valid setup sets password, updates email/name, creates session, clears token.
	newEmail := "rina@example.test"
	newName := "Rina Halim"
	owner, cookie1, exp, err := svc.SetupOwner(ctx, SetupInput{
		Email:       &newEmail,
		DisplayName: &newName,
		Password:    "owner-password-1",
		SetupToken:  tok,
	})
	if err != nil {
		t.Fatal(err)
	}
	if svc.hasSetupToken || svc.setupTokenHash != ([32]byte{}) {
		t.Fatal("expected setup token hash to be zeroed after setup")
	}
	if owner.Email != newEmail || owner.DisplayName != newName || !exp.After(now) {
		t.Fatalf("unexpected setup owner: %+v, exp=%v", owner, exp)
	}

	// Setup cannot run twice.
	if _, _, _, err := svc.SetupOwner(ctx, SetupInput{Password: "owner-password-2"}); !errors.Is(err, ErrAlreadyConfigured) {
		t.Fatalf("second setup: got %v, want ErrAlreadyConfigured", err)
	}

	// Cookie identifies owner.
	req := httptest.NewRequest("GET", "/api/me", nil)
	req.AddCookie(&http.Cookie{Name: CookieName, Value: cookie1})
	uid, err := svc.Identify(req)
	if err != nil || uid != owner.ID {
		t.Fatalf("Identify with cookie1: got (%d, %v), want %d", uid, err, owner.ID)
	}

	// Advance clock by 10 minutes -> last_seen_at updates.
	now = now.Add(10 * time.Minute)
	if _, err := svc.Identify(req); err != nil {
		t.Fatal(err)
	}
	var lastSeen string
	if err := st.DB().QueryRow(`SELECT last_seen_at FROM sessions WHERE user_id = ?`, owner.ID).Scan(&lastSeen); err != nil {
		t.Fatal(err)
	}
	if lastSeen != now.Format(time.RFC3339) {
		t.Errorf("last_seen_at = %q, want %q", lastSeen, now.Format(time.RFC3339))
	}

	// Second login creates a second session; changing own password keeps cookie2 and revokes cookie1.
	_, cookie2, _, err := svc.Login(ctx, "10.0.0.1", "RINA@example.test", "owner-password-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.ChangeOwnPassword(ctx, owner.ID, "wrong-current", "owner-password-2", cookie2); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong current password: got %v", err)
	}
	if err := svc.ChangeOwnPassword(ctx, owner.ID, "owner-password-1", "owner-password-2", cookie2); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Identify(req); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("cookie1 still valid after password change: %v", err)
	}
	req2 := httptest.NewRequest("GET", "/api/me", nil)
	req2.AddCookie(&http.Cookie{Name: CookieName, Value: cookie2})
	if id2, err := svc.Identify(req2); err != nil || id2 != owner.ID {
		t.Errorf("cookie2 should stay valid: (%d, %v)", id2, err)
	}

	// Logout revokes cookie2.
	if err := svc.Logout(ctx, cookie2); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Identify(req2); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("cookie2 valid after logout: %v", err)
	}

	// Expiry check: login and jump past SessionLifetime.
	_, cookie3, _, err := svc.Login(ctx, "10.0.0.1", newEmail, "owner-password-2")
	if err != nil {
		t.Fatal(err)
	}
	req3 := httptest.NewRequest("GET", "/api/me", nil)
	req3.AddCookie(&http.Cookie{Name: CookieName, Value: cookie3})
	now = now.Add(SessionLifetime + time.Minute)
	if _, err := svc.Identify(req3); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("expired cookie accepted: %v", err)
	}
}

func TestRateLimiterAndDisabledUser(t *testing.T) {
	st := openAuthStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 2, 0, 0, 0, time.UTC)
	svc := New(st.DB(), Config{
		RequireAuth: true,
		Iterations:  1000,
		Now:         func() time.Time { return now },
	})
	ppl := people.New(st.DB(), people.Config{})
	u, err := ppl.CreateUser(ctx, people.NewUser{Email: "op@example.test", DisplayName: "Op"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetUserPassword(ctx, u.ID, "operator-pass-1"); err != nil {
		t.Fatal(err)
	}

	// Log in, then disable user -> Identify immediately rejects and session is gone.
	_, tok, _, err := svc.Login(ctx, "192.0.2.5", "op@example.test", "operator-pass-1")
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	if _, err := ppl.UpdateUser(ctx, u.ID, people.UserChange{Disabled: &yes}); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/api/me", nil)
	req.AddCookie(&http.Cookie{Name: CookieName, Value: tok})
	if _, err := svc.Identify(req); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("disabled user identified: %v", err)
	}
	if _, _, _, err := svc.Login(ctx, "192.0.2.5", "op@example.test", "operator-pass-1"); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("disabled user login: %v", err)
	}

	// Rate limiting after 10 failures.
	for i := range maxAttemptsPerWindow - 1 {
		if _, _, _, err := svc.Login(ctx, "192.0.2.5", "op@example.test", "wrong"); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
	var rl *RateLimitError
	if _, _, _, err := svc.Login(ctx, "192.0.2.5", "op@example.test", "wrong"); !errors.As(err, &rl) {
		t.Fatalf("expected RateLimitError on 11th attempt, got %v", err)
	}
	// After window passes, login can run again.
	now = now.Add(rateWindow + time.Second)
	if _, _, _, err := svc.Login(ctx, "192.0.2.5", "op@example.test", "wrong"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("after rate window: got %v, want ErrInvalidCredentials", err)
	}

	// CLI SetPasswordByEmail works and verifies no password hash leaked into audit_events.
	no := false
	if _, err := ppl.UpdateUser(ctx, u.ID, people.UserChange{Disabled: &no}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetPasswordByEmail(ctx, "op@example.test", "cli-reset-pass-1"); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := svc.Login(ctx, "192.0.2.99", "op@example.test", "cli-reset-pass-1"); err != nil {
		t.Fatalf("login after SetPasswordByEmail: %v", err)
	}
	checkNoPasswordInAudit(t, st.DB())
}

// Attempts sent at once are limited like attempts sent in a row. Each
// is counted before its password is checked, so of 4×limit wrong guesses
// at once exactly limit are checked and the rest refused. Run it under the
// race detector.
func TestRateLimiterHoldsUnderParallelAttempts(t *testing.T) {
	st := openAuthStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 12, 2, 0, 0, 0, time.UTC)
	// Enough rounds that a check takes far longer than the count, as the
	// real 600,000 rounds do: on today's code every attempt is let through
	// before the first failure is recorded.
	svc := New(st.DB(), Config{RequireAuth: true, Iterations: 50_000, Now: func() time.Time { return now }})
	ppl := people.New(st.DB(), people.Config{})
	u, err := ppl.CreateUser(ctx, people.NewUser{Email: "op@example.test", DisplayName: "Op"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetUserPassword(ctx, u.ID, "operator-pass-1"); err != nil {
		t.Fatal(err)
	}

	const n = 4 * maxAttemptsPerWindow
	start := make(chan struct{})
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, _, _, err := svc.Login(ctx, "192.0.2.7", "op@example.test", "wrong-guess-1")
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	var checked, refused int
	for err := range errs {
		var rl *RateLimitError
		switch {
		case errors.Is(err, ErrInvalidCredentials):
			checked++
		case errors.As(err, &rl):
			refused++
		default:
			t.Errorf("Login: %v, want ErrInvalidCredentials or *RateLimitError", err)
		}
	}
	if checked != maxAttemptsPerWindow || refused != n-maxAttemptsPerWindow {
		t.Errorf("of %d attempts at once, %d were checked and %d refused; want %d checked, as in a row",
			n, checked, refused, maxAttemptsPerWindow)
	}
	// The right password from the same place is refused too until the
	// window passes: the limit is on attempts, not only on wrong ones.
	var rl *RateLimitError
	if _, _, _, err := svc.Login(ctx, "192.0.2.7", "op@example.test", "operator-pass-1"); !errors.As(err, &rl) {
		t.Errorf("Login after the limit: %v, want *RateLimitError", err)
	}
}

// A sign-in that succeeds gives back the slot it took, so one place may
// sign in more often than the limit on failures (the count taken
// before the check is returned on success).
func TestSuccessfulSignInsAreNotCounted(t *testing.T) {
	st := openAuthStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 12, 2, 0, 0, 0, time.UTC)
	svc := New(st.DB(), Config{RequireAuth: true, Iterations: 1000, Now: func() time.Time { return now }})
	ppl := people.New(st.DB(), people.Config{})
	u, err := ppl.CreateUser(ctx, people.NewUser{Email: "op@example.test", DisplayName: "Op"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetUserPassword(ctx, u.ID, "operator-pass-1"); err != nil {
		t.Fatal(err)
	}
	for i := range maxAttemptsPerWindow - 1 {
		if _, _, _, err := svc.Login(ctx, "192.0.2.8", "nobody@example.test", "wrong-guess-1"); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("wrong guess %d: %v", i, err)
		}
	}
	for i := range 2 * maxAttemptsPerWindow {
		if _, _, _, err := svc.Login(ctx, "192.0.2.8", "op@example.test", "operator-pass-1"); err != nil {
			t.Fatalf("sign-in %d after %d wrong guesses: %v", i, maxAttemptsPerWindow-1, err)
		}
	}
	var rl *RateLimitError
	if _, _, _, err := svc.Login(ctx, "192.0.2.8", "nobody@example.test", "wrong-guess-1"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("the tenth wrong guess: %v", err)
	}
	if _, _, _, err := svc.Login(ctx, "192.0.2.8", "op@example.test", "operator-pass-1"); !errors.As(err, &rl) {
		t.Errorf("sign-in after ten wrong guesses: %v, want *RateLimitError", err)
	}
}

func checkNoPasswordInAudit(t *testing.T, db *sql.DB) {
	t.Helper()
	rows, err := db.Query(`SELECT changes_json FROM audit_events`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var ch string
		if err := rows.Scan(&ch); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(ch, "pbkdf2") || strings.Contains(ch, "password") {
			t.Fatalf("audit_events leaked password data: %s", ch)
		}
	}
}

func TestSetupTokenHashOnlyAndRefusedAfterClaim(t *testing.T) {
	st := openAuthStore(t)
	ctx := context.Background()
	svc := New(st.DB(), Config{RequireAuth: true, RemoteEnabled: true, Iterations: 1000})

	tok, err := svc.InitSetupToken()
	if err != nil {
		t.Fatal(err)
	}
	wantSum := sha256.Sum256([]byte(tok))
	if !svc.hasSetupToken || svc.setupTokenHash != wantSum {
		t.Fatalf("setup token was not stored as SHA-256 hash")
	}

	if _, _, _, err := svc.SetupOwner(ctx, SetupInput{Password: "owner-password-1", SetupToken: tok}); err != nil {
		t.Fatalf("SetupOwner: %v", err)
	}
	if svc.hasSetupToken || svc.setupTokenHash != ([32]byte{}) {
		t.Fatalf("setup token not cleared after owner claimed")
	}
	if _, _, _, err := svc.SetupOwner(ctx, SetupInput{Password: "owner-password-2", SetupToken: tok}); !errors.Is(err, ErrAlreadyConfigured) {
		t.Fatalf("SetupOwner with old token after claim: got %v, want ErrAlreadyConfigured", err)
	}
}

func TestRateLimiterBoundedUnderEmailFlood(t *testing.T) {
	st := openAuthStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 2, 0, 0, 0, time.UTC)
	svc := New(st.DB(), Config{
		RequireAuth: true,
		Iterations:  1000,
		Now:         func() time.Time { return now },
	})

	for i := range maxRateBuckets + 500 {
		email := fmt.Sprintf("flood-%d@example.test", i)
		_, _, _, _ = svc.Login(ctx, "198.51.100.7", email, "wrong")
	}
	if n := len(svc.limiter.buckets); n > maxRateBuckets+2 {
		t.Fatalf("rate limiter buckets grew to %d, want <= %d", n, maxRateBuckets+2)
	}
	// The flooding IP must still be blocked despite email-bucket eviction.
	var rl *RateLimitError
	if _, _, _, err := svc.Login(ctx, "198.51.100.7", "brand-new@example.test", "wrong"); !errors.As(err, &rl) {
		t.Fatalf("flooding IP was not rate-limited after email flood: got %v", err)
	}
}
