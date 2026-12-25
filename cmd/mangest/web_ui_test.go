//go:build ui

package main

import (
	"io/fs"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"mangest/internal/web"
)

// scriptRef finds the bundle index.html loads. Vite names it
// /assets/index-<hash>.js.
var scriptRef = regexp.MustCompile(`<script type="module" crossorigin src="(/assets/[^"]+\.js)"`)

// checkPagePath: built with the tag ui (scripts/build.sh), the binary holds
// web/dist, so a page path answers its index.html, and the script that
// index.html names loads from the binary too.
func checkPagePath(t *testing.T, path string, resp *http.Response, body string, get getter) {
	t.Helper()
	index, err := fs.ReadFile(web.Built(), "index.html")
	if err != nil {
		t.Fatalf("the binary holds no index.html (%v); build the page with scripts/build.sh first", err)
	}
	if !strings.Contains(string(index), `<div id="root">`) {
		t.Fatalf("the embedded index.html is not the page built from web/: %q", index)
	}
	if resp.StatusCode != http.StatusOK || body != string(index) {
		t.Fatalf("GET %s: %d %q, want the embedded index.html", path, resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Errorf("GET %s: Content-Type %q, want HTML", path, ct)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("GET %s: Cache-Control %q, want no-store", path, cc)
	}

	m := scriptRef.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("GET %s: no /assets/ script in %q", path, body)
	}
	aresp, abody := get(m[1])
	if aresp.StatusCode != http.StatusOK || abody == "" {
		t.Fatalf("GET %s: %d with %d bytes, want the script", m[1], aresp.StatusCode, len(abody))
	}
	if ct := aresp.Header.Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Errorf("GET %s: Content-Type %q, want JavaScript", m[1], ct)
	}
	if cc := aresp.Header.Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Errorf("GET %s: Cache-Control %q, want it kept", m[1], cc)
	}
}
