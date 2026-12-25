package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"mangest/internal/ansible/ansibletest"
)

// gatedPlaybook puts a stand-in ansible-playbook first on PATH. It prints
// each part once its gate opens, in order, then exits 0. Gates left shut
// are opened when the test ends, so no run outlives it.
type gatedPlaybook struct {
	dir   string
	parts int
}

func newGatedPlaybook(t *testing.T, parts ...string) *gatedPlaybook {
	t.Helper()
	g := &gatedPlaybook{dir: t.TempDir(), parts: len(parts)}
	var script strings.Builder
	script.WriteString("#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then\n  echo \"ansible-playbook [core 2.99.1]\"\n  exit 0\nfi\n")
	fmt.Fprintf(&script, "d=%s\n", ansibletest.Quote(g.dir))
	for i, part := range parts {
		if err := os.WriteFile(filepath.Join(g.dir, fmt.Sprintf("part%d", i)), []byte(part), 0o600); err != nil {
			t.Fatal(err)
		}
		// Bounded, in case the test fails before it opens the gate.
		fmt.Fprintf(&script, "i=0\nwhile [ ! -e \"$d/gate%d\" ] && [ $i -lt 3000 ]; do sleep 0.02; i=$((i+1)); done\ncat \"$d/part%d\"\n", i, i)
	}
	script.WriteString("exit 0\n")
	ansibletest.StandIn(t, "ansible-playbook", script.String())
	t.Cleanup(func() {
		for i := range g.parts {
			g.open(t, i)
		}
	})
	return g
}

// open lets the stand-in print part i.
func (g *gatedPlaybook) open(t *testing.T, i int) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(g.dir, fmt.Sprintf("gate%d", i)), nil, 0o600); err != nil && !os.IsExist(err) {
		t.Fatal(err)
	}
}

const recapThisMachine = "PLAY RECAP *****\n" +
	"this-machine               : ok=1    changed=0    unreachable=0    failed=0    skipped=0    rescued=0    ignored=0   \n"

// manyLines is n numbered lines of output.
func manyLines(n int) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "ok: [this-machine] => a line of output that is not short, number %06d\n", i)
	}
	return b.String()
}

// lineEvent is one line event as a client gets it: its number, and its
// data as sent.
type lineEvent struct {
	N    int
	Data string
}

// logEvents is the line events docs/api.md asks for a log: one per line,
// split at "\n", with "\r\n" a line ending too, and a last line with no
// line ending. Each event's data is the line as encoding/json writes it.
func logEvents(s string) []lineEvent {
	var out []lineEvent
	for s != "" {
		text, rest, found := strings.Cut(s, "\n")
		if found {
			text = strings.TrimSuffix(text, "\r")
		}
		n := len(out) + 1
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(struct {
			N    int    `json:"n"`
			Text string `json:"text"`
		}{n, text}); err != nil {
			panic(err)
		}
		out = append(out, lineEvent{N: n, Data: strings.TrimSuffix(b.String(), "\n")})
		s = rest
	}
	return out
}

func (a *runsAPI) outputLog(t *testing.T, id int64) string {
	t.Helper()
	b, err := os.ReadFile(a.runs.OutputPath(id))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// liveStream is one watcher of a run's live output. It reads the stream
// in a goroutine of its own, checking each event against docs/api.md, and
// keeps the lines and the end's status.
type liveStream struct {
	cancel context.CancelFunc
	body   io.ReadCloser

	mu     sync.Mutex
	lines  []lineEvent
	status string
	// err is why the stream stopped before its end, or io.EOF after it.
	err  error
	done chan struct{}
}

// openLive connects to the live output and checks the answer's status
// and type. read starts reading it; a watcher that is not read stops
// reading after the headers.
func (a *runsAPI) openLive(t *testing.T, id int64, read bool) *liveStream {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("%s/api/runs/%d/output", a.ts.URL, id), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := a.ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	s := &liveStream{cancel: cancel, body: resp.Body, done: make(chan struct{})}
	t.Cleanup(s.leave)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" ||
		resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("live output: %d %v", resp.StatusCode, resp.Header)
	}
	if read {
		go s.read()
	}
	return s
}

// leave disconnects the watcher.
func (s *liveStream) leave() {
	s.cancel()
	s.body.Close()
}

func (s *liveStream) read() {
	defer close(s.done)
	r := bufio.NewReader(s.body)
	err := func() error {
		for {
			fields, err := readEvent(r)
			if errors.Is(err, io.EOF) {
				return errors.New("the stream closed before its end event")
			}
			if err != nil {
				return err
			}
			if len(fields) == 2 && fields[0] == [2]string{"event", "end"} && fields[1][0] == "data" {
				var end map[string]string
				if err := json.Unmarshal([]byte(fields[1][1]), &end); err != nil || len(end) != 1 || end["status"] == "" {
					return fmt.Errorf("end event %q", fields)
				}
				s.mu.Lock()
				s.status = end["status"]
				s.mu.Unlock()
				// The server closes the stream after the end.
				if _, err := readEvent(r); !errors.Is(err, io.EOF) {
					return fmt.Errorf("after the end: %v", err)
				}
				return io.EOF
			}
			if len(fields) != 3 || fields[0][0] != "id" || fields[1] != [2]string{"event", "line"} || fields[2][0] != "data" {
				return fmt.Errorf("line event %q", fields)
			}
			var line struct {
				N    *int    `json:"n"`
				Text *string `json:"text"`
			}
			dec := json.NewDecoder(strings.NewReader(fields[2][1]))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&line); err != nil || line.N == nil || line.Text == nil || strconv.Itoa(*line.N) != fields[0][1] {
				return fmt.Errorf("line event %q: %v", fields, err)
			}
			s.mu.Lock()
			s.lines = append(s.lines, lineEvent{N: *line.N, Data: fields[2][1]})
			s.mu.Unlock()
		}
	}()
	s.mu.Lock()
	s.err = err
	s.mu.Unlock()
}

// readEvent reads one event's fields, in order. It returns io.EOF when the
// stream ends between events.
func readEvent(r *bufio.Reader) ([][2]string, error) {
	var fields [][2]string
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			if errors.Is(err, io.EOF) && line == "" && fields == nil {
				return nil, io.EOF
			}
			return nil, fmt.Errorf("the stream stopped inside an event (%q): %w", line, err)
		}
		line = strings.TrimSuffix(line, "\n")
		if line == "" {
			if fields == nil {
				return nil, errors.New("an empty event")
			}
			return fields, nil
		}
		name, value, ok := strings.Cut(line, ": ")
		if !ok {
			return nil, fmt.Errorf("field %q", line)
		}
		fields = append(fields, [2]string{name, value})
	}
}

func (s *liveStream) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.lines)
}

func (s *liveStream) waitFor(t *testing.T, n int) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for s.count() < n {
		if time.Now().After(deadline) {
			t.Fatalf("the watcher has %d lines, want %d", s.count(), n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// result waits for the stream to stop and returns its lines, the end's
// status, and why it stopped: io.EOF after the end.
func (s *liveStream) result(t *testing.T) ([]lineEvent, string, error) {
	t.Helper()
	select {
	case <-s.done:
	case <-time.After(time.Minute):
		t.Fatal("the stream did not stop")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lines, s.status, s.err
}

// wantLines checks that a stream reached its end with want and status.
func (s *liveStream) wantLines(t *testing.T, name string, want []lineEvent, status string) {
	t.Helper()
	got, gotStatus, err := s.result(t)
	if !errors.Is(err, io.EOF) {
		t.Errorf("the %s watcher's stream: %v", name, err)
	}
	if !slices.Equal(got, want) {
		diff := fmt.Sprintf("lengths %d and %d", len(got), len(want))
		for i := range min(len(got), len(want)) {
			if got[i] != want[i] {
				diff = fmt.Sprintf("event %d: %s", i+1, firstByteDifference(got[i].Data, want[i].Data))
				break
			}
		}
		t.Errorf("the %s watcher got %d lines, want the %d of output.log: %s", name, len(got), len(want), diff)
	}
	if gotStatus != status {
		t.Errorf("the %s watcher's end status %q, want %q", name, gotStatus, status)
	}
}

// firstByteDifference shows where two long strings part.
func firstByteDifference(got, want string) string {
	i := 0
	for i < min(len(got), len(want)) && got[i] == want[i] {
		i++
	}
	window := func(s string) string { return s[max(0, i-20):min(len(s), i+20)] }
	return fmt.Sprintf("%d and %d bytes, first difference at byte %d: %q, want %q", len(got), len(want), i, window(got), window(want))
}

// streamGoroutines counts the goroutines that serve a live output.
func streamGoroutines() int {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	count := 0
	for _, g := range strings.Split(string(buf), "\n\n") {
		if strings.Contains(g, "api.(*Server).liveOutput") || strings.Contains(g, "runs.(*Watcher)") {
			count++
		}
	}
	return count
}

// waitStreams waits until n goroutines serve a live output.
func waitStreams(t *testing.T, n int, why string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for streamGoroutines() != n {
		if time.Now().After(deadline) {
			t.Fatalf("%d goroutines serve a live output, want %d: %s", streamGoroutines(), n, why)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Acceptance: a watcher connected before the first line, one connected
// mid-run and one connected after the end each get the same complete,
// ordered, numbered lines as output.log, in docs/api.md's format, then
// one end event with the run's final status.
func TestLiveOutput(t *testing.T) {
	a := newRunsAPI(t)
	part1 := "PLAY [Live output] *****\n\nTASK [CR LF] ***\r\na \r inside, é 日本 🙂, \"quotes\", \\, <b> & \t\n" + manyLines(2000)
	// Lines over 1 MiB: one of exactly 1,048,580 bytes, one with invalid
	// UTF-8 in it, and one that Ansible ends only in part2.
	part1 += strings.Repeat("é", 524290) + "\n" + strings.Repeat("日本語 🙂 \xff\xe6\x97 ", 150000) + "\r\n" + strings.Repeat("🙂 ", 300000)
	part2 := "and its end\n" + manyLines(500) + "\n" + recapThisMachine + "\nthe last line has no line ending"
	g := newGatedPlaybook(t, part1, part2)
	run := started(t, a.start(t, `{"repository_id": 1, "playbook": "playbooks/ping.yml", "server_ids": [1]}`))

	early := a.openLive(t, run.ID, true)
	g.open(t, 0)
	early.waitFor(t, strings.Count(part1, "\n"))
	mid := a.openLive(t, run.ID, true)
	g.open(t, 1)
	ended := a.wait(t, run.ID)
	if ended.Status != "succeeded" {
		t.Errorf("run ended %s: %s", ended.Status, ended.Message)
	}
	log := a.outputLog(t, run.ID)
	if log != part1+part2 {
		t.Fatal("output.log differs from what Ansible printed")
	}
	after := a.openLive(t, run.ID, true)
	for name, s := range map[string]*liveStream{"early": early, "mid-run": mid, "after the end": after} {
		s.wantLines(t, name, logEvents(log), ended.Status)
	}

	wantError(t, call(t, a.ts, "GET", "/api/runs/99/output", ""), http.StatusNotFound, "run_not_found")
	wantError(t, call(t, a.ts, "GET", "/api/runs/x/output", ""), http.StatusNotFound, "run_not_found")
	waitStreams(t, 0, "every stream has ended")
}

// Acceptance: a run that failed, watched after its end, replays its output
// and ends with failed.
func TestLiveOutputOfAFailedRun(t *testing.T) {
	a := newRunsAPI(t)
	run := a.wait(t, started(t, a.start(t, `{"repository_id": 1, "playbook": "playbooks/web-only.yml", "server_ids": [1]}`)).ID)
	if run.Status != "failed" {
		t.Fatalf("web-only on a server in no group: %+v", run)
	}
	a.openLive(t, run.ID, true).wantLines(t, "failed run", logEvents(a.outputLog(t, run.ID)), "failed")
}

// Acceptance: a watcher that stops reading does not delay the run's end,
// nor hold up another watcher, and watchers that disconnect, before the
// first line or mid-stream, leave no goroutine behind.
func TestLiveOutputWatchersThatStopOrLeave(t *testing.T) {
	a := newRunsAPI(t)
	// Far more than the connection's buffers hold, so a watcher that stops
	// reading stops the writes to it.
	big := manyLines(200000)
	g := newGatedPlaybook(t, big, "\n"+recapThisMachine)
	run := started(t, a.start(t, `{"repository_id": 1, "playbook": "playbooks/ping.yml", "server_ids": [1]}`))

	stopped := a.openLive(t, run.ID, false)
	reading := a.openLive(t, run.ID, true)
	idle := a.openLive(t, run.ID, true)
	waitStreams(t, 3, "three watchers are connected")
	idle.leave()
	waitStreams(t, 2, "a watcher left before the first line")
	if _, status, _ := idle.result(t); status != "" {
		t.Errorf("the watcher that left got an end: %s", status)
	}

	g.open(t, 0)
	leaving := a.openLive(t, run.ID, true)
	leaving.waitFor(t, 1)
	leaving.leave()
	waitStreams(t, 2, "a watcher left mid-stream")
	reading.waitFor(t, 200000)

	g.open(t, 1)
	begin := time.Now()
	ended := a.wait(t, run.ID)
	// A stopped watcher would hold its writes for the minute of
	// defaultLiveWriteTimeout.
	if took := time.Since(begin); took > 20*time.Second {
		t.Errorf("the run took %v to end after its last line", took)
	}
	reading.wantLines(t, "reading", logEvents(a.outputLog(t, run.ID)), ended.Status)
	// The stopped watcher's stream is still being written to, and waits.
	time.Sleep(200 * time.Millisecond)
	waitStreams(t, 1, "only the stopped watcher's stream is left")
	stopped.leave()
	waitStreams(t, 0, "the stopped watcher disconnected")
}

// A watcher that stops reading for longer than liveWriteTimeout is
// dropped, so its request does not stay open for good.
func TestLiveOutputDropsAWatcherThatStopsReading(t *testing.T) {
	a := newRunsAPI(t, func(s *Server) { s.liveWriteTimeout = 500 * time.Millisecond })
	g := newGatedPlaybook(t, manyLines(200000)+recapThisMachine)
	g.open(t, 0)
	run := a.wait(t, started(t, a.start(t, `{"repository_id": 1, "playbook": "playbooks/ping.yml", "server_ids": [1]}`)).ID)

	stopped := a.openLive(t, run.ID, false)
	waitStreams(t, 0, "the watcher stopped reading and should be dropped")
	go stopped.read()
	lines, status, err := stopped.result(t)
	if status != "" || err == nil || errors.Is(err, io.EOF) {
		t.Errorf("the dropped watcher got %d lines, end %q, %v; want its stream cut", len(lines), status, err)
	}
}

// A watcher that leaves in the middle of a line, while Ansible is still
// printing it, leaves no goroutine behind. A watcher after the end gets the
// whole line, many MiB, in one event.
func TestLiveOutputWatcherThatLeavesMidLine(t *testing.T) {
	a := newRunsAPI(t)
	dir := t.TempDir()
	// 30,000 bytes a time, so that characters fall across reads at many
	// offsets.
	for name, content := range map[string]string{"chunk": strings.Repeat("日本語 🙂 é ", 2000), "recap": recapThisMachine} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ansibletest.StandIn(t, "ansible-playbook", fmt.Sprintf(`#!/bin/sh
if [ "$1" = "--version" ]; then
  echo "ansible-playbook [core 2.99.1]"
  exit 0
fi
d=%s
i=0
while [ ! -e "$d/stop" ] && [ -e "$d/chunk" ] && [ $i -lt 2000 ]; do cat "$d/chunk"; i=$((i+1)); done
printf '\n'
cat "$d/recap"
`, ansibletest.Quote(dir)))
	stop := func() {
		if err := os.WriteFile(filepath.Join(dir, "stop"), nil, 0o600); err != nil && !os.IsExist(err) {
			t.Error(err)
		}
	}
	t.Cleanup(stop)
	run := started(t, a.start(t, `{"repository_id": 1, "playbook": "playbooks/ping.yml", "server_ids": [1]}`))

	leaving := a.openLive(t, run.ID, false)
	head := make([]byte, 1<<20)
	if _, err := io.ReadFull(leaving.body, head); err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	if start := `id: 1` + "\n" + `event: line` + "\n" + `data: {"n":1,"text":"`; !strings.HasPrefix(string(head), start) ||
		strings.Contains(string(head), "\n\n") {
		t.Fatalf("1 MiB into a line that has not ended, the stream holds %q…", head[:80])
	}
	waitStreams(t, 1, "a watcher is connected")
	leaving.leave()
	waitStreams(t, 0, "the watcher left mid-line")
	if r := decodeRun(t, call(t, a.ts, "GET", fmt.Sprintf("/api/runs/%d", run.ID), "").body); r.Status != "running" {
		t.Fatalf("the run ended before the watcher left: %+v", r)
	}

	stop()
	ended := a.wait(t, run.ID)
	log := a.outputLog(t, run.ID)
	events := logEvents(log)
	if len(events) != 3 || len(events[0].Data) < 1<<20 {
		t.Fatalf("output.log has %d lines, %d bytes", len(events), len(log))
	}
	a.openLive(t, run.ID, true).wantLines(t, "after the end", events, ended.Status)
}

// The live output, like the text, is not read through a link put in place
// of output.log.
func TestLiveOutputIsNotReadThroughALink(t *testing.T) {
	a := newRunsAPI(t)
	run := a.wait(t, started(t, a.start(t, `{"repository_id": 1, "playbook": "playbooks/ping.yml", "server_ids": [1]}`)).ID)
	secret := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(secret, []byte("secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(a.runs.OutputPath(run.ID)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, a.runs.OutputPath(run.ID)); err != nil {
		t.Fatal(err)
	}
	r := call(t, a.ts, "GET", fmt.Sprintf("/api/runs/%d/output", run.ID), "")
	if e := wantError(t, r, http.StatusInternalServerError, "internal_error"); strings.Contains(string(r.body), "secret") ||
		strings.Contains(e.Error.Message, a.data) {
		t.Errorf("live output through a link: %s", r.body)
	}
}
