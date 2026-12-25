package api

import (
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"mangest/internal/access"
	"mangest/internal/auth"
)

func (s *Server) routeAuth() {
	s.handle("GET /api/auth/status", s.authStatus)
	s.handle("POST /api/auth/setup", s.authSetup)
	s.handle("POST /api/auth/login", s.authLogin)
	s.handle("POST /api/auth/logout", s.authLogout)
	s.handle("POST /api/auth/password", s.changeOwnPassword)
	s.handle("POST /api/users/{id}/password", s.setUserPassword)
}

var errNoAuth = errors.New("api: no auth service configured")

func hasSessionCookie(r *http.Request) bool {
	c, err := r.Cookie(auth.CookieName)
	return err == nil && strings.TrimSpace(c.Value) != ""
}

func (s *Server) authStatus(w http.ResponseWriter, r *http.Request) error {
	if s.auth == nil {
		writeJSON(w, http.StatusOK, auth.Status{
			Authenticated: true,
			RemoteEnabled: s.allowRemote,
		})
		return nil
	}
	st, err := s.auth.Status(r.Context(), r)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, st)
	return nil
}

func (s *Server) authSetup(w http.ResponseWriter, r *http.Request) error {
	if s.auth == nil {
		return errNoAuth
	}
	fields, err := decodeObject(w, r, "email", "display_name", "password", "setup_token")
	if err != nil {
		return err
	}
	var (
		in    auth.SetupInput
		email string
		name  string
	)
	if sent, err := fields.take("email", &email); err != nil {
		return err
	} else if sent {
		in.Email = &email
	}
	if sent, err := fields.take("display_name", &name); err != nil {
		return err
	} else if sent {
		in.DisplayName = &name
	}
	if _, err := fields.take("password", &in.Password); err != nil {
		return err
	}
	if _, err := fields.take("setup_token", &in.SetupToken); err != nil {
		return err
	}
	person, rawToken, expires, err := s.auth.SetupOwner(r.Context(), in)
	if err != nil {
		return authError(err)
	}
	s.setSessionCookie(w, r, rawToken, expires)
	return s.writeMe(w, r, person)
}

func (s *Server) authLogin(w http.ResponseWriter, r *http.Request) error {
	if s.auth == nil {
		return errNoAuth
	}
	fields, err := decodeObject(w, r, "email", "password")
	if err != nil {
		return err
	}
	var email, password string
	if _, err := fields.take("email", &email); err != nil {
		return err
	}
	if _, err := fields.take("password", &password); err != nil {
		return err
	}
	person, rawToken, expires, err := s.auth.Login(r.Context(), clientIP(r), email, password)
	if err != nil {
		var rl *auth.RateLimitError
		if errors.As(err, &rl) {
			secs := max(1, int(rl.RetryAfter.Round(time.Second)/time.Second))
			w.Header().Set("Retry-After", strconv.Itoa(secs))
			return &apiError{
				status:  http.StatusTooManyRequests,
				code:    "rate_limited",
				message: "Too many failed sign-in attempts. Wait a few minutes and try again.",
				details: map[string]any{"retry_after_seconds": secs},
			}
		}
		return authError(err)
	}
	s.setSessionCookie(w, r, rawToken, expires)
	return s.writeMe(w, r, person)
}

func (s *Server) authLogout(w http.ResponseWriter, r *http.Request) error {
	if err := noBody(w, r); err != nil {
		return err
	}
	if s.auth != nil {
		if c, err := r.Cookie(auth.CookieName); err == nil {
			if err := s.auth.Logout(r.Context(), c.Value); err != nil {
				return err
			}
		}
	}
	s.clearSessionCookie(w, r)
	noContent(w)
	return nil
}

func (s *Server) changeOwnPassword(w http.ResponseWriter, r *http.Request) error {
	if s.auth == nil {
		return errNoAuth
	}
	person, r, err := s.acting(r)
	if err != nil {
		return err
	}
	fields, err := decodeObject(w, r, "current_password", "new_password")
	if err != nil {
		return err
	}
	var currentPw, newPw string
	if _, err := fields.take("current_password", &currentPw); err != nil {
		return err
	}
	if _, err := fields.take("new_password", &newPw); err != nil {
		return err
	}
	keep := ""
	if c, err := r.Cookie(auth.CookieName); err == nil {
		keep = c.Value
	}
	if err := s.auth.ChangeOwnPassword(r.Context(), person.ID, currentPw, newPw, keep); err != nil {
		return authError(err)
	}
	noContent(w)
	return nil
}

func (s *Server) setUserPassword(w http.ResponseWriter, r *http.Request) error {
	if s.auth == nil {
		return errNoAuth
	}
	person, r, err := s.acting(r)
	if err != nil {
		return err
	}
	if err := access.RequireOwner(person); err != nil {
		return accessError(err)
	}
	id, err := pathID(r, errUserNotFound)
	if err != nil {
		return err
	}
	fields, err := decodeObject(w, r, "password")
	if err != nil {
		return err
	}
	var password string
	if _, err := fields.take("password", &password); err != nil {
		return err
	}
	if err := s.auth.SetUserPassword(r.Context(), id, password); err != nil {
		return authError(err)
	}
	noContent(w)
	return nil
}

func (s *Server) writeMe(w http.ResponseWriter, r *http.Request, person access.Person) error {
	list, err := s.visibleProjects(r, person)
	if err != nil {
		return err
	}
	out := meOut{User: person, Projects: make([]projectBrief, len(list))}
	for i, p := range list {
		out.Projects[i] = projectBrief{ID: p.ID, Slug: p.Slug, Name: p.Name, Role: p.Role}
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, rawToken string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     auth.CookieName,
		Value:    rawToken,
		Path:     "/",
		Expires:  expires,
		MaxAge:   int(auth.SessionLifetime / time.Second),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.cookieSecure(r),
	})
}

func (s *Server) clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     auth.CookieName,
		Value:    "",
		Path:     "/",
		Expires:  time.Unix(0, 0).UTC(),
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.cookieSecure(r),
	})
}

func (s *Server) cookieSecure(r *http.Request) bool {
	if s.secureCookies || s.publicHTTPS || r.TLS != nil {
		return true
	}
	if s.publicOrigin != "" && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		return true
	}
	return false
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}

func authError(err error) error {
	var fe *auth.FieldError
	switch {
	case errors.As(err, &fe):
		return validationError(fe.Field, fe.Message)
	case errors.Is(err, auth.ErrUnauthenticated):
		return errUnauthenticated
	case errors.Is(err, auth.ErrInvalidCredentials):
		return &apiError{
			status:  http.StatusUnauthorized,
			code:    "invalid_credentials",
			message: "The email or password did not match an active account.",
		}
	case errors.Is(err, auth.ErrAlreadyConfigured):
		return &apiError{
			status:  http.StatusConflict,
			code:    "already_configured",
			message: "Sign-in is already set up. Sign in with your email and password instead.",
		}
	case errors.Is(err, auth.ErrInvalidSetupToken):
		return &apiError{
			status:  http.StatusForbidden,
			code:    "invalid_setup_token",
			message: "The setup token did not match the one mangest printed when it started.",
		}
	case errors.Is(err, auth.ErrUserNotFound):
		return errUserNotFound
	}
	return err
}
