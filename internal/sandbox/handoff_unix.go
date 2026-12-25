//go:build unix

package sandbox

import (
	"errors"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// ExecStopPost runs as the original UID after the cgroup has stopped. A
// rename from private tmp preserves the old group despite the setgid root.
func handoffArtifacts(root string, gid int) error {
	if gid <= 0 {
		return errSpec
	}
	return handoffDir(unix.AT_FDCWD, root, gid)
}

func handoffDir(parent int, name string, gid int) error {
	fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	dir := os.NewFile(uintptr(fd), name)
	defer dir.Close()
	for {
		names, err := dir.Readdirnames(128)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, child := range names {
			if err := handoffEntry(fd, child, gid); err != nil {
				return err
			}
		}
	}
}

func handoffEntry(fd int, name string, gid int) error {
	const nofollow = unix.AT_SYMLINK_NOFOLLOW
	var st unix.Stat_t
	if err := unix.Fstatat(fd, name, &st, nofollow); err != nil {
		return err
	}
	mode := uint32(0660)
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFDIR:
		mode = 0770
	case unix.S_IFREG:
		if st.Nlink != 1 {
			return nil
		}
	default:
		return nil
	}
	if int(st.Uid) != os.Geteuid() {
		return errSpec
	}
	if err := unix.Fchownat(fd, name, -1, gid, nofollow); err != nil {
		return err
	}
	if err := unix.Fchmodat(fd, name, mode, nofollow); err != nil {
		return err
	}
	if st.Mode&unix.S_IFMT == unix.S_IFDIR {
		return handoffDir(fd, name, gid)
	}
	return nil
}
