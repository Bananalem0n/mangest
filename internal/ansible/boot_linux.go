package ansible

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

// bootID returns the id Linux gives the system's current start.
func bootID() (string, error) {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", fmt.Errorf("read the system's start id: %w", err)
	}
	id := strings.TrimSpace(string(b))
	if id == "" {
		return "", errors.New("read the system's start id: it is empty")
	}
	return id, nil
}
