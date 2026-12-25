// Package web serves the web page at / and hands every /api path to the API.
//
// The page is the single-page app built from web/ with bun. It is embedded
// in the binary only when the binary is built with the tag ui (see
// scripts/build.sh), so that go build ./... needs no bun.
package web

import (
	"bytes"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"strings"
	"time"
)

// contentSecurityPolicy lets the page load scripts, styles, images, fonts and
// API answers from mangest itself and nothing else. Every directive names
// 'self' only.
const contentSecurityPolicy = "default-src 'self'; base-uri 'self'; form-action 'self'; frame-ancestors 'self'"

// notBuiltText is the whole page of a binary built without the tag ui.
const notBuiltText = "The web page was not built into this copy of mangest, so only the API under /api answers.\n" +
	"To get the page, run scripts/build.sh in the mangest folder (it needs bun), then start bin/mangest.\n"

// Options configures web page serving for remote or reverse-proxied deployments.
type Options struct {
	AllowRemote bool
	PublicURL   string
}

// Handler answers /api and every path under it with api, and every other
// path with the page in files. files holds index.html at its root and the
// hashed bundles under assets/. With files nil, or without index.html,
// every page path answers a plain page saying how to build it.
func Handler(api http.Handler, files fs.FS) http.Handler {
	return HandlerWithOptions(api, files, Options{})
}

// HandlerWithOptions is Handler with remote-access and reverse-proxy options.
func HandlerWithOptions(api http.Handler, files fs.FS, opts Options) http.Handler {
	page := newPage(files, opts)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isAPIPath(r.URL.Path) {
			api.ServeHTTP(w, r)
			return
		}
		page.ServeHTTP(w, r)
	})
}

// isAPIPath reports whether p belongs to the API, whose own 404 then answers
// a path it does not know. /apiary is the page's.
func isAPIPath(p string) bool {
	return p == "/api" || strings.HasPrefix(p, "/api/")
}

type page struct {
	files        fs.FS
	index        []byte // nil when the page was not built
	allowRemote  bool
	publicOrigin string
	publicHost   string
}

func newPage(files fs.FS, opts ...Options) *page {
	var o Options
	if len(opts) > 0 {
		o = opts[0]
	}
	p := &page{files: files, allowRemote: o.AllowRemote}
	if o.PublicURL != "" {
		if u, err := url.Parse(o.PublicURL); err == nil && u.Hostname() != "" {
			p.publicHost = strings.ToLower(u.Hostname())
			p.publicOrigin = strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
		}
	}
	if files != nil {
		if b, err := fs.ReadFile(files, "index.html"); err == nil {
			p.index = b
		}
	}
	return p
}

func (p *page) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", contentSecurityPolicy)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "SAMEORIGIN")
	h.Set("Referrer-Policy", "no-referrer")

	// The same rule as the API's: a page on another site may reach mangest
	// through the person's browser, and must get nothing back.
	if !p.callerAllowed(r) {
		if !p.allowRemote && p.publicHost == "" {
			plain(w, http.StatusNotFound, "mangest only answers requests addressed to 127.0.0.1, ::1 or localhost.\n")
		} else {
			plain(w, http.StatusNotFound, "mangest did not recognize the host or origin of this request.\n")
		}
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Allow", "GET, HEAD")
		plain(w, http.StatusMethodNotAllowed, "The web page can only be read. Use GET or HEAD.\n")
		return
	}
	if p.index == nil {
		plain(w, http.StatusOK, notBuiltText)
		return
	}
	// A path with an empty, "." or ".." segment names no file of the page,
	// so it never reaches the file system. fs.FS refuses such names as well;
	// this keeps the answer a 404 instead of the page.
	if !cleanPath(r.URL.Path) {
		plain(w, http.StatusNotFound, "There is no such file.\n")
		return
	}

	name := strings.TrimPrefix(r.URL.Path, "/")
	switch {
	case name == "" || name == "index.html":
		p.serveIndex(w, r)
	case name == "assets" || strings.HasPrefix(name, "assets/"):
		// Vite puts a hash of the content in every name here, so a name
		// never changes meaning and the browser may keep it for a year.
		p.serveFile(w, r, name, "public, max-age=31536000, immutable")
	case strings.Contains(path.Base(name), "."):
		// A file beside index.html, such as favicon.svg, keeps its name
		// across builds, so the browser asks each time whether it changed.
		p.serveFile(w, r, name, "no-cache")
	default:
		// Any other path, such as /projects/1/servers, is the page's own
		// address: the page reads it and shows what it names.
		p.serveIndex(w, r)
	}
}

func (p *page) serveIndex(w http.ResponseWriter, r *http.Request) {
	// index.html names the current bundles, so it is never kept: a new
	// build is picked up on the next load.
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(p.index))
}

// serveFile answers the file name in p.files, or a plain 404. A missing
// asset is never answered with the page: a stale script link must fail
// instead of loading HTML as a script.
func (p *page) serveFile(w http.ResponseWriter, r *http.Request, name, cacheControl string) {
	f, err := p.files.Open(name)
	if err != nil {
		plain(w, http.StatusNotFound, "There is no such file.\n")
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.IsDir() {
		plain(w, http.StatusNotFound, "There is no such file.\n")
		return
	}
	rs, ok := f.(io.ReadSeeker)
	if !ok {
		b, err := io.ReadAll(f)
		if err != nil {
			plain(w, http.StatusInternalServerError, "mangest could not read this file. Build it again with scripts/build.sh.\n")
			return
		}
		rs = bytes.NewReader(b)
	}
	if ctype := mime.TypeByExtension(path.Ext(name)); ctype != "" {
		w.Header().Set("Content-Type", ctype)
	}
	w.Header().Set("Cache-Control", cacheControl)
	// Embedded files have no time; ServeContent then sends no Last-Modified.
	http.ServeContent(w, r, name, info.ModTime(), rs)
}

func plain(w http.ResponseWriter, status int, text string) {
	h := w.Header()
	h.Del("Content-Encoding")
	h.Del("Content-Length")
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, text)
}

// cleanPath reports whether p starts with / and has no empty, "." or ".."
// segment. A trailing slash is allowed.
func cleanPath(p string) bool {
	if p == "" || p[0] != '/' {
		return false
	}
	c := path.Clean(p)
	if strings.HasSuffix(p, "/") && c != "/" {
		c += "/"
	}
	return c == p
}

func (p *page) callerAllowed(r *http.Request) bool {
	if !p.allowRemote && p.publicHost == "" {
		return callerOnThisMachine(r)
	}
	reqHost := hostOnly(r.Host)
	if reqHost == "" {
		return false
	}
	if !p.allowRemote && !isLoopbackHost(reqHost) && !strings.EqualFold(reqHost, p.publicHost) {
		return false
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Hostname() == "" {
			return false
		}
		originStr := strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
		if p.publicOrigin != "" && originStr == p.publicOrigin {
			return true
		}
		if strings.EqualFold(u.Hostname(), reqHost) {
			return true
		}
		if !p.allowRemote && isLoopbackHost(u.Hostname()) {
			return true
		}
		return false
	}
	return true
}

// callerOnThisMachine applies the rule internal/api applies to every API
// call (checkCaller in internal/api/loopback.go): the Host header, and the
// Origin header when there is one, name 127.0.0.0/8, ::1 or localhost.
func callerOnThisMachine(r *http.Request) bool {
	if !isLoopbackHost(hostOnly(r.Host)) {
		return false
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || !isLoopbackHost(u.Hostname()) {
			return false
		}
	}
	return true
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

func hostOnly(hostport string) string {
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		return host
	}
	return strings.TrimSuffix(strings.TrimPrefix(hostport, "["), "]")
}
