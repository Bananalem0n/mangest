//go:build linux

package sandbox

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// barrierPlay is the playbook both runs execute. Each raw script announces
// itself by creating artifacts/ready, then waits up to 20s for the test to
// create ro/release, which it does only after both ready files exist. Only
// the run_marker credential is read, with no fallback.
const barrierPlay = `- hosts: localhost
  connection: local
  gather_facts: false
  tasks:
    - name: Verify private mounts, then wait at the barrier and copy the marker
      ansible.builtin.raw: |
        set -eu
        awk -v home='%s' '$5==home {a=1} $5=="/etc/mangest" {b=1} END {exit !(a && b)}' /proc/self/mountinfo
        test ! -e '%s/.secrets/marker'
        umask 077
        touch /work/artifacts/ready
        waited=0
        while test ! -e /work/ro/release; do
          if test "$waited" -ge 200; then
            echo 'release never arrived' >&2
            exit 1
          fi
          waited=$((waited + 1))
          sleep 0.1
        done
        cat "/run/credentials/mangest-run@%d.service/run_marker" > /work/artifacts/proof
        cat /work/artifacts/proof
      register: proof
    - ansible.builtin.debug:
        msg: "{{ proof.stdout }}"
`

// barrierWait bounds how long a run waits for its peer. It must stay below the
// playbook's 20s release wait, or a late peer releases a run that already gave up.
const barrierWait = 15 * time.Second

// waitForReady blocks until both runs have created their ready files. Existence
// is the only check; the files are left in place. The wait ignores the start
// call's own 2s deadline, and it is bounded so a missing peer fails this run.
func waitForReady(dirs [2]string) error {
	ctx, cancel := context.WithTimeout(context.Background(), barrierWait)
	defer cancel()
	for _, dir := range dirs {
		path := filepath.Join(dir, "artifacts", "ready")
		for {
			_, err := os.Lstat(path)
			if err == nil {
				break
			}
			if !errors.Is(err, os.ErrNotExist) {
				return err
			}
			select {
			case <-ctx.Done():
				return errors.New("the other concurrent run never reached its barrier")
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	return nil
}

// gatedControl wraps systemctl for run self. After a successful start, systemd
// has already copied the credentials, so the source is removed at once. The
// source is also removed when the start failed, so no secret is left behind.
// Release is created only once both runs are in their playbooks, so the first
// release never happens while the peer is still unstarted.
func gatedControl(next func(context.Context, ...string) (string, error), dirs [2]string, self int) func(context.Context, ...string) (string, error) {
	return func(ctx context.Context, args ...string) (string, error) {
		out, err := next(ctx, args...)
		if len(args) == 0 || args[0] != "start" {
			return out, err
		}
		err = errors.Join(err, os.RemoveAll(filepath.Join(dirs[self], ".secrets")))
		if err != nil {
			return out, err
		}
		if err := waitForReady(dirs); err != nil {
			return out, err
		}
		return out, os.WriteFile(filepath.Join(dirs[self], "ro", "release"), nil, 0600)
	}
}

type receipt struct {
	dir, marker, out string
	code             int
	err              error
}

// receiptRun is probeUnit's sequence for one run: Prepare, write the marker
// into the credential source, then Wait. The gated control removes the source.
func receiptRun(m *Systemd, dir string, id int64, marker string) receipt {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out := &probeOutput{}
	r := receipt{dir: dir, marker: marker, code: -1}
	u, err := m.Prepare(id, dir, Spec{Playbook: "probe.yml", Config: true}, out)
	if err != nil {
		r.err = err
		return r
	}
	if err := os.WriteFile(filepath.Join(dir, ".secrets", "marker"), []byte(marker), 0600); err != nil {
		r.err = errors.Join(err, u.Close())
		return r
	}
	stop := context.AfterFunc(ctx, u.cancel)
	defer stop()
	r.code, r.err = u.Wait()
	r.out = out.buf.String()
	return r
}

// receiptSetup builds one run folder the way probeUnit does. Cleanup is
// registered as soon as the folder exists, so a failed run is still removed.
func receiptSetup(t *testing.T, m *Systemd, data string, id int64) string {
	t.Helper()
	dir := filepath.Join(data, "runs", strconv.FormatInt(id, 10))
	// Never reuse a pre-existing run: Mkdir fails on a collision.
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove run %d: %v", id, err)
		}
	})
	if err := m.Ready(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	// Registered after Ready, so a stale unit that Ready rejected is never stopped.
	// Cleanup runs in reverse, so the unit stops before its folder goes.
	t.Cleanup(func() {
		if err := m.Stop(id); err != nil {
			t.Errorf("stop run %d: %v", id, err)
		}
	})
	for _, sub := range []string{"artifacts", "src", "ro"} {
		if err := os.Mkdir(filepath.Join(dir, sub), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for name, value := range map[string]string{
		"src/probe.yml":     fmt.Sprintf(barrierPlay, filepath.Dir(data), dir, id),
		"src/ansible.cfg":   "[defaults]\n",
		"ro/args.json":      "{}",
		"ro/inventory.json": `{"all":{"hosts":{"localhost":{"ansible_connection":"local"}}}}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// Two real runs on the disposable systemd manager whose start jobs overlap.
// Each marker reaches its service only through systemd's copy of the source,
// which is deleted as soon as that run's start returns.
func TestIsolationConcurrentReceipts(t *testing.T) {
	if os.Getenv("MANGEST_TEST_RUNNER") != "systemd" {
		t.Skip("requires the disposable systemd runner fixture")
	}
	data := os.Getenv("MANGEST_TEST_DATA")
	if !filepath.IsAbs(data) || filepath.Clean(data) != data || data == "/" || os.Geteuid() == 0 {
		t.Fatal("use the unprivileged fixture account and absolute test DATA")
	}
	m, err := Installed(Capability{Backend: "systemd", Available: true})
	if err != nil || m == nil {
		t.Fatal("runner unavailable", err)
	}
	runs := filepath.Join(data, "runs")
	if err := os.Mkdir(runs, 0700); err != nil && !os.IsExist(err) {
		t.Fatal(err)
	}
	info, err := os.Lstat(runs)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 || int(info.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
		t.Fatal("runs folder is not private to the fixture account")
	}
	// Setup for both runs finishes before any start, so no goroutine outlives a failed setup.
	ids := [2]int64{7101, 7102}
	var dirs, markers [2]string
	for i, id := range ids {
		markers[i] = "synthetic-concurrent-" + strconv.Itoa(i) + "-" + rand.Text()
		dirs[i] = receiptSetup(t, m, data, id)
	}
	var results [2]receipt
	var wg sync.WaitGroup
	for i, id := range ids {
		rm := *m
		rm.Control = gatedControl(m.Control, dirs, i)
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = receiptRun(&rm, dirs[i], id, markers[i])
		}()
	}
	wg.Wait()
	checkReceipts(t, m, dirs, markers, results)
}

// checkReceipts asserts what each run must show after it has exited.
func checkReceipts(t *testing.T, m *Systemd, dirs, markers [2]string, results [2]receipt) {
	t.Helper()
	var uids [2]int
	for i, r := range results {
		if r.err != nil || r.code != 0 {
			t.Errorf("run %d: exit %d, error %v", i, r.code, r.err)
		}
		if _, err := os.Lstat(filepath.Join(dirs[i], ".secrets")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("run %d: the credential source is still there: %v", i, err)
		}
		proof := filepath.Join(dirs[i], "artifacts", "proof")
		// The artifact must be the service's own output, readable through the runner group.
		if err := checkProof(proof, markers[i], m.GroupID); err != nil {
			t.Errorf("run %d: artifact: %v", i, err)
		}
		uid, err := proofUID(proof)
		if err != nil || !dynamicID(uid) || uid == os.Geteuid() {
			t.Errorf("run %d: artifact owner %d is not a dynamic UID other than the test's: %v", i, uid, err)
		}
		uids[i] = uid
		if !strings.Contains(r.out, markers[i]) || strings.Contains(r.out, markers[1-i]) {
			t.Errorf("run %d printed the wrong marker", i)
		}
	}
	if uids[0] == uids[1] {
		t.Errorf("both runs ran as UID %d", uids[0])
	}
}

func proofUID(path string) (int, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return -1, err
	}
	return int(info.Sys().(*syscall.Stat_t).Uid), nil
}
