package runs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"mangest/internal/ansible/ansibletest"
)

// gatedPlaybook puts a stand-in ansible-playbook first on PATH. It prints
// each part once its gate opens, in order, then exits with exit. Gates left
// shut are opened when the test ends, so no run outlives it.
type gatedPlaybook struct {
	dir   string
	parts []string
}

func newGatedPlaybook(t *testing.T, exit int, parts ...string) *gatedPlaybook {
	t.Helper()
	g := &gatedPlaybook{dir: t.TempDir(), parts: parts}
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
	fmt.Fprintf(&script, "exit %d\n", exit)
	ansibletest.StandIn(t, "ansible-playbook", script.String())
	return g
}

// open lets the stand-in print part i.
func (g *gatedPlaybook) open(t *testing.T, i int) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(g.dir, fmt.Sprintf("gate%d", i)), nil, 0o600); err != nil && !os.IsExist(err) {
		t.Fatal(err)
	}
}

// openAll is for t.Cleanup.
func (g *gatedPlaybook) openAll(t *testing.T) func() {
	return func() {
		for i := range g.parts {
			g.open(t, i)
		}
	}
}

// line is one whole line of output, numbered from 1.
type line struct {
	N    int
	Text string
}

// splitLines is what docs/api.md calls the output's lines: split at "\n",
// with "\r\n" a line ending too, and a last line with no line ending.
func splitLines(s string) []line {
	var out []line
	for s != "" {
		text, rest, found := strings.Cut(s, "\n")
		if found {
			text = strings.TrimSuffix(text, "\r")
		}
		out = append(out, line{N: len(out) + 1, Text: text})
		s = rest
	}
	return out
}

// jsonText is text as encoding/json writes it inside a string.
func jsonText(text string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(text); err != nil {
		panic(err)
	}
	return b.String()[1 : b.Len()-2]
}

// collector calls Next until the end, and puts the parts it returns
// together into lines. It checks that the parts follow Part's rules: one
// line after another, each read in at most one read of output.log at a
// time, and with each part encoded as JSON on its own reading as the whole
// line encoded at once.
type collector struct {
	mu    sync.Mutex
	lines []line
	// cur is the line whose parts are coming, and enc its parts encoded.
	cur      *line
	text     strings.Builder
	enc      strings.Builder
	maxBatch int
	broken   string
	err      error
	done     chan struct{}
}

// collect starts calling Next. had are parts that w returned before.
func collect(ctx context.Context, w *Watcher, had ...Part) *collector {
	c := &collector{done: make(chan struct{})}
	c.add(had)
	go func() {
		defer close(c.done)
		for {
			parts, err := w.Next(ctx)
			c.mu.Lock()
			c.add(parts)
			if err != nil {
				c.err = err
				c.mu.Unlock()
				return
			}
			c.mu.Unlock()
		}
	}()
	return c
}

func (c *collector) add(parts []Part) {
	size := 0
	for _, p := range parts {
		size += len(p.Text)
		if p.Start != (c.cur == nil) {
			c.fail("line %d: a part with Start %v, while a line was under way: %v", p.N, p.Start, c.cur != nil)
			return
		}
		if p.Start {
			c.cur = &line{N: p.N}
			c.text.Reset()
			c.enc.Reset()
			if p.N != len(c.lines)+1 {
				c.fail("line %d follows line %d", p.N, len(c.lines))
				return
			}
		} else if p.N != c.cur.N {
			c.fail("a part numbered %d in line %d", p.N, c.cur.N)
			return
		}
		c.text.WriteString(p.Text)
		c.enc.WriteString(jsonText(p.Text))
		if p.End {
			c.cur.Text = c.text.String()
			if whole := jsonText(c.cur.Text); c.enc.String() != whole {
				c.fail("line %d's parts, each encoded, read differently from the line encoded at once", p.N)
				return
			}
			c.lines = append(c.lines, *c.cur)
			c.cur = nil
		}
	}
	c.maxBatch = max(c.maxBatch, size)
}

func (c *collector) fail(format string, args ...any) {
	if c.broken == "" {
		c.broken = fmt.Sprintf(format, args...)
	}
}

// count is how many whole lines the collector has.
func (c *collector) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.lines)
}

// underWay is how many bytes the collector has of a line not ended yet.
func (c *collector) underWay() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cur == nil {
		return -1
	}
	return c.text.Len()
}

// waitFor waits until the collector has n lines.
func (c *collector) waitFor(t *testing.T, n int) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for c.count() < n {
		if time.Now().After(deadline) {
			t.Fatalf("the watcher has %d lines, want %d", c.count(), n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// result waits for the collector to reach the end, and checks the parts
// it was given.
func (c *collector) result(t *testing.T) []line {
	t.Helper()
	select {
	case <-c.done:
	case <-time.After(time.Minute):
		t.Fatal("the watcher did not reach the end")
	}
	if !errors.Is(c.err, io.EOF) {
		t.Errorf("Next: %v, want io.EOF", c.err)
	}
	if c.broken != "" {
		t.Errorf("the parts broke a rule: %s", c.broken)
	}
	if c.cur != nil {
		t.Errorf("line %d had no end", c.cur.N)
	}
	// The bytes a read leaves for the next, and one read.
	if c.maxBatch > utf8.UTFMax+readSize {
		t.Errorf("Next returned %d bytes of text at once", c.maxBatch)
	}
	return c.lines
}

// watch starts a Watcher that is closed when the test ends.
func watch(t *testing.T, svc *Service, id int64) *Watcher {
	t.Helper()
	w, err := svc.Watch(context.Background(), id)
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	t.Cleanup(func() { w.Close() })
	return w
}

const recapWeb1 = "PLAY RECAP *****\n" +
	"web-1                      : ok=1    changed=0    unreachable=0    failed=0    skipped=0    rescued=0    ignored=0   \n"

// Acceptance: a watcher connected before the first line, one connected
// mid-run and one connected after the end all get the same complete,
// ordered, numbered lines as output.log, and the run's final status.
func TestWatchersGetEveryLineOnce(t *testing.T) {
	var part1, part2 strings.Builder
	part1.WriteString("PLAY [Live output] *****\n\nTASK [a line that ends in CR LF] ***\r\n")
	part1.WriteString("a \r inside, and é 日本 🙂\nquotes \" and backslashes \\ and <b> & \t tabs\n")
	// More than one read of output.log.
	for i := 1; i <= 3000; i++ {
		fmt.Fprintf(&part1, "ok: [web-1] => early line %04d\n", i)
	}
	// A line longer than many reads, which Ansible ends only in part2.
	begun := strings.Repeat("日本語 🙂 ", 100000)
	part1.WriteString(begun)
	part2.WriteString("and its end\n")
	for i := 1; i <= 1000; i++ {
		fmt.Fprintf(&part2, "changed: [web-1] => late line %04d\n", i)
	}
	part2.WriteString("\n" + recapWeb1 + "\nthe last line has no line ending")
	want := splitLines(part1.String() + part2.String())

	f := newFixture(t)
	g := newGatedPlaybook(t, 0, part1.String(), part2.String())
	t.Cleanup(g.openAll(t))
	started, err := f.svc.Start(context.Background(), f.request(t, "playbooks/ping.yml", "", local(1, "web-1")))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	early := collect(context.Background(), watch(t, f.svc, started.ID))
	g.open(t, 0)
	ended1 := strings.Count(part1.String(), "\n")
	early.waitFor(t, ended1)
	// The early watcher gets the start of the line as soon as Ansible
	// prints it, not once the line ends.
	deadline := time.Now().Add(time.Minute)
	for early.underWay() != len(begun) {
		if time.Now().After(deadline) {
			t.Fatalf("the early watcher has %d bytes of the line under way, want %d", early.underWay(), len(begun))
		}
		time.Sleep(10 * time.Millisecond)
	}
	if early.count() != ended1 {
		t.Fatalf("the early watcher has %d lines before the rest was printed", early.count())
	}
	mid := watch(t, f.svc, started.ID)
	midLines := collect(context.Background(), mid)
	g.open(t, 1)

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	ended, err := f.svc.Wait(ctx, started.ID)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	wantOutcome(t, ended, StatusSucceeded, "", 0)
	if got := f.output(t, started.ID); got != part1.String()+part2.String() {
		t.Fatalf("output.log differs from what Ansible printed")
	}
	late := watch(t, f.svc, started.ID)
	lateLines := collect(context.Background(), late)

	for name, c := range map[string]*collector{"early": early, "mid-run": midLines, "after the end": lateLines} {
		if got := c.result(t); !slices.Equal(got, want) {
			t.Errorf("the %s watcher got %d lines, want the %d of output.log; first difference: %s", name, len(got), len(want), firstDifference(got, want))
		}
	}
	for name, w := range map[string]*Watcher{"mid-run": mid, "after the end": late} {
		if run := w.End(); run.Status != StatusSucceeded || run.ID != started.ID || run.FinishedAt == nil {
			t.Errorf("the %s watcher's end: %+v", name, run)
		}
		if lines, err := w.Next(context.Background()); len(lines) != 0 || !errors.Is(err, io.EOF) {
			t.Errorf("Next after the end: %v, %v", lines, err)
		}
	}
}

func firstDifference(got, want []line) string {
	for i := range min(len(got), len(want)) {
		if got[i] != want[i] {
			return fmt.Sprintf("line %d differs", i+1)
		}
	}
	return fmt.Sprintf("lengths %d and %d", len(got), len(want))
}

// Acceptance: a watcher that stops reading does not delay the run's end,
// nor another watcher. It can still read everything afterwards.
func TestWatcherThatStopsReadingHoldsUpNothing(t *testing.T) {
	f := newFixture(t)
	ansibletest.StandIn(t, "ansible-playbook", `#!/bin/sh
if [ "$1" = "--version" ]; then
  echo "ansible-playbook [core 2.99.1]"
  exit 0
fi
awk 'BEGIN { for (i = 1; i <= 200000; i++) printf "ok: [web-1] => a line of output, number %d\n", i }'
`)
	started, err := f.svc.Start(context.Background(), f.request(t, "playbooks/ping.yml", "", local(1, "web-1")))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	stopped := watch(t, f.svc, started.ID)
	first, err := stopped.Next(context.Background())
	if err != nil || len(first) == 0 {
		t.Fatalf("first Next: %d parts, %v", len(first), err)
	}
	reading := collect(context.Background(), watch(t, f.svc, started.ID))

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	ended, err := f.svc.Wait(ctx, started.ID)
	if err != nil {
		t.Fatalf("the run did not end while a watcher had stopped reading: %v", err)
	}
	want := splitLines(f.output(t, started.ID))
	if len(want) != 200000 {
		t.Fatalf("output.log has %d lines", len(want))
	}
	if got := reading.result(t); !slices.Equal(got, want) {
		t.Errorf("the reading watcher got %d lines: %s", len(got), firstDifference(got, want))
	}
	if got := collect(context.Background(), stopped, first...).result(t); !slices.Equal(got, want) {
		t.Errorf("the stopped watcher got %d lines: %s", len(got), firstDifference(got, want))
	}
	if stopped.End().Status != ended.Status {
		t.Errorf("end %s, want %s", stopped.End().Status, ended.Status)
	}
}

// watchersIn counts the goroutines in a Watcher's method.
func watchersIn() int {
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
		if strings.Contains(g, "runs.(*Watcher)") {
			count++
		}
	}
	return count
}

// Acceptance: no goroutine is left behind after watchers leave, whether
// they leave mid-run or the run ends first.
func TestWatchersLeaveNoGoroutine(t *testing.T) {
	f := newFixture(t)
	g := newGatedPlaybook(t, 0, "first\n", "second\n"+recapWeb1)
	t.Cleanup(g.openAll(t))
	started, err := f.svc.Start(context.Background(), f.request(t, "playbooks/ping.yml", "", local(1, "web-1")))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	g.open(t, 0)
	var leaving []*collector
	var cancels []context.CancelFunc
	for range 5 {
		ctx, cancel := context.WithCancel(context.Background())
		cancels = append(cancels, cancel)
		c := collect(ctx, watch(t, f.svc, started.ID))
		c.waitFor(t, 1)
		leaving = append(leaving, c)
	}
	staying := collect(context.Background(), watch(t, f.svc, started.ID))
	staying.waitFor(t, 1)
	// Each goes back into Next once it has its first line.
	deadline := time.Now().Add(10 * time.Second)
	for watchersIn() != 6 {
		if time.Now().After(deadline) {
			t.Fatalf("%d goroutines wait in a Watcher, want 6", watchersIn())
		}
		time.Sleep(10 * time.Millisecond)
	}
	for i, c := range leaving {
		cancels[i]()
		select {
		case <-c.done:
		case <-time.After(10 * time.Second):
			t.Fatal("a watcher whose context ended is still waiting")
		}
		if !errors.Is(c.err, context.Canceled) {
			t.Errorf("Next: %v, want context.Canceled", c.err)
		}
	}
	g.open(t, 1)
	if got := staying.result(t); len(got) != 4 {
		t.Errorf("the staying watcher got %+v", got)
	}
	if n := watchersIn(); n != 0 {
		t.Errorf("%d goroutines are still in a Watcher", n)
	}
}

// endedWatcher is a Watcher of a run that ended with content as its log.
func endedWatcher(t *testing.T, content string) *Watcher {
	t.Helper()
	path := filepath.Join(t.TempDir(), "output.log")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	w := &Watcher{f: f, buf: make([]byte, utf8.UTFMax+readSize), ended: true, run: Run{Status: StatusFailed}}
	t.Cleanup(func() { w.Close() })
	return w
}

// The lines of a log as a Watcher of an ended run reads them.
func linesOf(t *testing.T, content string) []line {
	t.Helper()
	w := endedWatcher(t, content)
	got := collect(context.Background(), w).result(t)
	if w.End().Status != StatusFailed {
		t.Errorf("End: %+v", w.End())
	}
	return got
}

func TestWatcherSplitsLines(t *testing.T) {
	t.Parallel()
	for content, want := range map[string][]string{
		"":                                 nil,
		"\n":                               {""},
		"a\n\nb\r\nc":                      {"a", "", "b", "c"},
		"a\rb\n\r\n":                       {"a\rb", ""},
		"no line ending\r":                 {"no line ending\r"},
		"\xff not utf-8\n":                 {"\xff not utf-8"},
		"ends inside a character \xe6\x97": {"ends inside a character \xe6\x97"},
		strings.Repeat("x\n", 3):           {"x", "x", "x"},
		"tail\n" + "last one there":        {"tail", "last one there"},
	} {
		var got []string
		for i, l := range linesOf(t, content) {
			if l.N != i+1 {
				t.Errorf("%q: line %d numbered %d", content, i+1, l.N)
			}
			got = append(got, l.Text)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%q: lines %q, want %q", content, got, want)
		}
	}
}

// across adds filler to the line under way in b, then s, placed so that a
// read of output.log ends after the first k bytes of s.
func across(b *strings.Builder, s string, k int) {
	end := (b.Len() + k + readSize - 1) / readSize * readSize
	b.WriteString(strings.Repeat("x", end-k-b.Len()))
	b.WriteString(s)
}

// A line of any length comes whole, however the reads of output.log cut
// it: through a character, a "\r\n" or an invalid byte, and over 1 MiB.
// Each part, encoded as JSON on its own, reads as the line encoded at once
// (checked by collector).
func TestWatcherSendsLongLinesWhole(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	for _, c := range []struct {
		s string
		k int
	}{
		{"日\n", 1}, {"日\n", 2},
		{"🙂\n", 1}, {"🙂\n", 2}, {"🙂\n", 3},
		{"\u2028 <&>\n", 1},
		{"\r\n", 1},
		{"\rx\n", 1},
		{"\r\r\n", 1}, {"\r\r\n", 2},
		// The start of a character, then no more of it.
		{"\xe6\x97\n", 2}, {"\xe6\x97x\n", 2}, {"\xe6\x97\xff\n", 2}, {"\xf0\x9f\x99\r\n", 3},
		{"\x97\x97\x97\x97\n", 3},
		{"\n\n", 1},
	} {
		across(&b, c.s, c.k)
	}
	// 1,048,580 bytes, and a line of several MiB whose characters fall
	// across reads at every offset.
	b.WriteString(strings.Repeat("é", 524290) + "\n")
	b.WriteString(strings.Repeat("日本語 🙂 é \" \\ <b> ", 200000) + "\r\n")
	// The last line has no line ending and stops inside a character.
	b.WriteString("the end \r\xf0\x9f")
	content := b.String()

	want := splitLines(content)
	if got := linesOf(t, content); !slices.Equal(got, want) {
		t.Errorf("got %d lines, want the %d of the log: %s", len(got), len(want), firstDifference(got, want))
	}
}

// A watcher whose context ends stops at once, though output.log has much
// more to read and no line ending in it.
func TestWatcherThatLeavesStopsReading(t *testing.T) {
	t.Parallel()
	content := strings.Repeat("x", 8<<20)
	offset := func(w *Watcher) int64 {
		at, err := w.f.Seek(0, io.SeekCurrent)
		if err != nil {
			t.Fatal(err)
		}
		return at
	}
	left := errors.New("the watcher left")

	w := endedWatcher(t, content)
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(left)
	if parts, err := w.Next(ctx); len(parts) != 0 || !errors.Is(err, left) {
		t.Errorf("Next after the watcher left: %d parts, %v", len(parts), err)
	}
	if at := offset(w); at != 0 {
		t.Errorf("a watcher that had left read %d bytes", at)
	}

	w = endedWatcher(t, content)
	ctx, cancel = context.WithCancelCause(context.Background())
	parts, err := w.Next(ctx)
	if err != nil || len(parts) != 1 || !parts[0].Start || parts[0].End || len(parts[0].Text) != readSize {
		t.Fatalf("first Next: %d parts, %v", len(parts), err)
	}
	cancel(left)
	if parts, err := w.Next(ctx); len(parts) != 0 || !errors.Is(err, left) {
		t.Errorf("Next after the watcher left: %d parts, %v", len(parts), err)
	}
	if at := offset(w); at != readSize {
		t.Errorf("the watcher read %d bytes, want one read of %d", at, readSize)
	}
}

// A run that ended before Ansible started has no lines, and its end.
func TestWatchRunThatNeverStarted(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	svc, err := New(f.db.DB(), Config{DataDir: f.data, KnownHostsFile: filepath.Join(f.data, "known_hosts"), Source: failingSource{}})
	if err != nil {
		t.Fatal(err)
	}
	run, err := svc.Start(context.Background(), f.request(t, "playbooks/ping.yml", "", local(4, "this-mac")))
	if err == nil {
		t.Fatal("Start returned no error")
	}
	w := watch(t, svc, run.ID)
	if got := collect(context.Background(), w).result(t); len(got) != 0 {
		t.Errorf("lines %+v", got)
	}
	if w.End().Status != StatusFailed {
		t.Errorf("End: %+v", w.End())
	}
	if _, err := svc.Watch(context.Background(), 99); !errors.Is(err, ErrNotFound) {
		t.Errorf("Watch of an unknown run: %v", err)
	}
}

// A run that another Service started, such as one from before a restart,
// is watched by reading its log and asking its record for its end.
func TestWatchRunAnotherServiceFollows(t *testing.T) {
	f := newFixture(t)
	g := newGatedPlaybook(t, 0, "first\n", "second\n"+recapWeb1)
	t.Cleanup(g.openAll(t))
	other, err := New(f.db.DB(), Config{DataDir: f.data, KnownHostsFile: filepath.Join(f.data, "known_hosts"), Source: f.repos})
	if err != nil {
		t.Fatal(err)
	}
	started, err := f.svc.Start(context.Background(), f.request(t, "playbooks/ping.yml", "", local(1, "web-1")))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	w := watch(t, other, started.ID)
	if w.a != nil {
		t.Fatal("the other Service follows the run")
	}
	c := collect(context.Background(), w)
	g.open(t, 0)
	c.waitFor(t, 1)
	g.open(t, 1)
	if got, want := c.result(t), splitLines("first\nsecond\n"+recapWeb1); !slices.Equal(got, want) {
		t.Errorf("lines %+v, want %+v", got, want)
	}
	if w.End().Status != StatusSucceeded {
		t.Errorf("End: %+v", w.End())
	}
}

// An output.log replaced by a link is not read.
func TestWatchRefusesALinkedLog(t *testing.T) {
	f := newFixture(t)
	ansibletest.StandIn(t, "ansible-playbook", "#!/bin/sh\n[ \"$1\" = \"--version\" ] && echo 'ansible-playbook [core 2.99.1]'\nexit 0\n")
	run := f.run(t, f.request(t, "playbooks/ping.yml", "", local(1, "web-1")))
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(f.svc.OutputPath(run.ID)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, f.svc.OutputPath(run.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Watch(context.Background(), run.ID); !errors.Is(err, ErrOutputUnreadable) {
		t.Errorf("Watch: %v, want ErrOutputUnreadable", err)
	}
}
