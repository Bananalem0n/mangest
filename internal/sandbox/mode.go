package sandbox

import "fmt"

// Mode is the --runner-isolation setting.
type Mode string

const (
	ModeOff      Mode = "off"
	ModeAuto     Mode = "auto"
	ModeRequired Mode = "required"
)

// ParseMode accepts the three values exactly as written.
func ParseMode(s string) (Mode, error) {
	switch m := Mode(s); m {
	case ModeOff, ModeAuto, ModeRequired:
		return m, nil
	}
	return "", fmt.Errorf("%q is not a runner isolation mode; use off, auto or required", s)
}

// Decision is what a run start does under a mode and a capability.
type Decision struct {
	// Use: the run goes inside the backend.
	Use bool
	// Refuse: nothing of the run may start.
	Refuse bool
	// Warn: the run starts unisolated, as mangest's own user.
	Warn   bool
	Reason string
}

// Decide applies the table of docs/api-isolation.md.
func Decide(mode Mode, c Capability) Decision {
	d := Decision{Reason: c.Reason}
	switch {
	case mode == ModeOff:
		d.Warn = true
	case c.Available:
		d.Use = true
	case mode == ModeRequired:
		d.Refuse = true
	default:
		d.Warn = true
	}
	return d
}
