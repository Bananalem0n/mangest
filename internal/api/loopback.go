package api

import (
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
)

// isLoopbackHost reports whether host, with no port and no brackets, names
// this machine only: "localhost", or an IP address in 127.0.0.0/8 or ::1.
// It judges the Host and Origin of a request, so it is wider than the hosts
// --listen takes: any of these still means the caller is on this machine.
func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

// hostOnly drops the port and the brackets of an IPv6 address.
func hostOnly(hostport string) string {
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		return host
	}
	return strings.TrimSuffix(strings.TrimPrefix(hostport, "["), "]")
}

// checkCaller refuses a request that a web page on another site made through
// the person's browser. Listening on loopback keeps other machines out, but
// a page can still reach 127.0.0.1 by pointing its own name at it (the Host
// header then names that site) or by sending a request across sites (the
// Origin header then names that site). mangest has no routes for either.
func checkCaller(r *http.Request) *apiError {
	if !isLoopbackHost(hostOnly(r.Host)) {
		return &apiError{
			status:  http.StatusNotFound,
			code:    "not_found",
			message: "mangest only answers requests addressed to 127.0.0.1, ::1 or localhost.",
		}
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || !isLoopbackHost(u.Hostname()) {
			return &apiError{
				status:  http.StatusNotFound,
				code:    "not_found",
				message: "mangest only answers requests from pages on 127.0.0.1, ::1 or localhost.",
			}
		}
	}
	return nil
}

func (s *Server) checkHostAndOrigin(r *http.Request) *apiError {
	if !s.allowRemote && s.publicHost == "" {
		return checkCaller(r)
	}
	reqHost := hostOnly(r.Host)
	if reqHost == "" {
		return &apiError{
			status:  http.StatusNotFound,
			code:    "not_found",
			message: "mangest did not recognize the host of this request.",
		}
	}
	if !s.allowRemote && !isLoopbackHost(reqHost) && !strings.EqualFold(reqHost, s.publicHost) {
		return &apiError{
			status:  http.StatusNotFound,
			code:    "not_found",
			message: "mangest only answers requests addressed to this machine or its configured public URL.",
		}
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Hostname() == "" {
			return &apiError{
				status:  http.StatusNotFound,
				code:    "not_found",
				message: "mangest did not recognize the Origin of this request.",
			}
		}
		originStr := strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
		allowed := (s.publicOrigin != "" && originStr == s.publicOrigin) ||
			strings.EqualFold(u.Hostname(), reqHost) ||
			(!s.allowRemote && isLoopbackHost(u.Hostname()))
		if !allowed {
			return &apiError{
				status:  http.StatusNotFound,
				code:    "not_found",
				message: "mangest refused this request because its Origin does not match this server.",
			}
		}
	}
	return nil
}

func isSafeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	return false
}

func (s *Server) checkCSRF(r *http.Request) *apiError {
	if isSafeMethod(r.Method) {
		return nil
	}
	hasCookie := hasSessionCookie(r)
	if hasCookie {
		if ct := r.Header.Get("Content-Type"); ct != "" {
			media, _, _ := mime.ParseMediaType(ct)
			switch media {
			case "application/x-www-form-urlencoded", "multipart/form-data", "text/plain":
				return errCSRFRejected
			}
		}
	}
	if s.allowRemote || s.publicHost != "" || r.Header.Get("Sec-Fetch-Site") != "" || hasCookie {
		if err := s.csrf.Check(r); err != nil {
			return errCSRFRejected
		}
	}
	return nil
}

var errCSRFRejected = &apiError{
	status:  http.StatusForbidden,
	code:    "csrf_rejected",
	message: "This request came from another site, so mangest refused it. Use mangest directly from its own page.",
}
