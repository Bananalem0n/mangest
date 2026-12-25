package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"
)

// systemd also accepts static accounts with DynamicUser=yes. Check both
// namespaces before handoff, even for static IDs in the allocation range.
func checkIdentity(ctx context.Context, id int64, lookup func(context.Context, string, string) (bool, error)) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	name := fmt.Sprintf("mg-run-%d", id)
	for _, db := range []string{"passwd", "group"} {
		exists, err := lookup(ctx, db, name)
		if err != nil {
			return fmt.Errorf("check runner %s: %w", db, err)
		}
		if exists {
			return errors.New("runner identity already exists")
		}
	}
	return nil
}

// Use the manager host's NSS configuration even in a static Go build.
func accountExists(ctx context.Context, db, name string) (bool, error) {
	c := exec.CommandContext(ctx, "/usr/bin/getent", db, name)
	c.Env = []string{"PATH=/usr/bin:/bin", "LANG=C"}
	err := c.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 2 {
		return false, nil
	}
	return err == nil, err
}

func dynamicID(uid int) bool { return uid >= 61184 && uid <= 65519 }
