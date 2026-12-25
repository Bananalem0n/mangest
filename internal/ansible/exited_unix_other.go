//go:build unix && !darwin && !linux

package ansible

// waitExited waits for the process pid, a child of this program, to exit,
// and leaves it to be reaped.
func waitExited(pid int) { waitExitedPoll(pid) }
