package runs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
	"unicode/utf8"
)

// Part is a piece of one line of a run's output. Each line comes whole, as
// one or more parts in order: its first part has Start set and its last
// has End set. Lines come in parts so that a watcher holds one read of
// output.log at a time, however long a line a playbook prints.
type Part struct {
	// N numbers the lines from 1.
	N int
	// Text is the next piece of the line, which leaves out the line
	// ending, "\n" or "\r\n". A piece never ends inside a UTF-8 character
	// that the rest of the line completes, so each piece can be encoded on
	// its own.
	Text  string
	Start bool
	End   bool
}

// readSize is how much of output.log a watcher reads at a time, and so
// bounds the text that Next returns at once.
const readSize = 32 << 10

// pollInterval is how often a watcher of a run that this Service is not
// following checks the run's record for its end.
const pollInterval = time.Second

// Watcher reads one run's output from its first line, and the rest as
// Ansible prints it. Each watcher reads output.log on its own, and the run
// only tells watchers that the log grew, without waiting for them: a
// watcher that falls behind or stops holds up neither the run nor other
// watchers. A Watcher starts no goroutine. It is for one goroutine at a
// time.
type Watcher struct {
	s  *Service
	id int64
	// a is the run while this Service follows it, or nil.
	a *active
	// f is output.log, once it exists.
	f *os.File
	// buf[:held] holds what the last read left for the next: see carry.
	buf  []byte
	held int
	// n is the number of the last line started, and inLine is set while
	// that line has not ended.
	n      int
	inLine bool
	// ended is set once the run has ended, so that what output.log holds
	// is all there will be.
	ended bool
	// done is set once Next has returned every line.
	done bool
	run  Run
}

// Watch starts watching a run's output. The caller closes the Watcher.
// Errors: ErrNotFound, and ErrOutputUnreadable when output.log is not the
// file mangest wrote.
func (s *Service) Watch(ctx context.Context, id int64) (*Watcher, error) {
	run, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	w := &Watcher{s: s, id: id, buf: make([]byte, utf8.UTFMax+readSize)}
	if run.Status == StatusRunning {
		// Looked up after the record was read: a run this Service started
		// is in active from before it is recorded as running until after
		// it is recorded as ended. Not finding it means the run has ended
		// since, or that this Service is not following it, and Next asks
		// the record.
		s.mu.Lock()
		w.a = s.active[id]
		s.mu.Unlock()
	} else {
		w.ended, w.run = true, run
	}
	if err := w.open(); err != nil {
		return nil, err
	}
	return w, nil
}

// Next waits for output that the watcher has not had yet, and returns it
// in order, as parts of lines: at most one read of output.log at a time.
// Once the run has ended and every line has been returned, it returns
// io.EOF, and End returns the run as it ended. It returns ctx's cause as
// soon as ctx ends, even while output.log has more to read.
func (w *Watcher) Next(ctx context.Context) ([]Part, error) {
	for {
		if w.done {
			return nil, io.EOF
		}
		// A watcher that left stops here, rather than read on through
		// output that nobody will get.
		if err := context.Cause(ctx); err != nil {
			return nil, err
		}
		// Taken before reading, so growth after the read wakes the wait
		// below.
		var grew <-chan struct{}
		if w.a != nil && !w.ended {
			grew = w.a.grew.wait()
			select {
			case <-w.a.done:
				// Ansible's output is all in output.log before done is
				// closed.
				w.ended = true
			default:
			}
		}
		if err := w.open(); err != nil {
			return nil, err
		}
		parts, more, err := w.read()
		if err != nil {
			return nil, err
		}
		if len(parts) > 0 {
			return parts, nil
		}
		if more {
			continue
		}
		if w.ended {
			return w.finish(ctx)
		}
		if w.a == nil {
			run, err := w.s.Get(ctx, w.id)
			if err != nil {
				return nil, err
			}
			if run.Status != StatusRunning {
				// Read once more: the log may have grown before the end.
				w.ended, w.run = true, run
				continue
			}
			t := time.NewTimer(pollInterval)
			select {
			case <-t.C:
			case <-ctx.Done():
				t.Stop()
				return nil, context.Cause(ctx)
			}
			continue
		}
		select {
		case <-grew:
		case <-w.a.done:
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		}
	}
}

// End returns the run as it ended, once Next has returned io.EOF.
func (w *Watcher) End() Run { return w.run }

// Close closes output.log.
func (w *Watcher) Close() error {
	if w.f == nil {
		return nil
	}
	return w.f.Close()
}

// open opens output.log when the watcher has not yet and the run has one.
// The open file stays the one mangest writes to, even if a playbook later
// puts something else under its name.
func (w *Watcher) open() error {
	if w.f != nil || w.a != nil && !w.a.logged.Load() {
		return nil
	}
	dir, err := w.s.openRunDir(w.id)
	if err == nil {
		defer dir.Close()
		w.f, _, err = openNoFollow(dir, "output.log", false)
	}
	switch {
	case err == nil, errors.Is(err, errMissing):
		return nil
	case errors.Is(err, errLeaves), errors.Is(err, errNotKind):
		return ErrOutputUnreadable
	}
	return fmt.Errorf("output of run %d: %w", w.id, err)
}

// read reads the next part of output.log and returns the parts of lines
// it holds. more is false when there was nothing new to read.
func (w *Watcher) read() (parts []Part, more bool, err error) {
	if w.f == nil {
		return nil, false, nil
	}
	n, err := w.f.Read(w.buf[w.held : w.held+readSize])
	if n == 0 {
		if err == nil || errors.Is(err, io.EOF) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("read the output of run %d: %w", w.id, err)
	}
	p := w.buf[:w.held+n]
	for {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			break
		}
		parts = append(parts, w.part(bytes.TrimSuffix(p[:i], []byte("\r")), true))
		p = p[i+1:]
	}
	keep := carry(p)
	if len(p) > keep {
		parts = append(parts, w.part(p[:len(p)-keep], false))
	}
	w.held = copy(w.buf, p[len(p)-keep:])
	return parts, true, nil
}

// part returns the next part of the current line, or starts a line.
func (w *Watcher) part(text []byte, end bool) Part {
	start := !w.inLine
	if start {
		w.n++
	}
	w.inLine = !end
	return Part{N: w.n, Text: string(text), Start: start, End: end}
}

// carry returns how many bytes at the end of b, a line with no line ending
// yet, wait for the next read: a "\r" that may begin a "\r\n" line ending,
// or the start of a character that the next read may complete.
func carry(b []byte) int {
	if len(b) > 0 && b[len(b)-1] == '\r' {
		return 1
	}
	// Every byte that is not a continuation byte starts a character, or is
	// one invalid byte. Only the last of them can be cut short.
	for i := len(b) - 1; i >= 0 && i > len(b)-utf8.UTFMax; i-- {
		if utf8.RuneStart(b[i]) {
			if utf8.FullRune(b[i:]) {
				return 0
			}
			return len(b) - i
		}
	}
	return 0
}

// finish is called once the run has ended and output.log is read to its
// end. A last line with no line ending is still a line, and what was held
// for the next read ends it.
func (w *Watcher) finish(ctx context.Context) ([]Part, error) {
	if w.a != nil {
		run, err := w.s.Get(ctx, w.id)
		if err != nil {
			return nil, err
		}
		if run.Status == StatusRunning {
			return nil, fmt.Errorf("run %d ended, but mangest could not record its end", w.id)
		}
		w.run = run
	}
	w.done = true
	if w.inLine || w.held > 0 {
		p := w.part(w.buf[:w.held], true)
		w.held = 0
		return []Part{p}, nil
	}
	return nil, io.EOF
}
