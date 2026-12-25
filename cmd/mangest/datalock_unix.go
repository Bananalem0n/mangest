//go:build unix

package main

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// errDataInUse means another mangest holds the data folder.
var errDataInUse = errors.New("another mangest is using this data folder")

// lockDataDir creates the data folder dir if it is missing and takes it
// for this mangest alone, until the returned func is called. A second
// mangest on the same folder gets errDataInUse, before it reads or
// changes anything there: it would end the first one's runs as if mangest
// had restarted.
//
// The lock is flock on the folder itself, so no file is added to it. The
// system drops it when the folder is closed, however mangest exits, so a
// killed mangest leaves no lock behind. Go opens files close-on-exec, so
// Ansible and the other programs mangest starts do not hold it.
func lockDataDir(dir string) (unlock func() error, err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errDataInUse
		}
		return nil, fmt.Errorf("lock %s: %w", dir, err)
	}
	return f.Close, nil
}
