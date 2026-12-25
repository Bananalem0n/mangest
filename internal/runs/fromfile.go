package runs

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"mangest/internal/ansible"
)

// secretsTimeout bounds reading a followed file's secrets when a run
// starts, as it bounds reading the file for its servers.
const secretsTimeout = 2 * time.Minute

// Mask stands where a secret value of the run's inventory was in its
// output (docs/api-slice-2.md, "What mangest hides in output").
const Mask = "********"

// fromFile points call at the followed file the run's servers come from,
// in the run's copy src: the file itself, the overlay inventory and the
// settings when the file's source sets a user or key, and the file of
// their names Ansible is limited to, all in the run's folder dir. It
// returns the values to hide in the run's output. They are kept in memory
// only.
func (s *Service) fromFile(ctx context.Context, dir, src string, c checked, call *ansible.PlaybookCall) ([]string, error) {
	if !fileInside(src, c.filePath) {
		return nil, &prepareError{fmt.Sprintf("Nothing ran: the inventory %s is not a file inside the repository at commit %.12s. Make it a plain file in the repository, then start the run again.",
			c.File.Path, c.Commit)}
	}
	names := make([]string, len(c.Servers))
	for i, srv := range c.Servers {
		names[i] = srv.Name
	}
	call.Inventory = filepath.Join(src, c.filePath)
	call.Limit = filepath.Join(dir, "limit.txt")
	if err := ansible.WriteLimit(call.Limit, names); err != nil {
		return nil, err
	}
	if c.File.User != "" || c.File.KeyFile != "" {
		// The overlay is what the contract names. The settings make its
		// values win over the repository's own host_vars and group_vars,
		// which outrank any inventory (WriteSettings).
		call.Overlay = filepath.Join(dir, "overlay.yml")
		if err := ansible.WriteOverlay(call.Overlay, names, c.File.User, c.File.KeyFile); err != nil {
			return nil, err
		}
		call.Settings = filepath.Join(dir, "settings.json")
		if err := ansible.WriteSettings(call.Settings, c.File.User, c.File.KeyFile); err != nil {
			return nil, err
		}
	}
	if call.VaultFile == "" {
		call.VaultFile = filepath.Join(dir, "unusable-vault-password")
		if err := ansible.WriteVaultFile(call.VaultFile); err != nil {
			return nil, err
		}
	}
	secrets, err := ansible.InventorySecrets(ctx, ansible.ListCall{
		Dir:       src,
		File:      filepath.ToSlash(c.filePath),
		Config:    call.Config,
		VaultFile: call.VaultFile,
		Timeout:   secretsTimeout,
	})
	if err != nil {
		var ol *ansible.OutsideLinkError
		if errors.As(err, &ol) {
			return nil, &prepareError{fmt.Sprintf("Nothing ran: at commit %.12s the repository has a link, %q, to a folder outside it, where Ansible could read inventory variables that mangest cannot hide. Remove the link, then start the run again.",
				c.Commit, ol.Path)}
		}
		var le *ansible.ListError
		if errors.As(err, &le) {
			return nil, &prepareError{fmt.Sprintf("Nothing ran: mangest could not read the inventory %s at commit %.12s, so it could not hide its secrets in the output. Check the file in the repository, then start the run again.",
				c.File.Path, c.Commit)}
		}
		return nil, fmt.Errorf("read the inventory's secrets: %w", err)
	}
	return secrets, nil
}

// valueHider puts Mask where one of its values is in the output. A value
// is looked for as it is and as it is written inside a JSON string, with
// non-ASCII characters escaped or not (pyJSONInner). It holds back the end
// of a write that could be the start of a value, until the next write
// says.
//
// It is for one goroutine at a time.
type valueHider struct {
	// values are longest first, so a value that holds a shorter one is
	// hidden whole.
	values []string
	first  [256]bool
	held   []byte
	out    []byte
}

// newValueHider returns nil, which hides nothing, when there is no value.
func newValueHider(values []string) *valueHider {
	set := map[string]bool{}
	for _, v := range values {
		if v == "" {
			continue
		}
		set[v] = true
		set[pyJSONInner(v, true)] = true
		set[pyJSONInner(v, false)] = true
	}
	if len(set) == 0 {
		return nil
	}
	h := &valueHider{}
	for v := range set {
		h.values = append(h.values, v)
		h.first[v[0]] = true
	}
	slices.SortFunc(h.values, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	return h
}

// pyJSONInner is v as Python's json module writes it between the quotes of
// a JSON string, with ensure_ascii as ascii. Ansible's stdout callback
// prints results with ensure_ascii off, so a non-ASCII character stays as
// it is while a quote is escaped; other places print with it on.
func pyJSONInner(v string, ascii bool) string {
	var b strings.Builder
	for _, r := range v {
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\b':
			b.WriteString(`\b`)
		case r == '\f':
			b.WriteString(`\f`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20 || ascii && r > 0x7e:
			if r > 0xffff {
				r -= 0x10000
				fmt.Fprintf(&b, `\u%04x\u%04x`, 0xd800+(r>>10), 0xdc00+(r&0x3ff))
			} else {
				fmt.Fprintf(&b, `\u%04x`, r)
			}
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// write takes the next bytes of output, and returns what can be passed on
// now. What it returns is valid until the next call.
func (h *valueHider) write(p []byte) []byte {
	if h == nil {
		return p
	}
	return h.scan(append(h.held, p...), false)
}

// scan hides the values in data, the held bytes and those just written.
// Unless the output has ended (final), it holds back from the first place
// a value could start but has not been seen whole.
func (h *valueHider) scan(data []byte, final bool) []byte {
	h.out = h.out[:0]
	i := 0
scan:
	for i < len(data) {
		if !h.first[data[i]] {
			i++
			continue
		}
		rest := data[i:]
		partial := false
		for _, v := range h.values {
			if len(rest) < len(v) {
				partial = partial || !final && strings.HasPrefix(v, string(rest))
				continue
			}
			if string(rest[:len(v)]) != v {
				continue
			}
			if partial {
				// A longer value may start here: wait for the rest.
				break
			}
			h.out = append(append(h.out, data[:i]...), Mask...)
			data, i = rest[len(v):], 0
			continue scan
		}
		if partial {
			h.out = append(h.out, data[:i]...)
			h.held = append(h.held[:0:0], rest...)
			return h.out
		}
		i++
	}
	h.out = append(h.out, data...)
	h.held = h.held[:0]
	return h.out
}

// flush returns what is held, values hidden, once the output has ended.
func (h *valueHider) flush() []byte {
	if h == nil {
		return nil
	}
	held := h.held
	h.held = nil
	return h.scan(held, true)
}

// hide returns s, a whole text, with its values hidden the way write
// hides them. It leaves what write holds back alone.
func (h *valueHider) hide(s string) string {
	if h == nil {
		return s
	}
	var b strings.Builder
	i := 0
next:
	for i < len(s) {
		if h.first[s[i]] {
			for _, v := range h.values {
				if strings.HasPrefix(s[i:], v) {
					b.WriteString(Mask)
					i += len(v)
					continue next
				}
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}
