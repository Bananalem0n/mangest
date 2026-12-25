//go:build unix

package sandbox

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

// A localhost-only play with no repository, hooks or user inputs. The nonce
// exists only in the synthetic LoadCredential source. Require both output
// channels, not a successful exit (Ansible can succeed with no hosts).
const probePlay = `- hosts: localhost
  connection: local
  gather_facts: false
  tasks:
    - name: Verify private mounts and copy the synthetic marker
      ansible.builtin.raw: |
        set -eu
        awk -v home='%s' '$5==home {a=1} $5=="/etc/mangest" {b=1} END {exit !(a && b)}' /proc/self/mountinfo
        test ! -e '%s/.secrets/marker'
        umask 077
        creds=/run/credentials/mangest-run@%d.service
        if test -f "$creds/run_marker"; then
          cat "$creds/run_marker" > /work/artifacts/proof
        else
          cat "$creds/run/marker" > /work/artifacts/proof
        fi
        cat /work/artifacts/proof
      register: proof
    - ansible.builtin.debug:
        msg: "{{ proof.stdout }}"
`

var errProof = errors.New("runner verification failed")

type probeOutput struct{ buf bytes.Buffer }

func (o *probeOutput) Write(p []byte) (int, error) {
	if o.buf.Len()+len(p) > 64<<10 {
		return 0, errProof
	}
	return o.buf.Write(p)
}

func probeUnit(ctx context.Context, m *Systemd, data string, id int64) (err error) {
	runs := filepath.Join(data, "runs")
	if err = os.Mkdir(runs, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	info, err := os.Lstat(runs)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 || int(info.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
		return errProof
	}
	dir := filepath.Join(runs, strconv.FormatInt(id, 10))
	// Never reuse, stop or remove a pre-existing run, even on a collision.
	if err = os.Mkdir(dir, 0700); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	if err = m.Ready(ctx, id); err != nil {
		return err
	}
	for _, sub := range []string{"artifacts", "src", "ro"} {
		if err = os.Mkdir(filepath.Join(dir, sub), 0700); err != nil {
			return err
		}
	}
	for name, value := range map[string]string{
		"src/probe.yml":     fmt.Sprintf(probePlay, filepath.Dir(data), dir, id),
		"src/ansible.cfg":   "[defaults]\n",
		"ro/args.json":      "{}",
		"ro/inventory.json": `{"all":{"hosts":{"localhost":{"ansible_connection":"local"}}}}`,
	} {
		if err = os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
			return err
		}
	}
	var out probeOutput
	u, err := m.Prepare(id, dir, Spec{Playbook: "probe.yml", Config: true}, &out)
	if err != nil {
		return err
	}
	marker := rand.Text()
	if err = os.WriteFile(filepath.Join(dir, ".secrets", "marker"), []byte(marker), 0600); err != nil {
		return errors.Join(err, u.Close())
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	stop := context.AfterFunc(ctx, u.cancel)
	defer stop()
	code, err := u.Wait()
	if err != nil {
		return err
	}
	if code != 0 || ctx.Err() != nil || !bytes.Contains(out.buf.Bytes(), []byte(marker)) {
		return errProof
	}
	return checkProof(filepath.Join(dir, "artifacts", "proof"), marker, m.GroupID)
}

func checkProof(path, marker string, gid int) error {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !singleLink(info) || info.Mode().Perm() != 0660 {
		return errProof
	}
	st := info.Sys().(*syscall.Stat_t)
	if !dynamicID(int(st.Uid)) || int(st.Uid) == os.Geteuid() || int(st.Gid) != gid {
		return errProof
	}
	got, err := io.ReadAll(io.LimitReader(f, int64(len(marker)+1)))
	if err != nil || string(got) != marker {
		return errProof
	}
	return nil
}
