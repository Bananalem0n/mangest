package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"testing"

	"mangest/internal/sandbox"
)

func TestHealthReportsRunnerIsolation(t *testing.T) {
	no := sandbox.Capability{Backend: "systemd", Reason: "the systemd runner is not part of this version of mangest"}
	for _, mode := range []sandbox.Mode{sandbox.ModeOff, sandbox.ModeAuto, sandbox.ModeRequired} {
		t.Run(string(mode), func(t *testing.T) {
			s := New(Config{Version: "9.9.9-test", Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
				RunnerIsolation: NewRunnerIsolation(mode, no)})
			ts := httptest.NewServer(s)
			defer ts.Close()
			_, raw := getHealth(t, ts.URL)
			var got map[string]any
			if err := json.Unmarshal(raw["runner_isolation"], &got); err != nil {
				t.Fatalf("runner_isolation %s: %v", raw["runner_isolation"], err)
			}
			want := map[string]any{"mode": string(mode), "backend": "systemd", "available": false, "isolated": false, "reason": no.Reason}
			if len(got) != len(want) {
				t.Errorf("runner_isolation %v, want %v", got, want)
			}
			for k, v := range want {
				if got[k] != v {
					t.Errorf("runner_isolation.%s = %v, want %v", k, got[k], v)
				}
			}
		})
	}
	// isolated is the decision's Use, not the capability alone.
	yes := sandbox.Capability{Available: true, Backend: "systemd"}
	if r := NewRunnerIsolation(sandbox.ModeOff, yes); r.Isolated {
		t.Error("off with a backend reports isolated")
	}
	if r := NewRunnerIsolation(sandbox.ModeAuto, yes); !r.Isolated || !r.Available {
		t.Errorf("auto with a backend: %+v", r)
	}
}
