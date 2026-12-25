package sandbox

import (
	"bytes"
	"io"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// Both unit commands must use the same dynamic identity. These checks do not prove
// isolation; a startup probe must independently verify the installed policy.
func checkUnit() error {
	wd, err := os.Getwd()
	if err != nil || wd != "/work/src" || !dynamicID(os.Geteuid()) || os.Getegid() != os.Geteuid() || !invocation.MatchString(os.Getenv("INVOCATION_ID")) {
		return errSpec
	}
	status, err := os.ReadFile("/proc/self/status")
	if err != nil || !bytes.Contains(status, []byte("\nNoNewPrivs:\t1\n")) {
		return errSpec
	}
	for _, path := range []string{"/work/src", "/work/ro", "/work/spec.json"} {
		var stat unix.Statfs_t
		if unix.Statfs(path, &stat) != nil || stat.Flags&unix.ST_RDONLY == 0 {
			return errSpec
		}
	}
	return nil
}

func RunArtifacts() error {
	if err := checkUnit(); err != nil {
		return err
	}
	st, err := os.Lstat("/work/artifacts")
	if err != nil || !st.IsDir() || st.Mode()&os.ModeSetgid == 0 || st.Mode().Perm() != 0770 {
		return errSpec
	}
	// The service owns the bind root and selected the shared group at Prepare.
	return handoffArtifacts("/work/artifacts", int(st.Sys().(*syscall.Stat_t).Gid))
}

func Exec() error {
	if err := checkUnit(); err != nil {
		return err
	}
	f, err := os.OpenFile("/work/spec.json", os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0640 || info.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid()) {
		return errSpec
	}
	b, err := io.ReadAll(io.LimitReader(f, maxSpec+1))
	if err != nil {
		return err
	}
	argv, env, err := decodeSpec(b)
	if err != nil {
		return err
	}
	for _, dir := range []string{"/tmp/home", "/tmp/ansible"} {
		if err := os.Mkdir(dir, 0700); err != nil {
			return err
		}
	}
	// Open after mount setup. Never let systemd create a regular output file
	// in the host namespace or send unfiltered output to the journal.
	fd, err := unix.Open("/work/out.fifo", unix.O_WRONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFIFO {
		return errSpec
	}
	if err := unix.SetNonblock(fd, false); err != nil {
		return err
	}
	for _, n := range []int{1, 2} {
		if err := unix.Dup3(fd, n, 0); err != nil {
			return err
		}
	}
	return syscall.Exec(argv[0], argv, env)
}
