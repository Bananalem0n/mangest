//go:build unix

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A signal that arrives while health is running git --version stops that
// probe and its children, starts no Ansible probe, answers the open request,
// and exits 0.
func TestProcessSignalDuringVersionProbe(t *testing.T) {
	for name, sig := range map[string]os.Signal{"SIGINT": os.Interrupt, "SIGTERM": syscall.SIGTERM} {
		t.Run(name, func(t *testing.T) {
			bin, marks := t.TempDir(), t.TempDir()
			scripts := map[string]string{
				"git":              fmt.Sprintf("#!/bin/sh\n/bin/sleep 60 &\necho \"$$ $!\" > %q\nwait\n", filepath.Join(marks, "git")),
				"ansible":          fmt.Sprintf("#!/bin/sh\necho $$ > %q\nexec /bin/sleep 60\n", filepath.Join(marks, "ansible")),
				"ansible-playbook": "#!/bin/sh\necho 'ansible-playbook [core 7.0.1]'\n",
			}
			for tool, script := range scripts {
				if err := os.WriteFile(filepath.Join(bin, tool), []byte(script), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			t.Cleanup(func() { killIfFailed(t, marks) })
			var env []string
			for _, kv := range os.Environ() {
				if !strings.HasPrefix(kv, "PATH=") {
					env = append(env, kv)
				}
			}
			p := startProcess(t, append(env, "PATH="+bin), "--listen", "127.0.0.1:0", "--data", t.TempDir())
			addr := p.listening(t)

			type answer struct {
				status int
				code   string
				err    error
			}
			got := make(chan answer, 1)
			go func() {
				resp, err := http.Get("http://" + addr + "/api/health")
				if err != nil {
					got <- answer{err: err}
					return
				}
				defer resp.Body.Close()
				var body struct {
					Error struct {
						Code string `json:"code"`
					} `json:"error"`
				}
				b, err := io.ReadAll(resp.Body)
				if err == nil {
					err = json.Unmarshal(b, &body)
				}
				got <- answer{status: resp.StatusCode, code: body.Error.Code, err: err}
			}()

			pids := waitForPids(t, filepath.Join(marks, "git"))
			if err := p.cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			// Under the probe's 10-second timeout and the server's 10-second
			// grace period, so passing shows the probe was cut short.
			select {
			case <-p.exited:
			case <-time.After(5 * time.Second):
				t.Fatalf("the program did not exit while a version probe ran: %s", p.stderr.String())
			}
			if code := p.wait(t); code != 0 {
				t.Errorf("exit status %d after %s, want 0: %s", code, name, p.stderr.String())
			}
			select {
			case a := <-got:
				if a.err != nil {
					t.Errorf("the open request got no answer: %v", a.err)
				} else if a.status != http.StatusInternalServerError || a.code != "internal_error" {
					t.Errorf("the open request got %d %q, want 500 internal_error", a.status, a.code)
				}
			case <-time.After(5 * time.Second):
				t.Error("the open request got no answer")
			}
			for _, pid := range pids {
				waitProcessGone(t, pid)
			}
			if _, err := os.Stat(filepath.Join(marks, "ansible")); !errors.Is(err, os.ErrNotExist) {
				t.Error("the Ansible probe started after the signal")
			}
		})
	}
}

func waitForPids(t *testing.T, file string) []int {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		b, _ := os.ReadFile(file)
		if fields := strings.Fields(string(b)); len(fields) == 2 {
			var pids []int
			for _, f := range fields {
				pid, err := strconv.Atoi(f)
				if err != nil {
					t.Fatalf("pid record %q: %v", b, err)
				}
				pids = append(pids, pid)
			}
			return pids
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the git probe did not start")
	return nil
}

// killIfFailed stops the processes the stand-ins recorded when a test
// failed before it saw them end, so a failure leaves nothing running.
func killIfFailed(t *testing.T, marks string) {
	if !t.Failed() {
		return
	}
	for _, tool := range []string{"git", "ansible"} {
		b, _ := os.ReadFile(filepath.Join(marks, tool))
		for _, f := range strings.Fields(string(b)) {
			if pid, err := strconv.Atoi(f); err == nil && pid > 1 {
				syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	}
}

// waitProcessGone waits until no process has pid. A killed process may stay
// a zombie for a moment until its new parent collects it.
func waitProcessGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Errorf("process %d is still running after the program exited", pid)
}
