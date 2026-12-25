package runs

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"strings"

	"mangest/internal/ansible"
)

// maxSummaryLine bounds the part of one output line kept to read the
// summary from. Summary lines are short; a longer line is still written to
// the log in full.
const maxSummaryLine = 64 << 10

// output takes Ansible's output as it arrives. It hides private key
// blocks, writes each line to the run's output.log as soon as it ends (a
// long one in pieces), tells the run's watchers that the log grew, and
// reads the end-of-run summary from each line, and in a dry run the tasks
// that ran for real. exec calls Write from one goroutine at a time, and the
// run reads what was read only after Ansible's output has closed. Watchers
// read output.log themselves, so nothing here waits for them, and a key
// never reaches them.
//
// The summary and the tasks are read before the inventory's secret values
// are hidden: a value can be any text, such as "failed" or a server's
// name, and hiding it would change what the summary says. What is read is
// hidden (hideText) before anyone sees it. The summary is also saved, as
// counts by position only (summaryFile), for a restart to read.
type output struct {
	log      *os.File
	grew     *signal
	writeErr error
	recap    ansible.Recap
	// tasks is nil unless the run is a dry run.
	tasks *ansible.RealTasks
	hide  keyHider
	// values hides the inventory's secret values, after hide. It is nil
	// for a run that has none.
	values *valueHider
	// dir is the run's folder, where summaryFile is saved for names, the
	// chosen servers in position order, once Ansible's summary is whole.
	// It is "" when no summary is saved.
	dir        string
	names      []string
	summaryErr error
	line       []byte
	// tooLong is set while the current line is longer than maxSummaryLine.
	tooLong bool
	// keyRefused holds the hosts Ansible reported unreachable because ssh
	// refused them over their host key.
	keyRefused map[string]bool
}

func (o *output) Write(p []byte) (int, error) {
	o.pass(o.hide.write(p))
	return len(p), nil
}

// pass reads p, output with its keys hidden, and writes it to the log
// with the inventory's secret values hidden too.
func (o *output) pass(p []byte) {
	o.scan(p)
	o.show(o.values.write(p))
}

// show writes p, output with its keys and secrets hidden, to the log.
func (o *output) show(p []byte) {
	if len(p) == 0 {
		return
	}
	if o.writeErr == nil {
		// A failed write is remembered, not returned: returning it would
		// close Ansible's output and stop it at its next line.
		_, o.writeErr = o.log.Write(p)
	}
	o.grew.notify()
}

// scan reads each line p ends.
func (o *output) scan(p []byte) {
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			o.add(p)
			return
		}
		o.add(p[:i])
		if !o.tooLong {
			o.read(string(o.line))
		}
		o.line, o.tooLong = o.line[:0], false
		p = p[i+1:]
	}
}

// hideText returns texts, read from the output before its secret values
// were hidden, with them hidden.
func (o *output) hideText(texts []string) []string {
	if o.values == nil || texts == nil {
		return texts
	}
	out := make([]string, len(texts))
	for i, t := range texts {
		out[i] = o.values.hide(t)
	}
	return out
}

// read takes one whole line of no more than maxSummaryLine bytes. A longer
// line, such as a task banner with a name that long, is not read.
func (o *output) read(line string) {
	ended := o.recap.Ended()
	o.recap.Line(line)
	if !ended && o.recap.Ended() && o.dir != "" {
		hosts, _ := o.recap.Hosts()
		if err := saveSummary(o.dir, o.names, hosts); err != nil {
			o.summaryErr = err
		}
	}
	if o.tasks != nil {
		o.tasks.Line(line)
	}
	if host, ok := hostKeyRefusal(line); ok {
		if o.keyRefused == nil {
			o.keyRefused = map[string]bool{}
		}
		o.keyRefused[host] = true
	}
}

// hostKeyRefusal reads a line of Ansible's default output such as
// `fatal: [web-1]: UNREACHABLE! => {..."Host key verification failed."...}`
// and returns the host when ssh refused it over its host key.
func hostKeyRefusal(line string) (string, bool) {
	rest, ok := strings.CutPrefix(line, "fatal: [")
	if !ok {
		return "", false
	}
	host, rest, ok := strings.Cut(rest, "]: UNREACHABLE!")
	if !ok || host == "" {
		return "", false
	}
	l := strings.ToLower(rest)
	if !strings.Contains(l, "host key verification failed") && !strings.Contains(l, "remote host identification has changed") {
		return "", false
	}
	// A delegated task names "host -> delegate"; the host is the server.
	host, _, _ = strings.Cut(host, " -> ")
	return host, true
}

// readLines passes each line of r to read as output does: whole lines of
// no more than maxSummaryLine bytes, without their line ending, and not a
// last line that has none.
func readLines(r io.Reader, read func(string)) error {
	br := bufio.NewReader(r)
	var (
		line    []byte
		tooLong bool
	)
	for {
		chunk, err := br.ReadSlice('\n')
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		ended := err == nil
		if ended {
			chunk = chunk[:len(chunk)-1]
		}
		if !tooLong {
			if len(line)+len(chunk) > maxSummaryLine {
				line, tooLong = line[:0], true
			} else {
				line = append(line, chunk...)
			}
		}
		if ended {
			if !tooLong {
				read(string(line))
			}
			line, tooLong = line[:0], false
		}
	}
}

func (o *output) add(b []byte) {
	if o.tooLong {
		return
	}
	if len(o.line)+len(b) > maxSummaryLine {
		o.line, o.tooLong = o.line[:0], true
		return
	}
	o.line = append(o.line, b...)
}

// close writes what output held back, closes the log and reports whether
// all output reached it. A last line with no line ending stays out of the
// summary: Ansible was cut off in the middle of it.
func (o *output) close() error {
	o.pass(o.hide.flush())
	o.show(o.values.flush())
	err := o.writeErr
	if serr := o.log.Sync(); err == nil {
		err = serr
	}
	if cerr := o.log.Close(); err == nil {
		err = cerr
	}
	return err
}
