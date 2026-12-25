//go:build linux

package ansible

import (
	"syscall"
	"unsafe"
)

// waitid's arguments, from linux/wait.h.
const (
	waitPID     = 1         // P_PID
	waitExitedF = 0x4       // WEXITED
	waitNoWait  = 0x1000000 // WNOWAIT
)

// waitExited waits for the process pid, a child of this program, to exit,
// and leaves it to be reaped: waitid with WNOWAIT reports the exit without
// collecting the process.
func waitExited(pid int) {
	var info [128]byte // siginfo_t
	for {
		_, _, errno := syscall.Syscall6(syscall.SYS_WAITID, waitPID, uintptr(pid),
			uintptr(unsafe.Pointer(&info[0])), waitExitedF|waitNoWait, 0, 0)
		switch errno {
		case 0:
			return
		case syscall.EINTR:
			continue
		default:
			waitExitedPoll(pid)
			return
		}
	}
}
