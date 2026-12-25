package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// getter fetches a path from the running program and returns the response
// with its whole body read.
type getter func(path string) (*http.Response, string)

// The program serves the web page beside the API. What a page path answers
// depends on the tag ui, so checkPagePath lives in web_ui_test.go (the page
// built into the binary) and web_noui_test.go (the page saying how to build
// it). Every /api path answers the API either way.
func TestServesThePageBesideTheAPI(t *testing.T) {
	addr, _, stop := startRun(t, []string{"--listen", "127.0.0.1:0", "--data", t.TempDir()})
	get := func(path string) (*http.Response, string) {
		t.Helper()
		resp, err := http.Get("http://" + addr + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		return resp, string(b)
	}

	for _, path := range []string{"/", "/projects/1/servers"} {
		resp, body := get(path)
		checkPagePath(t, path, resp, body, get)
		if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "default-src 'self'") {
			t.Errorf("GET %s: Content-Security-Policy %q", path, resp.Header.Get("Content-Security-Policy"))
		}
	}

	if h := getHealth(t, addr); h["version"] != version {
		t.Errorf("health version %v", h["version"])
	}
	resp, body := get("/api/nope")
	var e struct {
		Error struct{ Code string } `json:"error"`
	}
	if resp.StatusCode != http.StatusNotFound || json.Unmarshal([]byte(body), &e) != nil || e.Error.Code != "not_found" {
		t.Errorf("GET /api/nope: %d %q, want the API's JSON not_found", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("GET /api/nope: Content-Type %q, want JSON", ct)
	}
	if code := stop(); code != 0 {
		t.Errorf("exit status %d after stop, want 0", code)
	}
}
