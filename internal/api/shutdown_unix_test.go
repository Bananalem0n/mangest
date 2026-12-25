//go:build unix

package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// hangingTools puts on PATH a git that records its own pid and the pid of a
// child it starts, then waits forever, and an ansible that records that it
// was started at all. It returns the folder the records go to.
func hangingTools(t *testing.T) (marks string) {
	t.Helper()
	bin, marks := t.TempDir(), t.TempDir()
	scripts := map[string]string{
		// The child shows whether the whole probe is stopped, not just the
		// program mangest started.
		"git":              fmt.Sprintf("#!/bin/sh\n/bin/sleep 60 &\necho \"$$ $!\" > %q\nwait\n", filepath.Join(marks, "git")),
		"ansible":          fmt.Sprintf("#!/bin/sh\necho $$ > %q\nexec /bin/sleep 60\n", filepath.Join(marks, "ansible")),
		"ansible-playbook": "#!/bin/sh\necho 'ansible-playbook [core 7.0.1]'\n",
	}
	for name, script := range scripts {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	t.Cleanup(func() { killIfFailed(t, marks) })
	return marks
}

// probePids waits until the hanging git has recorded its pids.
func probePids(t *testing.T, marks string) []int {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		b, _ := os.ReadFile(filepath.Join(marks, "git"))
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

// waitGone waits until no process has pid. A killed process may stay a
// zombie for a moment until its new parent collects it.
func waitGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Errorf("process %d is still running after the server stopped", pid)
}

type healthResult struct {
	resp *http.Response
	body []byte
	err  error
}

func TestStoppingCancelsVersionProbeInFlight(t *testing.T) {
	marks := hangingTools(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	served := make(chan error, 1)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	go func() { served <- Serve(ctx, ln, New(Config{Version: "x", Logger: logger}), logger) }()

	got := make(chan healthResult, 1)
	go func() {
		resp, err := http.Get("http://" + ln.Addr().String() + "/api/health")
		if err != nil {
			got <- healthResult{err: err}
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		got <- healthResult{resp: resp, body: body, err: err}
	}()
	pids := probePids(t, marks)

	stop()
	// Both limits are under the probe's own 10-second timeout, so passing
	// shows the stop cut the probe short.
	select {
	case err := <-served:
		if err != nil {
			t.Errorf("Serve returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return while a version probe was running")
	}
	select {
	case r := <-got:
		if r.err != nil {
			t.Fatalf("the open request got no answer: %v", r.err)
		}
		e := checkError(t, r.resp, r.body, http.StatusInternalServerError, "internal_error")
		if !strings.Contains(e.Error.Message, "stopping") {
			t.Errorf("message %q does not say mangest is stopping", e.Error.Message)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the open request got no answer")
	}
	for _, pid := range pids {
		waitGone(t, pid)
	}
	if _, err := os.Stat(filepath.Join(marks, "ansible")); !errors.Is(err, os.ErrNotExist) {
		t.Error("the Ansible probe started after the server began to stop")
	}
}

// A caller that hangs up stops the probe its request started, and that is
// not logged as a failure.
func TestCallerHangingUpStopsProbeQuietly(t *testing.T) {
	marks := hangingTools(t)
	_, ts, logs := newTestServer(t)
	ctx, hangUp := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, "GET", ts.URL+"/api/health", nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			resp.Body.Close()
		}
		done <- err
	}()
	pids := probePids(t, marks)
	hangUp()
	if err := <-done; err == nil {
		t.Fatal("the request finished although the caller hung up")
	}
	for _, pid := range pids {
		waitGone(t, pid)
	}
	ts.Close() // waits for the handler, so the log is complete
	if strings.Contains(logs.String(), "request failed") {
		t.Errorf("a caller hanging up was logged as a failure: %s", logs.String())
	}
	if _, err := os.Stat(filepath.Join(marks, "ansible")); !errors.Is(err, os.ErrNotExist) {
		t.Error("the Ansible probe started after the caller hung up")
	}
}

// A request that arrives once the stop has begun, for example on a kept-alive
// connection, starts no probe at all.
func TestHealthAfterStopBeganStartsNoProbe(t *testing.T) {
	marks := hangingTools(t)
	base, cancel := context.WithCancelCause(context.Background())
	cancel(errStopping)
	ts := httptest.NewUnstartedServer(New(Config{Version: "x"}))
	ts.Config.BaseContext = func(net.Listener) context.Context { return base }
	ts.Start()
	t.Cleanup(ts.Close)

	resp, body := do(t, "GET", ts.URL+"/api/health", "", nil)
	checkError(t, resp, body, http.StatusInternalServerError, "internal_error")
	for _, tool := range []string{"git", "ansible"} {
		if _, err := os.Stat(filepath.Join(marks, tool)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the %s probe started after the server began to stop", tool)
		}
	}
}
