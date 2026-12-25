package sandbox

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mangest/internal/ansible"
)

func TestReadStopAndNamespace(t *testing.T) {
	for _, failStop := range []bool{false, true} {
		data := t.TempDir()
		src := t.TempDir()
		if err := os.MkdirAll(filepath.Join(data, "runs", "1"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, "hosts.ini"), []byte("box ansible_connection=local"), 0600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var id string
		started, stopped := false, false
		m := &Systemd{GroupID: os.Getgid()}
		m.lookup = func(_ context.Context, db, name string) (bool, error) {
			if name != "mg-run-"+id {
				t.Fatal("identity mismatch", name, id)
			}
			return false, nil
		}
		m.Control = func(control context.Context, args ...string) (string, error) {
			name := args[len(args)-1]
			if id == "" {
				id = strings.TrimSuffix(strings.TrimPrefix(name, "mangest-run@"), ".service")
				if !strings.HasPrefix(id, "00") || len(id) < 3 || strings.Trim(id, "0123456789") != "" {
					t.Fatalf("expected independent numeric read namespace, got %q", id)
				}
			}
			if name != "mangest-run@"+id+".service" {
				t.Fatal("changed unit", name)
			}
			switch args[0] {
			case "show":
				if !started || stopped {
					return inactive, nil
				}
				<-control.Done()
				return "", control.Err()
			case "start":
				started = true
				cancel()
				return "", nil
			case "stop":
				stopped = true
				if failStop {
					return "", errors.New("stop denied")
				}
				return "", nil
			}
			return "", errors.New("unexpected action")
		}
		reads := Reads{DataDir: data, Manager: m}
		_, err := reads.Inventory(ctx, ansible.ListCall{Dir: src, File: "hosts.ini", Timeout: time.Second})
		if !stopped || !started || err == nil || errors.Is(err, ErrUnconfirmed) != failStop {
			t.Fatal(err, started, stopped)
		}
		if _, err := os.Stat(filepath.Join(data, "runs", id)); (err == nil) != failStop {
			t.Fatal("unexpected scratch state", err)
		}
		if _, err := os.Stat(filepath.Join(data, "runs", "1")); err != nil {
			t.Fatal("removed unrelated run", err)
		}
	}
}

func TestReadDeadlinePropagationAndStopPreservesErrUnconfirmed(t *testing.T) {
	t.Run("propagates parent deadline shorter than start cap", func(t *testing.T) {
		data := t.TempDir()
		src := t.TempDir()
		if err := os.WriteFile(filepath.Join(src, "hosts.ini"), []byte("box ansible_connection=local"), 0600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
		defer cancel()
		wantDL, _ := ctx.Deadline()
		var gotDL time.Time
		var hasDL bool
		m := &Systemd{
			GroupID: os.Getgid(),
			Control: func(control context.Context, args ...string) (string, error) {
				switch args[0] {
				case "show":
					return inactive, nil
				case "start":
					gotDL, hasDL = control.Deadline()
					return "", errors.New("probe")
				case "stop":
					return "", nil
				}
				return "", errors.New("unexpected action")
			},
		}
		reads := Reads{DataDir: data, Manager: m}
		_, _ = reads.Inventory(ctx, ansible.ListCall{Dir: src, File: "hosts.ini", Timeout: 30 * time.Second})
		if !hasDL || !gotDL.Equal(wantDL) {
			t.Fatalf("start deadline = (%v, %v), want (%v, true)", gotDL, hasDL, wantDL)
		}
	})

	t.Run("deadline expiry preserves Stop independent context and ErrUnconfirmed", func(t *testing.T) {
		data := t.TempDir()
		src := t.TempDir()
		if err := os.WriteFile(filepath.Join(src, "hosts.ini"), []byte("box ansible_connection=local"), 0600); err != nil {
			t.Fatal(err)
		}
		customCause := errors.New("budget expired")
		ctx, cancel := context.WithTimeoutCause(t.Context(), 40*time.Millisecond, customCause)
		defer cancel()
		var id string
		started, stopped, stopCtxAlive := false, false, false
		m := &Systemd{
			GroupID: os.Getgid(),
			Control: func(control context.Context, args ...string) (string, error) {
				if id == "" {
					id = strings.TrimSuffix(strings.TrimPrefix(args[len(args)-1], "mangest-run@"), ".service")
				}
				switch args[0] {
				case "show":
					if !started || stopped {
						return inactive, nil
					}
					<-control.Done()
					return "", control.Err()
				case "start":
					started = true
					return "", nil
				case "stop":
					stopped = true
					stopCtxAlive = control.Err() == nil
					return "", errors.New("stop denied")
				}
				return "", errors.New("unexpected action")
			},
		}
		reads := Reads{DataDir: data, Manager: m}
		_, err := reads.Inventory(ctx, ansible.ListCall{Dir: src, File: "hosts.ini", Timeout: time.Second})
		if !started || !stopped || !stopCtxAlive {
			t.Fatalf("started=%v stopped=%v stopCtxAlive=%v", started, stopped, stopCtxAlive)
		}
		if !errors.Is(err, customCause) || !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, ErrUnconfirmed) {
			t.Fatalf("err = %v, want customCause, DeadlineExceeded, and ErrUnconfirmed", err)
		}
		if _, statErr := os.Stat(filepath.Join(data, "runs", id)); statErr != nil {
			t.Fatalf("scratch removed despite ErrUnconfirmed: %v", statErr)
		}
	})
}

func TestPreparePreservesBackgroundContext(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "1")
	for _, sub := range []string{"src", "ro", "artifacts"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	m := &Systemd{
		GroupID: os.Getgid(),
		Control: func(context.Context, ...string) (string, error) { return inactive, nil },
	}
	var out bytes.Buffer
	u, err := m.Prepare(1, dir, Spec{Playbook: "p.yml"}, &out)
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()
	if _, hasDL := u.ctx.Deadline(); hasDL || u.ctx.Err() != nil {
		t.Fatalf("Prepare unit ctx hasDL=%v err=%v, want background", hasDL, u.ctx.Err())
	}
}
