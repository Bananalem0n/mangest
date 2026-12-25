package main

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"mangest/internal/ansible/ansibletest"
	"mangest/internal/repos/repotest"

	_ "modernc.org/sqlite"
)

// The process tests start this test binary again with this variable set,
// and it then runs the real main.
const runMainEnv = "MANGEST_TEST_RUN_MAIN"

// TestMain keeps every test here, and the programs they start, off SSH and
// sudo (see ansibletest.Main) and off the user's git settings (see
// repotest.IsolateGit). A started program inherits that environment.
func TestMain(m *testing.M) {
	if os.Getenv(runMainEnv) == "1" {
		main()
		return
	}
	if err := repotest.IsolateGit(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(ansibletest.Main(m))
}

// syncBuffer is written by the program under test and read by the test.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func noListen(t *testing.T) listenFunc {
	return func(network, address string) (net.Listener, error) {
		t.Errorf("a socket was opened on %s", address)
		return nil, errors.New("test: no socket allowed")
	}
}

// docs/api.md, section Program, lists the hosts --listen takes: 127.0.0.1,
// ::1 and localhost. Other spellings of loopback are refused too.
func TestRefusesListenHostOutsideTheProgramList(t *testing.T) {
	for _, addr := range []string{
		"0.0.0.0:8080", ":8080", "192.0.2.1:8080",
		"[::]:8080", "example.com:8080", "10.0.0.1:8080",
		"127.1.2.3:8080", "127.0.0.2:8080", "[::ffff:127.0.0.1]:8080",
		"[0:0:0:0:0:0:0:1]:8080", "[::1%lo0]:8080", "LocalHost:8080", "localhost.:8080",
		"127.0.0.1", "127.0.0.1:", "127.0.0.1:http", "127.0.0.1:65536", "127.0.0.1:-1",
	} {
		t.Run(addr, func(t *testing.T) {
			data := filepath.Join(t.TempDir(), "data")
			var stdout, stderr syncBuffer
			code := run(context.Background(), []string{"--listen", addr, "--data", data}, &stdout, &stderr, noListen(t))
			if code != 2 {
				t.Errorf("exit status %d, want 2", code)
			}
			if !strings.Contains(stderr.String(), "--listen") {
				t.Errorf("the error does not mention --listen: %q", stderr.String())
			}
			if _, err := os.Stat(data); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the data folder was created on a refused start")
			}
		})
	}
}

func TestRefusesBadUsage(t *testing.T) {
	for _, args := range [][]string{
		{"--nope"},
		{"extra-argument"},
		{"--data", ""},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var stdout, stderr syncBuffer
			if code := run(context.Background(), args, &stdout, &stderr, noListen(t)); code != 2 {
				t.Errorf("exit status %d, want 2", code)
			}
		})
	}
}

func TestVersion(t *testing.T) {
	var stdout, stderr syncBuffer
	code := run(context.Background(), []string{"--version"}, &stdout, &stderr, noListen(t))
	if code != 0 {
		t.Fatalf("exit status %d", code)
	}
	if got := stdout.String(); got != "mangest "+version+"\n" {
		t.Errorf("--version printed %q", got)
	}
}

// startRun runs the program in this process until stop is called, and
// returns the address it listens on.
func startRun(t *testing.T, args []string) (addr string, stderr *syncBuffer, stop func() int) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan string, 1)
	listen := func(network, address string) (net.Listener, error) {
		ln, err := net.Listen(network, address)
		if err == nil {
			got <- ln.Addr().String()
		}
		return ln, err
	}
	stderr = &syncBuffer{}
	done := make(chan int, 1)
	go func() { done <- run(ctx, args, io.Discard, stderr, listen) }()

	select {
	case addr = <-got:
	case code := <-done:
		cancel()
		t.Fatalf("the program exited with %d before listening: %s", code, stderr.String())
	case <-time.After(10 * time.Second):
		cancel()
		t.Fatalf("the program did not listen: %s", stderr.String())
	}
	stopped := false
	stop = func() int {
		t.Helper()
		if stopped {
			return 0
		}
		stopped = true
		cancel()
		select {
		case code := <-done:
			return code
		case <-time.After(15 * time.Second):
			t.Fatal("the program did not stop")
			return -1
		}
	}
	t.Cleanup(func() { stop() })
	return addr, stderr, stop
}

func getHealth(t *testing.T, addr string) map[string]any {
	t.Helper()
	resp, err := http.Get("http://" + addr + "/api/health")
	if err != nil {
		t.Fatalf("GET /api/health: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/health: status %d", resp.StatusCode)
	}
	var h map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&h); err != nil {
		t.Fatalf("decode health: %v", err)
	}
	return h
}

func TestAcceptsLoopbackListenHosts(t *testing.T) {
	cases := map[string]string{
		"127.0.0.1:0": "127.0.0.1",
		"localhost:0": "127.0.0.1",
		"[::1]:0":     "::1",
	}
	for listen, wantHost := range cases {
		t.Run(listen, func(t *testing.T) {
			if wantHost == "::1" {
				if ln, err := net.Listen("tcp", "[::1]:0"); err != nil {
					t.Skipf("this machine has no IPv6 loopback: %v", err)
				} else {
					ln.Close()
				}
			}
			addr, _, stop := startRun(t, []string{"--listen", listen, "--data", t.TempDir()})
			if host, _, _ := net.SplitHostPort(addr); host != wantHost {
				t.Errorf("listening on %s, want host %s", addr, wantHost)
			}
			if h := getHealth(t, addr); h["version"] != version {
				t.Errorf("health version %v", h["version"])
			}
			if code := stop(); code != 0 {
				t.Errorf("exit status %d after stop, want 0", code)
			}
		})
	}
}

func TestStartingTwiceAppliesNoMigrationTwice(t *testing.T) {
	data := t.TempDir()
	logs := make([]string, 2)
	for i := range 2 {
		addr, stderr, stop := startRun(t, []string{"--listen", "127.0.0.1:0", "--data", data})
		getHealth(t, addr)
		if code := stop(); code != 0 {
			t.Fatalf("start #%d: exit status %d", i+1, code)
		}
		logs[i] = stderr.String()
	}
	if !strings.Contains(logs[0], "database schema updated") {
		t.Errorf("the first start did not apply migrations: %s", logs[0])
	}
	if strings.Contains(logs[1], "database schema updated") {
		t.Errorf("the second start applied migrations again: %s", logs[1])
	}

	db, err := sql.Open("sqlite", filepath.Join(data, "mangest.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var rows, versions int
	if err := db.QueryRow(`SELECT COUNT(*), COUNT(DISTINCT version) FROM schema_migrations`).Scan(&rows, &versions); err != nil {
		t.Fatal(err)
	}
	if rows == 0 || rows != versions {
		t.Errorf("schema_migrations has %d rows for %d versions", rows, versions)
	}
}

func TestRefusesToStartWhenDataFolderIsAFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "data")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr syncBuffer
	code := run(context.Background(), []string{"--listen", "127.0.0.1:0", "--data", file}, &stdout, &stderr, noListen(t))
	if code != 1 {
		t.Errorf("exit status %d, want 1", code)
	}
}

func TestRefusesToStartWhenPortIsTaken(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var stdout, stderr syncBuffer
	code := run(context.Background(), []string{"--listen", ln.Addr().String(), "--data", t.TempDir()}, &stdout, &stderr, net.Listen)
	if code != 1 {
		t.Errorf("exit status %d, want 1", code)
	}
}

// A second mangest on a data folder another one is using stops before it
// reads or changes anything there, and the folder is free again once the
// first has stopped.
func TestRefusesToStartWhileAnotherUsesTheDataFolder(t *testing.T) {
	data := filepath.Join(t.TempDir(), "data")
	unlock, err := lockDataDir(data)
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr syncBuffer
	code := run(context.Background(), []string{"--listen", "127.0.0.1:0", "--data", data}, &stdout, &stderr, noListen(t))
	if code != 1 {
		t.Errorf("exit status %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "another mangest is already using this data folder") {
		t.Errorf("the refusal does not say why:\n%s", stderr.String())
	}
	if entries, err := os.ReadDir(data); err != nil || len(entries) != 0 {
		t.Errorf("the data folder holds %v (%v), want it untouched", entries, err)
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
	addr, _, stop := startRun(t, []string{"--listen", "127.0.0.1:0", "--data", data})
	getHealth(t, addr)
	if code := stop(); code != 0 {
		t.Errorf("exit status %d once the folder was free", code)
	}
}

// process is the real program, started as its own process.
type process struct {
	cmd     *exec.Cmd
	stderr  *syncBuffer
	addr    chan string
	exited  chan struct{} // closed once the process has exited
	waitErr error
}

var listeningLine = regexp.MustCompile(`url=http://(\S+)`)

func startProcess(t *testing.T, env []string, args ...string) *process {
	t.Helper()
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(env, runMainEnv+"=1")
	pipe, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	p := &process{cmd: cmd, stderr: &syncBuffer{}, addr: make(chan string, 1), exited: make(chan struct{})}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		sc := bufio.NewScanner(pipe)
		for sc.Scan() {
			line := sc.Text()
			p.stderr.Write([]byte(line + "\n"))
			if m := listeningLine.FindStringSubmatch(line); m != nil {
				select {
				case p.addr <- m[1]:
				default:
				}
			}
		}
		// Wait only after the pipe is drained, as os/exec requires.
		p.waitErr = cmd.Wait()
		close(p.exited)
	}()
	t.Cleanup(func() {
		select {
		case <-p.exited:
		default:
			cmd.Process.Kill()
			<-p.exited
		}
	})
	return p
}

func (p *process) wait(t *testing.T) int {
	t.Helper()
	select {
	case <-p.exited:
		var exit *exec.ExitError
		if p.waitErr != nil && !errors.As(p.waitErr, &exit) {
			t.Fatalf("wait: %v", p.waitErr)
		}
		return p.cmd.ProcessState.ExitCode()
	case <-time.After(20 * time.Second):
		t.Fatalf("the program did not exit: %s", p.stderr.String())
		return -1
	}
}

func (p *process) listening(t *testing.T) string {
	t.Helper()
	select {
	case addr := <-p.addr:
		return addr
	case <-p.exited:
		t.Fatalf("the program exited (%v) before listening: %s", p.waitErr, p.stderr.String())
	case <-time.After(20 * time.Second):
		t.Fatalf("the program did not listen: %s", p.stderr.String())
	}
	return ""
}

func TestProcessExitsWithStatus2ForNonLoopbackListen(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:8080", ":8080", "192.0.2.1:8080", "127.1.2.3:8080"} {
		t.Run(addr, func(t *testing.T) {
			data := filepath.Join(t.TempDir(), "data")
			p := startProcess(t, os.Environ(), "--listen", addr, "--data", data)
			if code := p.wait(t); code != 2 {
				t.Errorf("exit status %d, want 2: %s", code, p.stderr.String())
			}
			if _, err := os.Stat(data); !errors.Is(err, os.ErrNotExist) {
				t.Error("the data folder was created on a refused start")
			}
		})
	}
}

func TestProcessStopsCleanlyOnSignal(t *testing.T) {
	for name, sig := range map[string]os.Signal{"SIGINT": os.Interrupt, "SIGTERM": syscall.SIGTERM} {
		t.Run(name, func(t *testing.T) {
			p := startProcess(t, os.Environ(), "--listen", "127.0.0.1:0", "--data", t.TempDir())
			addr := p.listening(t)
			getHealth(t, addr)
			if err := p.cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			if code := p.wait(t); code != 0 {
				t.Errorf("exit status %d after %s, want 0: %s", code, name, p.stderr.String())
			}
			if !strings.Contains(p.stderr.String(), "mangest stopped") {
				t.Errorf("no stop message: %s", p.stderr.String())
			}
			if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
				c.Close()
				t.Errorf("%s still accepts connections", addr)
			}
		})
	}
}

func TestProcessHealthIsDegradedWithEmptyPath(t *testing.T) {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "PATH=") {
			env = append(env, kv)
		}
	}
	env = append(env, "PATH=")
	p := startProcess(t, env, "--listen", "127.0.0.1:0", "--data", t.TempDir())
	addr := p.listening(t)

	h := getHealth(t, addr)
	if h["status"] != "degraded" {
		t.Errorf("status %v, want degraded", h["status"])
	}
	for _, field := range []string{"git_version", "ansible_version"} {
		v, ok := h[field]
		if !ok || v != nil {
			t.Errorf("%s = %v (present %v), want null", field, v, ok)
		}
	}
	p.cmd.Process.Signal(syscall.SIGTERM)
	if code := p.wait(t); code != 0 {
		t.Errorf("exit status %d", code)
	}
}
