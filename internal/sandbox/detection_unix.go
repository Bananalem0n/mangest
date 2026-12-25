//go:build unix

package sandbox

import (
	"context"
	"crypto/rand"
	"fmt"
	"math/big"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

// DetectSystemd is called under the data lock with the same rendered unit
// as runner-unit. No configuration flag can provide the result of the probe.
func DetectSystemd(ctx context.Context, data, bin, expected string) (Capability, *Systemd) {
	unavailable := Detect()
	if runtime.GOOS != "linux" || os.Getuid() == 0 || os.Geteuid() == 0 || ctx.Err() != nil {
		return unavailable, nil
	}
	unavailable.Reason = "the runner installation does not match this server"
	canonical, err := filepath.EvalSymlinks(data)
	if err != nil || canonical != data || !filepath.IsAbs(data) || filepath.Dir(data) == "/" || strings.ContainsAny(data, "'\n\r") {
		return unavailable, nil
	}
	trusted := func() bool { return trustedInstallation(bin, expected) }
	if !trusted() {
		return unavailable, nil
	}
	unavailable.Reason = "the runner group is unavailable"
	group, err := user.LookupGroup("mangest-runs")
	if err != nil {
		return unavailable, nil
	}
	gid, err := strconv.Atoi(group.Gid)
	if err != nil || gid <= 0 {
		return unavailable, nil
	}
	unavailable.Reason = "the runner probe could not be prepared"
	base := &Systemd{GroupID: gid, Control: systemctl, lookup: accountExists}
	m := guardedManager(base, bin, trusted)
	// High random numeric instances have the same authorization as ordinary
	// runs. Exclusive directory creation, not probability, protects old runs.
	n, err := rand.Int(rand.Reader, big.NewInt(1<<60))
	if err != nil {
		return unavailable, nil
	}
	id := int64(1<<60) + n.Int64()
	if !base.verifiedPolicy(ctx, id, bin) {
		unavailable.Reason = "the loaded runner policy could not be verified"
		return unavailable, nil
	}
	if probeUnit(ctx, m, data, id) != nil || ctx.Err() != nil {
		unavailable.Reason = "the runner did not complete its isolation probe"
		return unavailable, nil
	}
	return Capability{Backend: "systemd", Available: true}, m
}

func trustedInstallation(bin, expected string) bool {
	if expected == "" || !trustedFile(unitTemplate) || !trustedFile(bin) {
		return false
	}
	raw, err := os.ReadFile(unitTemplate)
	return err == nil && string(raw) == expected
}

// A root-owned file in a replaceable directory isn't trusted. Reject links
// at every level, including a symlink to another deployment's binary.
func trustedFile(path string) bool {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	for p := path; ; p = filepath.Dir(p) {
		st, err := os.Lstat(p)
		if err != nil || st.Sys().(*syscall.Stat_t).Uid != 0 || st.Mode().Perm()&0022 != 0 {
			return false
		}
		if p == path && !st.Mode().IsRegular() || p != path && !st.IsDir() {
			return false
		}
		if p == "/" {
			return true
		}
	}
}

// Check each actual instance too: a numeric instance override need not
// affect the disposable probe. Never prevent a stop on policy drift.
func guardedManager(base *Systemd, bin string, trusted func() bool) *Systemd {
	m := *base
	m.Control = func(ctx context.Context, args ...string) (string, error) {
		if len(args) == 0 {
			return "", errProof
		}
		if args[0] != "start" {
			return base.Control(ctx, args...)
		}
		if len(args) != 2 {
			return "", errProof
		}
		var id int64
		if _, err := fmt.Sscanf(args[1], "mangest-run@%d.service", &id); err != nil || id <= 0 || args[1] != fmt.Sprintf("mangest-run@%d.service", id) {
			return "", errProof
		}
		if !trusted() || !base.verifiedPolicy(ctx, id, bin) {
			return "", errProof
		}
		result, err := base.Control(ctx, args...)
		if err == nil && (!base.verifiedPolicy(ctx, id, bin) || !trusted()) {
			return "", errProof
		}
		return result, err
	}
	return &m
}
