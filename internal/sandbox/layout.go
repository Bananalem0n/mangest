package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Unit owns the service-side descriptors. The parent stays 0700: only PID 1
// traverses it to bind the individually shared files into /work.
type Unit struct {
	manager *Systemd
	id      int64
	reader  *os.File
	ctx     context.Context
	cancel  context.CancelFunc
	out     io.Writer
}

func (m *Systemd) Prepare(id int64, dir string, spec Spec, out io.Writer) (*Unit, error) {
	return m.prepare(context.Background(), id, dir, spec, out)
}

func (m *Systemd) prepare(parent context.Context, id int64, dir string, spec Spec, out io.Writer) (*Unit, error) {
	if parent == nil {
		parent = context.Background()
	}
	if m == nil || m.Control == nil || m.GroupID < 0 || id <= 0 || !filepath.IsAbs(dir) || filepath.Base(dir) != fmt.Sprint(id) || out == nil {
		return nil, errSpec
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return nil, errSpec
	}
	data, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	if _, _, err := decodeSpec(data); err != nil {
		return nil, err
	}
	path := func(name string) string { return filepath.Join(dir, name) }
	for _, name := range []string{"artifacts", "src", "ro"} {
		info, err := os.Lstat(path(name))
		if err != nil || !info.IsDir() {
			return nil, errSpec
		}
	}
	if err := os.Mkdir(path(".secrets"), 0700); err != nil {
		return nil, err
	}
	if err := share(path("artifacts"), m.GroupID, os.ModeSetgid|0770); err != nil {
		return nil, err
	}
	if err := m.shareInputs(dir); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path("spec.json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		return nil, err
	}
	if err = share(path("spec.json"), m.GroupID, 0640); err != nil {
		return nil, err
	}
	r, err := openFIFO(path("out.fifo"), m.GroupID)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	return &Unit{manager: m, id: id, reader: r, ctx: ctx, cancel: cancel, out: out}, nil
}
func (m *Systemd) shareInputs(dir string) error {
	for _, name := range []string{"src", "ro"} {
		err := filepath.WalkDir(filepath.Join(dir, name), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return share(p, m.GroupID, 0750)
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() || !singleLink(info) {
				return errors.New("runner input must be a regular file with a single link")
			}
			mode := os.FileMode(0640)
			if info.Mode()&0111 != 0 {
				mode = 0750
			}
			return share(p, m.GroupID, mode)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func share(path string, gid int, mode os.FileMode) error {
	if err := os.Chown(path, -1, gid); err != nil {
		return err
	}
	return os.Chmod(path, mode)
}

func (u *Unit) Close() error { u.cancel(); return u.reader.Close() }

func (u *Unit) Stop(time.Duration) (bool, error) { u.cancel(); return true, nil }

func (u *Unit) Wait() (int, error) {
	done := make(chan struct{})
	copied := make(chan error, 1)
	go func() {
		err := u.drain(done)
		copied <- err
		if err != nil {
			u.cancel()
		}
	}()
	code := -1
	var err error
	if u.ctx.Err() == nil {
		code, err = u.manager.monitor(u.ctx, u.id)
		if errors.Is(err, context.Canceled) {
			err = nil
		}
		err = errors.Join(err, u.manager.Stop(u.id))
	}
	u.cancel()
	close(done)
	err = errors.Join(err, <-copied, u.reader.Close())
	if err != nil {
		return -1, err
	}
	return code, nil
}

// Named pipes aren't pollable on every supported test OS. Nonblocking
// reads also handle the gap before run-exec attaches and a missing writer.
func (u *Unit) drain(done <-chan struct{}) error {
	buf := make([]byte, 32768)
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	draining := false
	var deadline time.Time
	for {
		if !draining {
			select {
			case <-done:
				draining = true
				deadline = time.Now().Add(time.Second)
			default:
			}
		} else if time.Now().After(deadline) {
			return errors.New("runner output did not end")
		}
		n, err := readFIFO(u.reader, buf)
		if n > 0 {
			if _, e := u.out.Write(buf[:n]); e != nil {
				return e
			}
			continue
		}
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if !errors.Is(err, io.EOF) && !errors.Is(err, syscall.EAGAIN) {
			return err
		}
		if draining {
			return nil
		}
		select {
		case <-done:
		case <-tick.C:
		}
	}
}
