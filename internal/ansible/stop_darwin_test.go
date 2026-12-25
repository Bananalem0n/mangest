//go:build darwin

package ansible

import (
	"testing"
	"time"
)

// On macOS a process whose parent exits as soon as it has started it is
// still found, by its parent's version, though no reading saw it under
// that parent and though it runs a new program once launchd holds it: here
// a shell, read while it sleeps, puts python in a session of its own in
// the background and exits at once. Elsewhere the table holds no such
// version, and such a process is not found.
func TestStopKillsAProcessWhoseParentExitedAtOnce(t *testing.T) {
	pid := stopStartingAProcess(t, `/bin/sh -c 'sleep 0.5; python3 -c "import os, sys, time
os.setsid()
open(sys.argv[1], \"w\").write(str(os.getpid()))
time.sleep(600)" "$0" &' "$started"
while [ ! -s "$started" ]; do sleep 0.01; done
`)
	if !processGone(pid, time.Second) {
		t.Errorf("the process %d whose parent exited at once is still running after Stop returned", pid)
	}
}
