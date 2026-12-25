package ansible

import (
	"errors"
	"fmt"
	"syscall"
)

// bootID returns the id macOS gives the system's current start.
func bootID() (string, error) {
	id, err := syscall.Sysctl("kern.bootsessionuuid")
	if err != nil {
		return "", fmt.Errorf("read the system's start id: %w", err)
	}
	if id == "" {
		return "", errors.New("read the system's start id: it is empty")
	}
	return id, nil
}
