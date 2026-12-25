package sandbox

import (
	"strings"
	"testing"
)

func TestParseMode(t *testing.T) {
	for in, want := range map[string]Mode{"off": ModeOff, "auto": ModeAuto, "required": ModeRequired} {
		if got, err := ParseMode(in); err != nil || got != want {
			t.Errorf("ParseMode(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "Auto", "OFF", " auto", "auto ", "yes", "require"} {
		_, err := ParseMode(in)
		if err == nil {
			t.Errorf("ParseMode(%q) gave no error", in)
			continue
		}
		for _, v := range []string{"off", "auto", "required"} {
			if !strings.Contains(err.Error(), v) {
				t.Errorf("ParseMode(%q) error %q does not name %q", in, err, v)
			}
		}
	}
}

func TestDecide(t *testing.T) {
	yes := Capability{Available: true, Backend: "systemd", Reason: "ready"}
	no := Capability{Backend: "systemd", Reason: "missing"}
	for _, c := range []struct {
		mode Mode
		cap  Capability
		want Decision
	}{
		{ModeOff, yes, Decision{Warn: true, Reason: "ready"}},
		{ModeOff, no, Decision{Warn: true, Reason: "missing"}},
		{ModeAuto, yes, Decision{Use: true, Reason: "ready"}},
		{ModeAuto, no, Decision{Warn: true, Reason: "missing"}},
		{ModeRequired, yes, Decision{Use: true, Reason: "ready"}},
		{ModeRequired, no, Decision{Refuse: true, Reason: "missing"}},
	} {
		if got := Decide(c.mode, c.cap); got != c.want {
			t.Errorf("Decide(%s, available=%v) = %+v, want %+v", c.mode, c.cap.Available, got, c.want)
		}
	}
}

// No enforcement probe is available yet, so no system may claim a boundary.
func TestDetectNeverAvailable(t *testing.T) {
	if c := Detect(); c.Available {
		t.Fatalf("Detect() = %+v, want not available", c)
	}
}
