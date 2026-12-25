//go:build unix

package repos

import (
	"errors"
	"os/exec"
	"syscall"
)

// startAlone starts cmd in a session of its own, so it has no controlling
// terminal and neither git nor the ssh it starts can prompt on the one
// mangest was started from. When the command's context ends, the whole
// process group is killed: git starts ssh and helpers of its own, and
// killing git alone would leave them running.
func startAlone(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			// Everything in the group has already exited.
			return nil
		}
		return err
	}
}
