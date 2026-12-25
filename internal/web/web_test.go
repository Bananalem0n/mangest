package web

import (
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

const (
	indexHTML = `<!doctype html><title>mangest</title><script type="module" src="/assets/index-abc123.js"></script>`
	assetJS   = `console.log("page")`
	secret    = "outside the built files"
)

// builtFiles stands in for web/dist. The built page is "site"; a file
// beside it must never be served, whatever the path.
func builtFiles(t *testing.T) fs.FS {
	t.Helper()
	root := fstest.MapFS{
		"site/index.html":             {Data: []byte(indexHTML)},
		"site/favicon.svg":            {Data: []byte(`<svg></svg>`)},
		"site/assets/index-abc123.js": {Data: []byte(assetJS)},
		"site/assets/_shared-1.css":   {Data: []byte(`body{}`)},
		"secret.txt":                  {Data: []byte(secret)},
		"site/assets/sub/deep.js":     {Data: []byte(`1`)},
	}
	sub, err := fs.Sub(root, "site")
	if err != nil {
		t.Fatal(err)
	}
	return sub
}

// fakeAPI answers like internal/api does for every path it is given, so a
// test can tell which handler a request reached.
var fakeAPI = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path == "/api/health" {
		_, _ = io.WriteString(w, `{"status":"ok"}`)
		return
	}
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, `{"error":{"code":"not_found","message":"There is no such API call.","details":{}}}`)
})

func do(t *testing.T, h http.Handler, method, target string, header map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, target, nil)
	r.Host = "127.0.0.1:8080"
	for k, v := range header {
		if k == "Host" {
			r.Host = v
			continue
		}
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func isPage(w *httptest.ResponseRecorder) bool {
	return w.Code == http.StatusOK && w.Body.String() == indexHTML
}

func TestThePageAnswersEveryPathItRoutes(t *testing.T) {
	h := Handler(fakeAPI, builtFiles(t))
	for _, path := range []string{
		"/", "/index.html", "/projects/1/servers", "/projects/2/tasks", "/projects/1/servers/",
		"/projects", "/anything/the/page/decides", "/api-docs", "/apiary",
	} {
		w := do(t, h, http.MethodGet, path, nil)
		if !isPage(w) {
			t.Errorf("GET %s: %d %q, want the page", path, w.Code, w.Body.String())
		}
		if got := w.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
			t.Errorf("GET %s: Content-Type %q", path, got)
		}
	}
}

func TestAPIPathsStayWithTheAPI(t *testing.T) {
	h := Handler(fakeAPI, builtFiles(t))
	w := do(t, h, http.MethodGet, "/api/health", nil)
	if w.Code != http.StatusOK || w.Body.String() != `{"status":"ok"}` {
		t.Errorf("GET /api/health: %d %q", w.Code, w.Body.String())
	}
	for _, path := range []string{"/api", "/api/", "/api/nope", "/api/projects/1/servers/9/nope", "/api//health"} {
		w := do(t, h, http.MethodGet, path, nil)
		var body struct {
			Error struct{ Code string } `json:"error"`
		}
		if w.Code != http.StatusNotFound || json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Error.Code != "not_found" {
			t.Errorf("GET %s: %d %q, want the API's JSON not_found", path, w.Code, w.Body.String())
		}
	}
}

func TestAssetsAreCachedAndTheIndexIsNot(t *testing.T) {
	h := Handler(fakeAPI, builtFiles(t))

	w := do(t, h, http.MethodGet, "/assets/index-abc123.js", nil)
	if w.Code != http.StatusOK || w.Body.String() != assetJS {
		t.Fatalf("GET asset: %d %q", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Errorf("asset Cache-Control %q", got)
	}
	if got := w.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/javascript") {
		t.Errorf("asset Content-Type %q", got)
	}
	// Vite may start a shared chunk's name with "_"; it is served like any other.
	if w := do(t, h, http.MethodGet, "/assets/_shared-1.css", nil); w.Code != http.StatusOK {
		t.Errorf("GET /assets/_shared-1.css: %d", w.Code)
	}

	for _, path := range []string{"/", "/index.html", "/projects/1/servers"} {
		w := do(t, h, http.MethodGet, path, nil)
		if got := w.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("GET %s: Cache-Control %q, want no-store", path, got)
		}
	}
	// A file beside index.html has no hash in its name, so it is checked each time.
	if w := do(t, h, http.MethodGet, "/favicon.svg", nil); w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("GET /favicon.svg: %d, Cache-Control %q", w.Code, w.Header().Get("Cache-Control"))
	}
}

func TestEveryPageResponseAllowsOnlyItself(t *testing.T) {
	want := "default-src 'self'; base-uri 'self'; form-action 'self'; frame-ancestors 'self'"
	for name, files := range map[string]fs.FS{"built": builtFiles(t), "not built": nil} {
		h := Handler(fakeAPI, files)
		for _, path := range []string{"/", "/projects/1/servers", "/assets/index-abc123.js", "/assets/missing.js", "/favicon.svg"} {
			w := do(t, h, http.MethodGet, path, nil)
			if got := w.Header().Get("Content-Security-Policy"); got != want {
				t.Errorf("%s, GET %s: Content-Security-Policy %q", name, path, got)
			}
			if got := w.Header().Get("X-Content-Type-Options"); got != "nosniff" {
				t.Errorf("%s, GET %s: X-Content-Type-Options %q", name, path, got)
			}
		}
		// Every directive names 'self' and nothing else.
		for _, d := range strings.Split(want, "; ") {
			if f := strings.Fields(d); len(f) != 2 || f[1] != "'self'" {
				t.Errorf("directive %q allows more than 'self'", d)
			}
		}
	}
}

func TestMissingFilesAreNotThePage(t *testing.T) {
	h := Handler(fakeAPI, builtFiles(t))
	// A stale asset link must fail, not load the page as a script.
	for _, path := range []string{"/assets/index-old.js", "/assets/", "/assets", "/assets/sub", "/favicon.ico", "/robots.txt"} {
		w := do(t, h, http.MethodGet, path, nil)
		if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "<title>") {
			t.Errorf("GET %s: %d %q, want a plain 404", path, w.Code, w.Body.String())
		}
		if got := w.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("GET %s: Cache-Control %q", path, got)
		}
	}
}

func TestDotDotPathsDoNotLeaveTheBuiltFiles(t *testing.T) {
	h := Handler(fakeAPI, builtFiles(t))
	page := newPage(builtFiles(t))
	for _, target := range []string{
		"/../secret.txt", "/assets/../../secret.txt", "/%2e%2e/secret.txt", "/assets/..%2f..%2fsecret.txt",
		"/projects/../../secret.txt", "/./secret.txt", "//secret.txt", "/assets/./index-abc123.js",
		"/..", "/assets/..", "/projects/1/../../../secret.txt",
	} {
		for name, handler := range map[string]http.Handler{"program": h, "page alone": page} {
			w := do(t, handler, http.MethodGet, target, nil)
			if strings.Contains(w.Body.String(), secret) {
				t.Errorf("%s, GET %s served a file outside the built page", name, target)
			}
			if w.Code == http.StatusOK {
				t.Errorf("%s, GET %s: 200, want a 404 for a path that is not clean", name, target)
			}
		}
	}
}

func TestOnlyGetAndHead(t *testing.T) {
	h := Handler(fakeAPI, builtFiles(t))
	if w := do(t, h, http.MethodHead, "/projects/1/servers", nil); w.Code != http.StatusOK || w.Body.Len() != 0 {
		t.Errorf("HEAD: %d with %d bytes", w.Code, w.Body.Len())
	}
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		w := do(t, h, m, "/projects/1/servers", nil)
		if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET, HEAD" {
			t.Errorf("%s: %d, Allow %q", m, w.Code, w.Header().Get("Allow"))
		}
	}
}

// The same rule as the API's: a page on another site must not reach mangest
// by pointing its own name at 127.0.0.1.
func TestOnlyLoopbackCallers(t *testing.T) {
	h := Handler(fakeAPI, builtFiles(t))
	for _, hdr := range []map[string]string{
		{"Host": "evil.example:8080"},
		{"Host": "192.0.2.1"},
		{"Origin": "https://evil.example"},
		{"Origin": "::not a url"},
	} {
		if w := do(t, h, http.MethodGet, "/", hdr); w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "<title>") {
			t.Errorf("%v: %d %q, want a plain 404", hdr, w.Code, w.Body.String())
		}
	}
	for _, hdr := range []map[string]string{
		{"Host": "localhost:8080"}, {"Host": "[::1]:8080"}, {"Host": "127.0.0.1"},
		{"Origin": "http://localhost:8080"}, {"Origin": "http://127.0.0.1:5173"},
	} {
		if w := do(t, h, http.MethodGet, "/", hdr); !isPage(w) {
			t.Errorf("%v: %d, want the page", hdr, w.Code)
		}
	}
}

func TestWithoutTheBuiltPageEveryPagePathSaysHowToBuildIt(t *testing.T) {
	// Built() is nil in a build without the tag ui, as in this test binary.
	if Built() != nil {
		t.Skip("this test binary was built with the tag ui")
	}
	for name, files := range map[string]fs.FS{"nil": nil, "no index.html": fstest.MapFS{"assets/a.js": {Data: []byte("1")}}} {
		h := Handler(fakeAPI, files)
		for _, path := range []string{"/", "/projects/1/servers", "/assets/index-abc123.js"} {
			w := do(t, h, http.MethodGet, path, nil)
			body := w.Body.String()
			if w.Code != http.StatusOK || !strings.Contains(body, "not built") || !strings.Contains(body, "scripts/build.sh") {
				t.Errorf("%s, GET %s: %d %q", name, path, w.Code, body)
			}
			if w.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("%s, GET %s: Cache-Control %q", name, path, w.Header().Get("Cache-Control"))
			}
		}
		if w := do(t, h, http.MethodGet, "/api/health", nil); w.Body.String() != `{"status":"ok"}` {
			t.Errorf("%s: GET /api/health: %q", name, w.Body.String())
		}
	}
}

func TestHandlerWithOptionsRemoteAndPublicURL(t *testing.T) {
	proxy := HandlerWithOptions(fakeAPI, builtFiles(t), Options{PublicURL: "https://ops.example.test"})
	if w := do(t, proxy, http.MethodGet, "/", map[string]string{"Host": "ops.example.test", "Origin": "https://ops.example.test"}); !isPage(w) {
		t.Errorf("public host rejected: %d %q", w.Code, w.Body.String())
	}
	if w := do(t, proxy, http.MethodGet, "/", map[string]string{"Host": "evil.example.test"}); w.Code != http.StatusNotFound {
		t.Errorf("unlisted host accepted behind proxy: %d", w.Code)
	}

	remote := HandlerWithOptions(fakeAPI, builtFiles(t), Options{AllowRemote: true})
	if w := do(t, remote, http.MethodGet, "/", map[string]string{"Host": "10.20.30.40:8080", "Origin": "http://10.20.30.40:8080"}); !isPage(w) {
		t.Errorf("remote host rejected: %d %q", w.Code, w.Body.String())
	}
	if w := do(t, remote, http.MethodGet, "/", map[string]string{"Host": "10.20.30.40:8080", "Origin": "https://evil.example.test"}); w.Code != http.StatusNotFound {
		t.Errorf("cross-origin request accepted: %d", w.Code)
	}
}
