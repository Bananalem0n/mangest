package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mangest/internal/access"
	"mangest/internal/auth"
	"mangest/internal/store"
)

func newAuthAPIServer(t *testing.T, authCfg auth.Config, apiExtra func(*Config)) (*Server, *auth.Service, *store.Store) {
	t.Helper()
	st, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if authCfg.Iterations == 0 {
		authCfg.Iterations = 1000
	}
	authSvc := auth.New(st.DB(), authCfg)
	cfg := withPeople(st.DB(), Config{
		Version: "test",
		Auth:    authSvc,
	})
	cfg.Access = access.New(st.DB(), access.Config{Identify: authSvc.Identify})
	if apiExtra != nil {
		apiExtra(&cfg)
	}
	return New(cfg), authSvc, st
}

func doRec(s *Server, method, path, body string, headers map[string]string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Host = "127.0.0.1:8080"
	req.RemoteAddr = "127.0.0.1:12345"
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		if k == "Host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func findCookie(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestAuthLoopbackDefaultsToOwnerUntilSetup(t *testing.T) {
	s, _, _ := newAuthAPIServer(t, auth.Config{}, nil)

	rec := doRec(s, "GET", "/api/auth/status", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status: %d %s", rec.Code, rec.Body.String())
	}
	var st auth.Status
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.AuthEnabled || !st.NeedsSetup || !st.Authenticated {
		t.Fatalf("unexpected loopback status: %+v", st)
	}

	// Loopback /api/me works without a cookie until a password is set.
	if rec := doRec(s, "GET", "/api/me", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("/api/me without password: %d %s", rec.Code, rec.Body.String())
	}
}

func TestAuthSetupLoginUsersPasswordAndLogout(t *testing.T) {
	s, authSvc, _ := newAuthAPIServer(t, auth.Config{RequireAuth: true, RemoteEnabled: true}, func(c *Config) {
		c.AllowRemote = true
	})
	tok, err := authSvc.InitSetupToken()
	if err != nil {
		t.Fatal(err)
	}

	// Unauthenticated /api/me returns 401 unauthenticated.
	rec := doRec(s, "GET", "/api/me", "", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /api/me: got %d %s, want 401", rec.Code, rec.Body.String())
	}
	var e errorJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil || e.Error.Code != "unauthenticated" {
		t.Fatalf("expected unauthenticated code, got %s", rec.Body.String())
	}

	// Setup fails with bad setup_token.
	rec = doRec(s, "POST", "/api/auth/setup", `{"password":"owner-password-1","setup_token":"wrong"}`, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("bad setup token: got %d %s, want 403", rec.Code, rec.Body.String())
	}

	// Valid setup succeeds and sets HttpOnly SameSite=Lax cookie.
	rec = doRec(s, "POST", "/api/auth/setup", `{"email":"owner@example.test","display_name":"Owner One","password":"owner-password-1","setup_token":"`+tok+`"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("setup: got %d %s, want 200", rec.Code, rec.Body.String())
	}
	ownerCookie := findCookie(rec, auth.CookieName)
	if ownerCookie == nil || ownerCookie.Value == "" || !ownerCookie.HttpOnly || ownerCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("unexpected session cookie: %+v", ownerCookie)
	}

	// Second setup is refused with 409 already_configured.
	rec = doRec(s, "POST", "/api/auth/setup", `{"password":"owner-password-2"}`, nil, ownerCookie)
	if rec.Code != http.StatusConflict {
		t.Fatalf("second setup: got %d %s, want 409", rec.Code, rec.Body.String())
	}

	// Owner creates an operator with a password, and signs them in.
	rec = doRec(s, "POST", "/api/users", `{"email":"op@example.test","display_name":"Op","is_owner":false,"password":"op-password-1"}`, nil, ownerCookie)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create user with password: got %d %s", rec.Code, rec.Body.String())
	}
	var op userJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &op); err != nil {
		t.Fatal(err)
	}

	rec = doRec(s, "POST", "/api/auth/login", `{"email":"op@example.test","password":"op-password-1"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("op login: got %d %s", rec.Code, rec.Body.String())
	}
	opCookie := findCookie(rec, auth.CookieName)
	if opCookie == nil || opCookie.Value == "" {
		t.Fatal("missing op session cookie")
	}

	// Operator cannot call POST /api/users/{id}/password (owner-only).
	rec = doRec(s, "POST", "/api/users/1/password", `{"password":"new-password-9"}`, nil, opCookie)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("op setting user password: got %d %s, want 403", rec.Code, rec.Body.String())
	}

	// Operator changes own password -> current session stays valid.
	rec = doRec(s, "POST", "/api/auth/password", `{"current_password":"op-password-1","new_password":"op-password-2"}`, nil, opCookie)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("change own password: got %d %s", rec.Code, rec.Body.String())
	}
	if rec := doRec(s, "GET", "/api/me", "", nil, opCookie); rec.Code != http.StatusOK {
		t.Fatalf("op session after own password change: %d %s", rec.Code, rec.Body.String())
	}

	// Disabling op immediately invalidates opCookie.
	rec = doRec(s, "PATCH", "/api/users/"+strconvFormat(op.ID), `{"disabled":true}`, nil, ownerCookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("disable user: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doRec(s, "GET", "/api/me", "", nil, opCookie); rec.Code != http.StatusUnauthorized {
		t.Fatalf("disabled user still authenticated: %d %s", rec.Code, rec.Body.String())
	}

	// Logout clears ownerCookie and rejects future /api/me.
	rec = doRec(s, "POST", "/api/auth/logout", "", nil, ownerCookie)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("logout: %d %s", rec.Code, rec.Body.String())
	}
	if cleared := findCookie(rec, auth.CookieName); cleared == nil || cleared.MaxAge >= 0 {
		t.Fatalf("logout did not clear cookie: %+v", cleared)
	}
	if rec := doRec(s, "GET", "/api/me", "", nil, ownerCookie); rec.Code != http.StatusUnauthorized {
		t.Fatalf("ownerCookie valid after logout: %d %s", rec.Code, rec.Body.String())
	}
}

func TestAuthRateLimit(t *testing.T) {
	s, _, _ := newAuthAPIServer(t, auth.Config{RequireAuth: true}, nil)
	rec := doRec(s, "POST", "/api/auth/setup", `{"password":"owner-password-1"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("setup: %d %s", rec.Code, rec.Body.String())
	}
	for range 10 {
		r := doRec(s, "POST", "/api/auth/login", `{"email":"admin@localhost","password":"wrong-password"}`, nil)
		if r.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 before rate limit, got %d %s", r.Code, r.Body.String())
		}
	}
	r := doRec(s, "POST", "/api/auth/login", `{"email":"admin@localhost","password":"wrong-password"}`, nil)
	if r.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 rate_limited, got %d %s", r.Code, r.Body.String())
	}
	if r.Header().Get("Retry-After") == "" {
		t.Error("expected Retry-After header on 429")
	}
}

func TestCSRFAcrossSiteAndFormContentTypeRefused(t *testing.T) {
	s, _, _ := newAuthAPIServer(t, auth.Config{RequireAuth: true, RemoteEnabled: true}, func(c *Config) {
		c.AllowRemote = true
		c.PublicURL = "https://ops.example.test"
	})
	rec := doRec(s, "POST", "/api/auth/setup", `{"password":"owner-password-1"}`, map[string]string{
		"Host":              "ops.example.test",
		"Origin":            "https://ops.example.test",
		"X-Forwarded-Proto": "https",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("setup via public URL: %d %s", rec.Code, rec.Body.String())
	}
	cookie := findCookie(rec, auth.CookieName)
	if cookie == nil || !cookie.Secure {
		t.Fatalf("expected Secure cookie for https public URL, got %+v", cookie)
	}

	// Cross-site Sec-Fetch-Site is refused with 403 csrf_rejected.
	rec = doRec(s, "POST", "/api/projects", `{"name":"P","description":""}`, map[string]string{
		"Host":           "ops.example.test",
		"Sec-Fetch-Site": "cross-site",
	}, cookie)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site POST: got %d %s, want 403", rec.Code, rec.Body.String())
	}
	var e errorJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil || e.Error.Code != "csrf_rejected" {
		t.Fatalf("expected csrf_rejected, got %s", rec.Body.String())
	}

	// Cookie-authenticated form-urlencoded POST is refused with 403 csrf_rejected.
	rec = doRec(s, "POST", "/api/projects", "name=evil", map[string]string{
		"Host":         "ops.example.test",
		"Content-Type": "application/x-www-form-urlencoded",
	}, cookie)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("form content-type POST: got %d %s, want 403", rec.Code, rec.Body.String())
	}
}

func TestAllRegisteredRoutesInRoleTable(t *testing.T) {
	s, _, _ := newAuthAPIServer(t, auth.Config{}, nil)
	calls := routeCalls(routeFixture{shared: 1, sharedToDelete: 2, own: 3, ownToDelete: 4})
	reached := map[string]bool{}
	for _, c := range calls {
		req := httptest.NewRequest(c.method, c.path, nil)
		_, pattern := s.mux.Handler(req)
		if pattern != "" {
			reached[pattern] = true
		}
	}
	for _, pattern := range s.routes {
		if !reached[pattern] {
			t.Errorf("route %q is missing from routeCalls in routes_test.go", pattern)
		}
	}
}

func TestCSRFProtectsSlice1AndProjectWriteRoutes(t *testing.T) {
	s, _, _ := newAuthAPIServer(t, auth.Config{RequireAuth: true}, nil)
	rec := doRec(s, "POST", "/api/auth/setup", `{"password":"owner-password-1"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("setup: %d %s", rec.Code, rec.Body.String())
	}
	cookie := findCookie(rec, auth.CookieName)
	if cookie == nil {
		t.Fatal("missing cookie")
	}

	routes := []struct {
		method string
		path   string
		body   string
	}{
		{"POST", "/api/servers", `{"name":"x","connection":"local"}`},
		{"PATCH", "/api/servers/1", `{"environment_id":1}`},
		{"DELETE", "/api/servers/1", ""},
		{"POST", "/api/runs", `{}`},
		{"POST", "/api/projects/1/servers", `{"name":"x","connection":"local"}`},
		{"PUT", "/api/projects/1/servers/1/tags", `{"tags":[]}`},
	}
	for _, rt := range routes {
		for _, tc := range []struct {
			name    string
			headers map[string]string
		}{
			{"sec-fetch-site", map[string]string{"Sec-Fetch-Site": "cross-site"}},
			{"text-plain", map[string]string{"Content-Type": "text/plain"}},
			{"form-urlencoded", map[string]string{"Content-Type": "application/x-www-form-urlencoded"}},
		} {
			r := doRec(s, rt.method, rt.path, rt.body, tc.headers, cookie)
			if r.Code != http.StatusForbidden {
				t.Errorf("%s %s (%s): got %d %s, want 403", rt.method, rt.path, tc.name, r.Code, r.Body.String())
				continue
			}
			var e errorJSON
			if err := json.Unmarshal(r.Body.Bytes(), &e); err != nil || e.Error.Code != "csrf_rejected" {
				t.Errorf("%s %s (%s): got %s, want csrf_rejected", rt.method, rt.path, tc.name, r.Body.String())
			}
		}
	}
}

func TestAuthStaysEnabledOncePasswordSet(t *testing.T) {
	s, _, _ := newAuthAPIServer(t, auth.Config{}, nil)
	rec := doRec(s, "POST", "/api/auth/setup", `{"password":"owner-password-1"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("setup: %d %s", rec.Code, rec.Body.String())
	}
	cookie := findCookie(rec, auth.CookieName)

	// Setting an empty password cannot turn auth off.
	rec = doRec(s, "POST", "/api/users/1/password", `{"password":""}`, nil, cookie)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("empty password reset: got %d %s, want 422", rec.Code, rec.Body.String())
	}
	// Auth status stays enabled even on loopback once a password is set.
	rec = doRec(s, "GET", "/api/auth/status", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status: %d %s", rec.Code, rec.Body.String())
	}
	var st auth.Status
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !st.AuthEnabled || st.NeedsSetup || st.Authenticated {
		t.Fatalf("unexpected auth status without cookie: %+v", st)
	}
}

func TestDisabledUserSessionImmediatelyRejected(t *testing.T) {
	s, _, _ := newAuthAPIServer(t, auth.Config{}, nil)
	rec := doRec(s, "POST", "/api/auth/setup", `{"password":"owner-password-1"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("setup: %d %s", rec.Code, rec.Body.String())
	}
	ownerCookie := findCookie(rec, auth.CookieName)

	rec = doRec(s, "POST", "/api/users", `{"email":"viewer@example.test","display_name":"View","is_owner":false,"password":"viewer-password-1"}`, nil, ownerCookie)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create user: %d %s", rec.Code, rec.Body.String())
	}
	var u userJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &u); err != nil {
		t.Fatal(err)
	}
	rec = doRec(s, "POST", "/api/auth/login", `{"email":"viewer@example.test","password":"viewer-password-1"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("login: %d %s", rec.Code, rec.Body.String())
	}
	uCookie := findCookie(rec, auth.CookieName)
	if rec := doRec(s, "GET", "/api/me", "", nil, uCookie); rec.Code != http.StatusOK {
		t.Fatalf("enabled user /api/me: %d %s", rec.Code, rec.Body.String())
	}

	rec = doRec(s, "PATCH", "/api/users/"+strconvFormat(u.ID), `{"disabled":true}`, nil, ownerCookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("disable user: %d %s", rec.Code, rec.Body.String())
	}
	rec = doRec(s, "GET", "/api/me", "", nil, uCookie)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("disabled user /api/me: got %d %s, want 401", rec.Code, rec.Body.String())
	}
}

func strconvFormat(id int64) string {
	return json.Number(strings.TrimSpace(func() string {
		b, _ := json.Marshal(id)
		return string(b)
	}())).String()
}
