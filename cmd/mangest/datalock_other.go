//go:build !unix

package main

import (
	"errors"
	"os"
)

// errDataInUse means another mangest holds the data folder.
var errDataInUse = errors.New("another mangest is using this data folder")

// lockDataDir creates the data folder dir if it is missing. Systems
// without flock get no lock: mangest's first slice runs on macOS and
// Linux.
func lockDataDir(dir string) (unlock func() error, err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return func() error { return nil }, nil
}
