// Package sandbox reports whether the supported per-run OS boundary is usable.
package sandbox

import (
	"fmt"
	"os/exec"
	"runtime"
)

// Capability describes the boundary available to a run. A missing capability
// must be treated as refusal by callers that require isolation.
type Capability struct {
	Available bool
	Backend   string
	Reason    string
}

// Detect has no data or executable binding and cannot authorize a run.
// Server startup uses DetectSystemd. macOS sandbox-exec exists on current
// systems, but its profile policy is application-specific; claiming isolation
// without a generated policy would be unsafe.
func Detect() Capability {
	if runtime.GOOS == "darwin" {
		if _, err := exec.LookPath("sandbox-exec"); err != nil {
			return Capability{Reason: "macOS sandbox-exec is unavailable"}
		}
		return Capability{Backend: "macOS sandbox-exec", Reason: "policy generation is not implemented"}
	}
	if runtime.GOOS == "linux" {
		// Never enable on the basis of a binary, unit file or polkit rule alone.
		return Capability{Backend: "systemd", Reason: "systemd runner enforcement has not been verified"}
	}
	return Capability{Reason: fmt.Sprintf("no supported sandbox backend for %s", runtime.GOOS)}
}
