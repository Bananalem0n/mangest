package schedules

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

// syncBuffer is a log the loop writes while the test reads it.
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

// A look for due starts that fails is written to
// the log, not dropped.
func TestStartLoopLogsWhatTickReturns(t *testing.T) {
	t.Parallel()
	f := newFixture(t, at("2026-12-12T09:30:00Z"))
	f.create(t, f.owner, Input{CronExpr: "@hourly"})
	if _, err := f.db.DB().Exec(`DROP TABLE task_schedules`); err != nil {
		t.Fatal(err)
	}
	var out syncBuffer
	f.svc.SetLogger(slog.New(slog.NewTextHandler(&out, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		f.svc.StartLoop(ctx, 5*time.Millisecond)
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(out.String(), "task_schedules") && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	if got := out.String(); !strings.Contains(got, "level=WARN") || !strings.Contains(got, "task_schedules") {
		t.Errorf("log = %q, want the failed look written as a warning with its error", got)
	}
}
