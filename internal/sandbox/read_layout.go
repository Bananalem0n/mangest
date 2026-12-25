package sandbox

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
)

// Task instances use the canonical decimal form of a positive database ID.
// Leading zeroes keep both the mounts and the dynamic accounts disjoint.
func (r *Reads) scratch() (string, error) {
	root := filepath.Join(r.DataDir, "runs")
	if err := os.Mkdir(root, 0700); err != nil && !os.IsExist(err) {
		return "", err
	}
	st, err := os.Lstat(root)
	if err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return "", errSpec
	}
	return os.MkdirTemp(root, "00")
}

// Scope the numeric task lifecycle to one read instance. The ID on the
// wire must retain its leading zeroes, including during NSS checks and stop.
func (r *Reads) instance(name string) *Systemd {
	m := *r.Manager
	m.Control = func(ctx context.Context, args ...string) (string, error) {
		if len(args) == 0 || args[len(args)-1] != "mangest-run@1.service" {
			return "", errSpec
		}
		args[len(args)-1] = "mangest-run@" + name + ".service"
		return r.Manager.Control(ctx, args...)
	}
	if m.lookup != nil {
		m.lookup = func(ctx context.Context, db, account string) (bool, error) {
			if account != "mg-run-1" {
				return false, errSpec
			}
			return r.Manager.lookup(ctx, db, "mg-run-"+name)
		}
	}
	return &m
}

func (r *Reads) prepare(ctx context.Context, dir, src string, spec Spec, inputs func(ro, instance string) error, out io.Writer, key string) (*Unit, error) {
	instance := filepath.Base(dir)
	m := r.instance(instance)
	if key != "" {
		// Type=exec start returns once PID 1 has copied the credential.
		// Remove its source then, whatever the start's outcome, before the
		// unit is polled.
		secrets := filepath.Join(dir, ".secrets")
		control := m.Control
		m.Control = func(ctx context.Context, args ...string) (string, error) {
			result, err := control(ctx, args...)
			if len(args) > 0 && args[0] == "start" {
				err = errors.Join(err, os.RemoveAll(secrets))
			}
			return result, err
		}
	}
	// Prepare requires a canonical numeric task directory. Stage inside our
	// exclusive reservation, then publish only its children for PID 1.
	stage := filepath.Join(dir, "1")
	for _, d := range []string{stage, filepath.Join(stage, "ro"), filepath.Join(stage, "artifacts")} {
		if err := os.Mkdir(d, 0700); err != nil {
			return nil, err
		}
	}
	if src == "" {
		// An ssh check: no repository, configuration or plugins.
		if err := os.Mkdir(filepath.Join(stage, "src"), 0700); err != nil {
			return nil, err
		}
	} else if err := os.CopyFS(filepath.Join(stage, "src"), os.DirFS(src)); err != nil {
		return nil, err
	}
	if inputs != nil {
		if err := inputs(filepath.Join(stage, "ro"), instance); err != nil {
			return nil, err
		}
	}
	if err := m.Ready(ctx, 1); err != nil {
		return nil, err
	}
	unit, err := m.prepare(ctx, 1, stage, spec, out)
	if err != nil {
		return nil, err
	}
	if key != "" {
		// Prepare made .secrets fresh and private, after the inputs.
		if err := writeReadKey(filepath.Join(stage, ".secrets", readKeyName), key); err != nil {
			unit.Close()
			return nil, err
		}
	}
	for _, name := range []string{"src", "ro", ".secrets", "artifacts", "spec.json", "out.fifo"} {
		if err := os.Rename(filepath.Join(stage, name), filepath.Join(dir, name)); err != nil {
			unit.Close()
			return nil, err
		}
	}
	if err := context.Cause(ctx); err != nil {
		unit.Close()
		return nil, err
	}
	return unit, nil
}

func writeReadKey(path, key string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(key)
	return errors.Join(err, f.Close())
}
