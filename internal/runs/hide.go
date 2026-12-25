package runs

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
)

// HiddenKeyLine stands in a run's output for a private key block
// (docs/api-slice-2.md, "What mangest hides in output").
const HiddenKeyLine = "[private key hidden]"

// maxKeyBlock bounds what one private key block hides, counted from its
// BEGIN marker: a BEGIN line whose END line never comes would otherwise hide
// the rest of the run. PEM private keys are far smaller; a 16384-bit RSA key
// is about 12 KiB.
const maxKeyBlock = 64 << 10

// maxHeldLine is how much of a line that has not ended is held back, so
// that the part of a BEGIN line before its marker can be hidden with the
// block. Past it, the line goes on as it arrives, less a last few bytes
// that could start a marker, so that watchers get a long line before it
// ends. A BEGIN marker further in than this keeps the text before it, as a
// line of its own: what is hidden does not depend on how writes cut the
// output.
const maxHeldLine = 1 << 10

// A label is what comes between BEGIN or END and PRIVATE KEY: "RSA ",
// "OPENSSH ", "ENCRYPTED " or none. PGP's ends in " BLOCK".
const maxLabel = 32

var (
	keyBegin = keyMarker("BEGIN")
	keyEnd   = keyMarker("END")
)

func keyMarker(word string) *regexp.Regexp {
	return regexp.MustCompile(fmt.Sprintf(`-----%s [A-Z0-9 ]{0,%d}PRIVATE KEY(?: BLOCK)?-----`, word, maxLabel))
}

// maxMarker is the length of the longest BEGIN or END marker. A search
// that goes on in the next write starts this many bytes, less one, back.
const maxMarker = len("-----BEGIN ") + maxLabel + len("PRIVATE KEY BLOCK-----")

// markerStart is where the end of b could begin a BEGIN marker that more
// bytes would complete, or len(b) if it cannot. b holds no whole marker.
func markerStart(b []byte) int {
	for i := max(0, len(b)-(maxMarker-1)); i < len(b); i++ {
		if b[i] == '-' && couldBeginMarker(b[i:]) {
			return i
		}
	}
	return len(b)
}

// couldBeginMarker reports whether s, shorter than maxMarker, could be the
// start of a BEGIN marker. It errs towards yes: what it lets through is
// only held a little longer.
func couldBeginMarker(s []byte) bool {
	const head = "-----BEGIN "
	if len(s) <= len(head) {
		return head[:len(s)] == string(s)
	}
	if string(s[:len(head)]) != head {
		return false
	}
	for _, c := range s[len(head):] {
		if c != ' ' && c != '-' && (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// keyHider takes output as it arrives, cut anywhere, and passes it on with
// each private key block replaced by one line, HiddenKeyLine. A block runs
// from the line that holds a BEGIN marker through the line that holds an
// END marker after it, and hides at most maxKeyBlock bytes from the BEGIN
// marker on. The part of the BEGIN line before its marker is hidden too
// when it is at most maxHeldLine bytes; a longer one ends as a line of its
// own. A block can be on one line, as when Ansible prints a key inside a
// JSON string.
//
// It is for one goroutine at a time.
type keyHider struct {
	// out gathers what one write passes on.
	out []byte
	// line holds the bytes of the line under way that are not passed on
	// yet, and passed counts those that were.
	line   []byte
	passed int

	// hiding is set inside a block. hidden counts the bytes it hid, from
	// the BEGIN marker on, and ended is set once its END marker was seen:
	// it then hides on to the end of that line.
	hiding bool
	hidden int
	ended  bool
	// tail holds the last bytes hidden while looking for the END marker,
	// for one that a write cuts; scan is where they are searched.
	tail, scan []byte
}

// write takes the next bytes of output, and returns what can be passed on
// now. What it returns is valid until the next call.
func (h *keyHider) write(p []byte) []byte {
	h.out = h.out[:0]
	for len(p) > 0 {
		if h.hiding {
			p = h.hide(p)
		} else {
			p = h.pass(p)
		}
	}
	return h.out
}

// flush returns what is left once the output has ended: a last line with
// no line ending, or the stand-in line of a block that was cut off.
func (h *keyHider) flush() []byte {
	h.out = h.out[:0]
	if h.hiding {
		h.endBlock()
	} else {
		h.out = append(h.out, h.line...)
	}
	h.line, h.passed = h.line[:0], 0
	return h.out
}

// pass reads output outside a block, and returns what it did not read.
func (h *keyHider) pass(p []byte) []byte {
	if len(h.line) == 0 {
		// Up to the line of the first BEGIN marker, whole lines go on at
		// once.
		end := len(p)
		if loc := keyBegin.FindIndex(p); loc != nil {
			end = loc[0]
		}
		if i := bytes.LastIndexByte(p[:end], '\n'); i >= 0 {
			h.out = append(h.out, p[:i+1]...)
			h.passed = 0
			return p[i+1:]
		}
	}
	seg, rest := p, p[len(p):]
	i := bytes.IndexByte(p, '\n')
	if i >= 0 {
		seg, rest = p[:i+1], p[i+1:]
	}
	// A marker that started further back would have ended in what was
	// held before, and been found then.
	from := max(0, len(h.line)-(maxMarker-1))
	h.line = append(h.line, seg...)
	if loc := keyBegin.FindIndex(h.line[from:]); loc != nil {
		at := from + loc[0]
		// A line is passed on before its maxHeldLine-th byte only where no
		// marker could start, so a marker this near the start always finds
		// the line still held, however the output was cut.
		if h.passed > 0 || at > maxHeldLine {
			h.out = append(append(h.out, h.line[:at]...), '\n')
		}
		block := append(slices.Clone(h.line[at:]), rest...)
		h.line, h.passed = h.line[:0], 0
		h.hiding = true
		return block
	}
	if i >= 0 {
		h.out = append(h.out, h.line...)
		h.line, h.passed = h.line[:0], 0
		return rest
	}
	if k := markerStart(h.line); h.passed > 0 || k > maxHeldLine {
		h.out = append(h.out, h.line[:k]...)
		h.passed += k
		h.line = append(h.line[:0], h.line[k:]...)
	}
	return rest
}

// hide reads output inside a block, and returns what it did not read.
func (h *keyHider) hide(p []byte) []byte {
	n := min(len(p), maxKeyBlock-h.hidden)
	chunk := p[:n]
	if !h.ended {
		h.scan = append(append(h.scan[:0], h.tail...), chunk...)
		if loc := keyEnd.FindIndex(h.scan); loc != nil {
			// The tail was searched before, so the marker ends in chunk.
			used := loc[1] - len(h.tail)
			h.hidden += used
			h.ended = true
			h.tail = h.tail[:0]
			return p[used:]
		}
		h.tail = append(h.tail[:0], h.scan[max(0, len(h.scan)-(maxMarker-1)):]...)
	} else if i := bytes.IndexByte(chunk, '\n'); i >= 0 {
		h.hidden += i + 1
		h.endBlock()
		return p[i+1:]
	}
	h.hidden += n
	if h.hidden >= maxKeyBlock {
		h.endBlock()
	}
	return p[n:]
}

// endBlock puts the stand-in line where the block was, and goes back to
// passing output on, at the start of a line.
func (h *keyHider) endBlock() {
	h.out = append(h.out, HiddenKeyLine+"\n"...)
	h.hiding, h.hidden, h.ended = false, 0, false
	h.tail = h.tail[:0]
}
