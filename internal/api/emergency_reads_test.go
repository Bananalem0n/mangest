package api

import (
	"bytes"
	"net/http"
	"testing"
)

// TestEmergencyStopReads keeps the stop boundary explicit: connection-backed
// reads refuse while cached project data remains available, and release opens
// the connection path again.
func TestEmergencyStopReads(t *testing.T) {
	a := newInventoryAPI(t, map[string]string{"hosts.ini": "localhost ansible_connection=local\n"})
	if got := call(t, a.ts, "POST", "/api/projects/1/emergency-stop", `{"reason":"maintenance"}`); got.status != http.StatusOK {
		t.Fatalf("engage status = %d: %s", got.status, got.body)
	}

	stopped := call(t, a.ts, "POST", "/api/projects/1/servers/1/test", `{}`)
	if stopped.status != http.StatusConflict || !bytes.Contains(stopped.body, []byte(`"project_stopped"`)) {
		t.Fatalf("stopped test = %d: %s", stopped.status, stopped.body)
	}
	cached := call(t, a.ts, "GET", "/api/projects/1/servers", "")
	if cached.status != http.StatusOK || !bytes.Contains(cached.body, []byte(`"servers"`)) {
		t.Fatalf("cached server read = %d: %s", cached.status, cached.body)
	}
	for _, path := range []string{"/api/projects/1/servers/1/facts", "/api/projects/1/inventory-sources/1/read"} {
		got := call(t, a.ts, "POST", path, `{}`)
		if got.status != http.StatusConflict || !bytes.Contains(got.body, []byte(`"project_stopped"`)) {
			t.Fatalf("stopped %s = %d: %s", path, got.status, got.body)
		}
	}

	if got := call(t, a.ts, "POST", "/api/projects/1/emergency-stop/release", `{"reason":"safe","revision":1}`); got.status != http.StatusOK {
		t.Fatalf("release status = %d: %s", got.status, got.body)
	}
	if got := call(t, a.ts, "POST", "/api/projects/1/inventory-sources/1/read", `{}`); got.status != http.StatusNotFound {
		t.Fatalf("expected normal source lookup after release, got %d: %s", got.status, got.body)
	}
}
