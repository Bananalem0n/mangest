//go:build !ui

package main

import (
	"net/http"
	"strings"
	"testing"
)

// checkPagePath: built without the tag ui, the binary holds no page, so a
// page path answers one plain page naming the script that builds it.
func checkPagePath(t *testing.T, path string, resp *http.Response, body string, _ getter) {
	t.Helper()
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "scripts/build.sh") {
		t.Errorf("GET %s: %d %q, want the page saying how to build it", path, resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("GET %s: Content-Type %q, want plain text", path, ct)
	}
}
