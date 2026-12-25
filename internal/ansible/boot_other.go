//go:build !darwin && !linux

package ansible

import "errors"

// bootID returns errors.ErrUnsupported: mangest reads no id of the
// system's start here, so it cannot tell a process from one that ran
// before the system started again, and identifies none (see Identity).
func bootID() (string, error) { return "", errors.ErrUnsupported }
