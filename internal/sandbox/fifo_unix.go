//go:build unix

package sandbox

import (
	"io"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func singleLink(info os.FileInfo) bool { return info.Sys().(*syscall.Stat_t).Nlink == 1 }

func openFIFO(path string, gid int) (*os.File, error) {
	if err := unix.Mkfifo(path, 0600); err != nil {
		return nil, err
	}
	if err := share(path, gid, 0620); err != nil {
		return nil, err
	}
	r, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	return r, nil
}

func readFIFO(f *os.File, b []byte) (int, error) {
	var n int
	var err error
	raw, e := f.SyscallConn()
	if e != nil {
		return 0, e
	}
	if e = raw.Control(func(fd uintptr) { n, err = unix.Read(int(fd), b) }); e != nil {
		return 0, e
	}
	if n == 0 && err == nil {
		return 0, io.EOF
	}
	return n, err
}
