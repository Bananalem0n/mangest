//go:build darwin

package ansible

import (
	"errors"
	"syscall"
)

// waitExited waits for the process pid, a child of this program, to exit,
// and leaves it to be reaped. The kernel reports the exit through kqueue
// while the process is still a zombie (measured on macOS 26).
func waitExited(pid int) {
	kq, err := syscall.Kqueue()
	if err != nil {
		waitExitedPoll(pid)
		return
	}
	defer syscall.Close(kq)
	change := syscall.Kevent_t{Ident: uint64(pid), Filter: syscall.EVFILT_PROC,
		Flags: syscall.EV_ADD | syscall.EV_ONESHOT, Fflags: syscall.NOTE_EXIT}
	events := make([]syscall.Kevent_t, 1)
	for {
		n, err := syscall.Kevent(kq, []syscall.Kevent_t{change}, events, nil)
		switch {
		case errors.Is(err, syscall.EINTR):
			continue
		case errors.Is(err, syscall.ESRCH):
			return
		case err != nil:
			waitExitedPoll(pid)
			return
		case n == 1 && events[0].Flags&syscall.EV_ERROR != 0:
			// ESRCH here means the process had already exited when it
			// was added: a zombie cannot be watched.
			if syscall.Errno(events[0].Data) != syscall.ESRCH {
				waitExitedPoll(pid)
			}
			return
		case n == 1:
			return
		}
	}
}
