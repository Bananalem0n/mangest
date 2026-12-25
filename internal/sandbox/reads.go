package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"mangest/internal/ansible"
)

var ErrReadIsolation = errors.New("repository read could not use the isolated runner")
var ErrReadCredentials = fmt.Errorf("%w: only local checks without keys, stored credentials or privilege escalation, and ssh checks with a stored key and a confirmed host key, are supported", ErrReadIsolation)

type Reads struct {
	DataDir string
	Manager *Systemd
}

// Select before exporting repository data. A configured but broken manager
// is a failure even in auto; only an absent backend permits a direct auto read.
func (r *Reads) Select(mode Mode) (*Reads, error) {
	switch mode {
	case ModeOff:
		return nil, nil
	case ModeAuto, "":
		if r == nil {
			return nil, nil
		}
	case ModeRequired:
	default:
		return nil, ErrReadIsolation
	}
	if r == nil || r.Manager == nil || r.Manager.Control == nil || r.Manager.GroupID < 0 || !filepath.IsAbs(r.DataDir) {
		return nil, ErrReadIsolation
	}
	return r, nil
}

func (r *Reads) Inventory(ctx context.Context, c ansible.ListCall) ([]ansible.ListedHost, error) {
	if c.VaultFile != "" {
		return nil, ErrReadCredentials
	}
	if err := ansible.CheckUnitInventory(c); err != nil {
		return nil, err
	}
	spec := Spec{Read: &readSpec{Op: "inventory", File: c.File}, Config: c.Config != ""}
	out, code, err := r.run(ctx, c.Timeout, c.Dir, spec, func(ro, _ string) error {
		if err := os.Mkdir(filepath.Join(ro, "none"), 0700); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(ro, "no-vault"), []byte("mangest-reads-no-vault\n"), 0600)
	}, "")
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, &ansible.ListError{Kind: ansible.ListFailed}
	}
	return ansible.ParseUnitInventory(out)
}

func (r *Reads) Targets(ctx context.Context, c ansible.ListHostsCall, file, other string, generated []byte) ([]ansible.PlayHosts, error) {
	spec := Spec{Read: &readSpec{Op: "targets", File: file, Other: other != "", Play: c.Playbook}, Config: c.Config != ""}
	out, code, err := r.run(ctx, c.Timeout, c.Dir, spec, func(ro, _ string) error {
		if other != "" {
			return os.CopyFS(filepath.Join(ro, "other"), os.DirFS(other))
		}
		if generated != nil {
			return os.WriteFile(filepath.Join(ro, "inventory.json"), generated, 0600)
		}
		return nil
	}, "")
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, &ansible.ListHostsError{Output: "The runner could not list this playbook's hosts."}
	}
	plays, err := ansible.ParseListHosts(string(out))
	if err != nil || len(plays) == 0 {
		return nil, &ansible.ListHostsError{Output: "The runner returned no readable host list."}
	}
	return plays, nil
}

func (r *Reads) Module(ctx context.Context, c ansible.ModuleCall) (ansible.ModuleResult, error) {
	res := ansible.ModuleResult{ExitCode: -1}
	f := c.File
	if f == nil || c.Host.Connection != ansible.ConnectionLocal || c.Host.KeyFile != "" || f.KeyFile != "" || c.Become || c.BecomePasswordFile != "" {
		return res, ErrReadCredentials
	}
	var op string
	switch {
	case c.Module == "ansible.builtin.ping" && c.Args == "":
		op = "ping"
	case c.Module == "ansible.builtin.setup" && c.Args == ansible.SetupArgs:
		op = "setup"
	default:
		return res, ErrReadIsolation
	}
	spec := Spec{Read: &readSpec{Op: op, File: f.Path, Overlay: f.User != ""}, Config: f.Config != ""}
	out, code, err := r.run(ctx, 0, f.Dir, spec, func(ro, _ string) error {
		hosts := []string{c.Host.Name}
		if err := ansible.WriteLimit(filepath.Join(ro, "limit"), hosts); err != nil {
			return err
		}
		if f.User == "" {
			return nil
		}
		if err := ansible.WriteOverlay(filepath.Join(ro, "overlay.yml"), hosts, f.User, ""); err != nil {
			return err
		}
		return ansible.WriteSettings(filepath.Join(ro, "settings.json"), f.User, "")
	}, "")
	if err != nil {
		return res, err
	}
	res.ExitCode = code
	res.Host = ansible.ParseUnitModule(out, c.Host.Name)
	if code != 0 && res.Host != nil {
		res.Host.Failed = true
	}
	return res, nil
}

// SSHKeyscan probes address and port for SSH host keys in a credential-free,
// checkout-free read unit. Only valid key lines are returned; raw output is
// never exposed.
func (r *Reads) SSHKeyscan(ctx context.Context, address string, port int) ([]string, error) {
	if !validKeyscanHost(address) || port < 1 || port > 65535 {
		return nil, ErrReadIsolation
	}
	out, code, err := r.run(ctx, 15*time.Second, "", Spec{Read: &readSpec{Op: "ssh_keyscan", Host: address, Port: port}}, nil, "")
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("%w: host key scan exited with status %d", ErrReadIsolation, code)
	}
	wantHost := address
	if port != 22 {
		wantHost = fmt.Sprintf("[%s]:%d", address, port)
	}
	var lines []string
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		if line, ok := parseKeyscanLine(sc.Text(), wantHost); ok {
			lines = append(lines, line)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, ErrReadIsolation
	}
	return lines, nil
}

func parseKeyscanLine(line, wantHost string) (string, bool) {
	fields := strings.Fields(line)
	if len(fields) < 3 || strings.HasPrefix(fields[0], "#") || strings.HasPrefix(fields[0], "@") || fields[0] != wantHost {
		return "", false
	}
	if !readKeyType.MatchString(fields[1]) {
		return "", false
	}
	blob, err := base64.StdEncoding.DecodeString(fields[2])
	if err != nil || len(blob) == 0 {
		return "", false
	}
	return fields[0] + " " + fields[1] + " " + fields[2], true
}

var errReadLimit = errors.New("repository read exceeded output limit")

type readOutput struct {
	buf   bytes.Buffer
	limit int
}

func (b *readOutput) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.buf.Len() {
		return 0, errReadLimit
	}
	return b.buf.Write(p)
}

// run runs spec in a fresh scratch instance. inputs writes the read-only
// inputs, given the instance's name. key is the private key of an ssh
// check, and only of one: it reaches the unit through LoadCredential, and
// its source file is gone once the unit starts, and in any case on return.
// An ssh check never sees a repository: src is "".
func (r *Reads) run(ctx context.Context, timeout time.Duration, src string, spec Spec, inputs func(ro, instance string) error, key string) (out []byte, code int, err error) {
	if spec.Read == nil {
		return nil, -1, errors.Join(ErrReadIsolation, errSpec)
	}
	ssh := sshOps[spec.Read.Op]
	keyscan := spec.Read.Op == "ssh_keyscan"
	if spec.Read.Instance != "" || ssh != (key != "") || (ssh || keyscan) != (src == "") {
		return nil, -1, errors.Join(ErrReadIsolation, errSpec)
	}
	if timeout <= 0 || timeout > 30*time.Second {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := context.Cause(ctx); err != nil {
		return nil, -1, err
	}
	dir, err := r.scratch()
	if err != nil {
		return nil, -1, errors.Join(ErrReadIsolation, err)
	}
	defer func() {
		if !errors.Is(err, ErrUnconfirmed) {
			if e := os.RemoveAll(dir); e != nil {
				err = errors.Join(ErrReadIsolation, err, e)
			}
		}
	}()
	// Runs first. Even when the stop is not confirmed and the rest of the
	// scratch stays, no credential source does.
	defer func() {
		for _, p := range []string{filepath.Join(dir, ".secrets"), filepath.Join(dir, "1", ".secrets")} {
			if e := os.RemoveAll(p); e != nil {
				err = errors.Join(ErrReadIsolation, err, e)
			}
		}
	}()
	if ssh {
		read := *spec.Read
		read.Instance = filepath.Base(dir)
		spec.Read = &read
	}
	output := &readOutput{limit: 1 << 20}
	if spec.Read.Op == "inventory" {
		output.limit = 64 << 20
	}
	unit, err := r.prepare(ctx, dir, src, spec, inputs, output, key)
	if err != nil {
		if cause := context.Cause(ctx); cause != nil && errors.Is(err, ctx.Err()) {
			return nil, -1, errors.Join(cause, err)
		}
		return nil, -1, errors.Join(ErrReadIsolation, err)
	}
	code, err = unit.Wait()
	if err != nil {
		if cause := context.Cause(ctx); cause != nil && errors.Is(err, ctx.Err()) {
			return nil, -1, errors.Join(cause, err)
		}
		return nil, -1, errors.Join(ErrReadIsolation, err)
	}
	if cause := context.Cause(ctx); cause != nil {
		return nil, -1, cause
	}
	if code < 0 {
		return nil, -1, ErrReadIsolation
	}
	return output.buf.Bytes(), code, nil
}
