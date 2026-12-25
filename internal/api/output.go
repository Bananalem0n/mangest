package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"mangest/internal/runs"
)

// defaultLiveWriteTimeout is how long a watcher of the live output may
// take to accept what is sent before it is dropped. Without a limit, a
// watcher that stops reading would keep its request open for good.
const defaultLiveWriteTimeout = time.Minute

// liveOutput answers with the run's output as Server-Sent Events, the way
// docs/api.md, section Live output, describes: one line event per line,
// from the first, then the lines as Ansible prints them, then one end
// event with the run's final status. The run never waits for a watcher:
// each one reads the run's log on its own (see runs.Watcher).
func (s *Server) liveOutput(w http.ResponseWriter, r *http.Request, id int64) error {
	ctx := r.Context()
	watch, err := s.runs.Watch(ctx, id)
	switch {
	case errors.Is(err, runs.ErrOutputUnreadable):
		s.log.Error("run output not read", "run", id, "error", err)
		return errOutputUnreadable
	case err != nil:
		return runError(err)
	}
	defer watch.Close()

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return nil
	}
	rc := http.NewResponseController(w)
	// The connection may serve another request once this one ends, and
	// net/http does not clear a deadline it did not set.
	defer func() { _ = rc.SetWriteDeadline(time.Time{}) }()
	var buf bytes.Buffer
	send := func() error {
		// Set before writing: a write can block as well as a flush.
		if err := rc.SetWriteDeadline(time.Now().Add(s.liveWriteTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}
		if _, err := w.Write(buf.Bytes()); err != nil {
			return err
		}
		buf.Reset()
		return rc.Flush()
	}
	// The headers go out at once, so a watcher knows the stream is open
	// before the first line.
	if err := send(); err != nil {
		return nil
	}
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	var text textEncoder
	for {
		parts, err := watch.Next(ctx)
		if errors.Is(err, io.EOF) {
			buf.WriteString("event: end\ndata: ")
			if err := enc.Encode(endEvent{Status: watch.End().Status}); err != nil {
				s.log.Error("run output stream cut short", "run", id, "error", err)
				return nil
			}
			buf.WriteString("\n")
			_ = send()
			return nil
		}
		if err != nil {
			// Once the status is sent, a failure can only cut the stream
			// short. The watcher sees no end event, and can ask again.
			if ctx.Err() == nil {
				s.log.Error("run output stream cut short", "run", id, "error", err)
			}
			return nil
		}
		// A long line goes out over several sends, as one event: a client
		// takes an event only once its blank line has come.
		for _, p := range parts {
			if p.Start {
				n := strconv.Itoa(p.N)
				buf.WriteString("id: " + n + "\nevent: line\ndata: {\"n\":" + n + ",\"text\":\"")
			}
			if err := text.write(&buf, p.Text); err != nil {
				s.log.Error("run output stream cut short", "run", id, "error", err)
				return nil
			}
			if p.End {
				buf.WriteString("\"}\n\n")
			}
		}
		if err := send(); err != nil {
			// The watcher left, or stopped reading.
			return nil
		}
	}
}

type endEvent struct {
	Status string `json:"status"`
}

// textEncoder writes text the way encoding/json writes it inside a
// string. A runs.Part never ends inside a character, so the parts of a
// line, written one by one, read as the whole line written at once.
type textEncoder struct {
	buf bytes.Buffer
	enc *json.Encoder
}

func (e *textEncoder) write(w *bytes.Buffer, text string) error {
	if e.enc == nil {
		e.enc = json.NewEncoder(&e.buf)
		e.enc.SetEscapeHTML(false)
	}
	e.buf.Reset()
	if err := e.enc.Encode(text); err != nil {
		return err
	}
	// Encode wrote the text quoted, then a newline.
	b := e.buf.Bytes()
	w.Write(b[1 : len(b)-2])
	return nil
}
