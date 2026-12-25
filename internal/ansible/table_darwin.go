//go:build darwin

package ansible

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"syscall"
	"unsafe"
)

// The call, numbers and layouts below are macOS's proc_info, from
// <sys/proc_info.h>, which libproc wraps.
const (
	procInfoListPids         = 1  // PROC_INFO_CALL_LISTPIDS
	procInfoPidInfo          = 2  // PROC_INFO_CALL_PIDINFO
	procAllPids              = 1  // PROC_ALL_PIDS
	procPidBSDInfoWithUniqID = 18 // PROC_PIDT_BSDINFOWITHUNIQID

	// struct proc_bsdinfo, and struct proc_uniqidentifierinfo after it:
	// p_uuid, p_uniqueid, p_puniqueid, p_idversion, p_orig_ppidversion.
	bsdInfoSize    = 136
	uniqIDInfoSize = 56
)

// exactStart is true: see processTable.
const exactStart = true

// processTable lists the processes on this machine from the kernel's
// process information: what ps shows, and no more. Each process has the
// unique id and version macOS gives it, and those of the process that
// started it (see proc). A process that has exited but is not yet reaped
// has no information left and is not listed: it runs nothing and cannot be
// killed.
//
// The start time is the one macOS noted when the process started, to the
// microsecond: it is not worked out again from the clock, and running a
// new program does not change it (measured on macOS 26).
func processTable() ([]proc, error) {
	pids, err := listPids()
	if err != nil {
		return nil, fmt.Errorf("read the process table: %w", err)
	}
	table := make([]proc, 0, len(pids))
	for _, pid := range pids {
		if pid <= 0 {
			continue
		}
		p, err := readProc(int(pid))
		if err != nil {
			// It has exited since it was listed, or it may not be read.
			// A caller that must know which checks again (checkedTable).
			continue
		}
		table = append(table, p)
	}
	return table, nil
}

// procOf reads the process pid as processTable would list it. It returns
// ErrExited when there is no such process, or it has exited.
func procOf(pid int) (proc, error) {
	p, err := readProc(pid)
	if errors.Is(err, syscall.ESRCH) {
		return proc{}, ErrExited
	}
	return p, err
}

// readProc is pidInfo, but in tests.
var readProc = pidInfo

// childrenOf is nil: macOS finds a process whose parent exited by that
// parent's unique id and version (tracker.update), so Stop needs no list
// of children here.
var childrenOf func(pid int) []int

// listPids lists the pids of the processes on this machine.
func listPids() ([]int32, error) {
	for n := 4096; n <= 1<<20; n *= 2 {
		buf := make([]int32, n)
		r, _, errno := syscall.Syscall6(syscall.SYS_PROC_INFO, procInfoListPids, procAllPids, 0, 0,
			uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)*4))
		if errno != 0 {
			return nil, fmt.Errorf("list processes: %w", errno)
		}
		if got := int(r) / 4; got < n {
			return buf[:got], nil
		}
	}
	return nil, errors.New("list processes: too many processes")
}

// pidInfo reads what processTable keeps of the process pid.
func pidInfo(pid int) (proc, error) {
	var b [bsdInfoSize + uniqIDInfoSize]byte
	r, _, errno := syscall.Syscall6(syscall.SYS_PROC_INFO, procInfoPidInfo, uintptr(pid), procPidBSDInfoWithUniqID, 0,
		uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)))
	if errno != 0 {
		return proc{}, errno
	}
	if int(r) != len(b) {
		return proc{}, fmt.Errorf("process %d: %d bytes of information, want %d", pid, r, len(b))
	}
	return parsePidInfo(b[:])
}

// parsePidInfo reads a struct proc_bsdinfo followed by a struct
// proc_uniqidentifierinfo.
func parsePidInfo(b []byte) (proc, error) {
	if len(b) != bsdInfoSize+uniqIDInfoSize {
		return proc{}, fmt.Errorf("process information of %d bytes, want %d", len(b), bsdInfoSize+uniqIDInfoSize)
	}
	ne := binary.NativeEndian
	comm := b[48:64]
	if i := bytes.IndexByte(comm, 0); i >= 0 {
		comm = comm[:i]
	}
	p := proc{
		pid:           int(ne.Uint32(b[12:])),
		ppid:          int(ne.Uint32(b[16:])),
		pgid:          int(ne.Uint32(b[100:])),
		started:       fmt.Sprintf("%d.%06d", ne.Uint64(b[120:]), ne.Uint64(b[128:])),
		command:       string(comm),
		id:            ne.Uint64(b[bsdInfoSize+16:]),
		parent:        ne.Uint64(b[bsdInfoSize+24:]),
		version:       ne.Uint32(b[bsdInfoSize+32:]),
		parentVersion: ne.Uint32(b[bsdInfoSize+36:]),
	}
	if p.id == 0 {
		return proc{}, fmt.Errorf("process %d has no unique id", p.pid)
	}
	return p, nil
}
