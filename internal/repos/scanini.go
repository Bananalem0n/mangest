package repos

import (
	"bytes"
	"fmt"
	"math/big"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The INI checks follow what Ansible core 2.21 does with the same text:
// its ini inventory plugin for inventories, and Python's configparser for
// ansible.cfg. Both read text the way Python does, so the helpers below
// split lines and trim spaces as Python's str methods do.

// pyIsSpace is Python's str.isspace for one character.
func pyIsSpace(r rune) bool { return unicode.IsSpace(r) || r >= 0x1c && r <= 0x1f }

func pyStrip(s string) string  { return strings.TrimFunc(s, pyIsSpace) }
func pyRStrip(s string) string { return strings.TrimRightFunc(s, pyIsSpace) }

// pySplitLines is Python's str.splitlines.
func pySplitLines(s string) []string {
	var lines []string
	start := 0
	for i, r := range s {
		switch r {
		case '\n', '\r', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
		default:
			continue
		}
		if r == '\n' && i > 0 && s[i-1] == '\r' {
			// The \n of a \r\n: the line ended at the \r.
			start = i + 1
			continue
		}
		lines = append(lines, s[start:i])
		start = i + utf8.RuneLen(r)
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

// pyWS is the body of a character class matching what Python's re module
// counts as \s in text.
const pyWS = `\t\n\v\f\r \x{1c}-\x{1f}\x{85}\p{Z}`

var (
	// iniSection and iniGroupName are the ini plugin's own patterns. Python's
	// \w is a letter, a number or _.
	iniSection   = regexp.MustCompile(`^\[([^:\]` + pyWS + `]+)(?::([\p{L}\p{N}_]+))?\][` + pyWS + `]*(?:#.*)?$`)
	iniGroupName = regexp.MustCompile(`^([^:\]` + pyWS + `]+)[` + pyWS + `]*(?:#.*)?$`)
	// The two ways Ansible splits a port off a host name.
	bracketedHostPort = regexp.MustCompile(`^\[(.+)\]:([0-9]+)$`)
	hostPort          = regexp.MustCompile(`^((?:[^:\[\]]|\[[^\]]*\])*):([0-9]+)$`)
)

// What is wrong with a line of an INI file. None of them repeats the
// line's text, which may hold a value that should stay private.
const (
	iniBadSection    = "a section header must be a name in square brackets, with no spaces"
	iniSectionType   = "a section can only be of type hosts, children or vars"
	iniBadQuote      = "a quote or a backslash is not closed"
	iniBadHost       = "the host name or host range is not valid"
	iniHostSetting   = "each setting after a host name must be name=value"
	iniYAML          = "a host named --- means this is a YAML file"
	iniVarsSetting   = "each line in a vars section must be name=value"
	iniGroupExpected = "each line in a children section must be one group name"
	iniUndeclared    = "a group named here is not declared in this file with [name] or [name:children]"
	iniLoop          = "this makes a group a child of itself"
	cfgNoSection     = "settings must come after a section header such as [defaults]"
	cfgSetting       = "each setting must be name = value"
	cfgDupSection    = "this section appears twice"
	cfgDupSetting    = "this setting appears twice in the same section"
)

func lineProblem(n int, what string) string { return fmt.Sprintf("line %d: %s", n, what) }

// iniInventory reads an INI inventory as Ansible's ini plugin does. It
// returns what is wrong with the first line Ansible would refuse, or "",
// and whether a host or group sets a key file.
//
// A [name:vars] section or a child group must be declared somewhere in
// the file. That is checked only for a standalone file: when Ansible
// reads a whole inventory folder, another file in it can declare the
// group. The type of a group's ansible_group_priority is not checked.
func iniInventory(data []byte, standalone bool) (keyFile bool, problem string) {
	g := newINIGroups()
	group, state := "ungrouped", "hosts"
	for i, line := range pySplitLines(string(data)) {
		n := i + 1
		line = pyStrip(line)
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if m := iniSection.FindStringSubmatch(line); m != nil {
			group, state = m[1], m[2]
			if state == "" {
				state = "hosts"
			}
			if state != "hosts" && state != "children" && state != "vars" {
				return false, lineProblem(n, iniSectionType)
			}
			if !g.header(n, group, state) {
				return false, lineProblem(n, iniLoop)
			}
			continue
		}
		header := line[0] == '['
		if header && line[len(line)-1] == ']' {
			return false, lineProblem(n, iniBadSection)
		}
		switch state {
		case "hosts":
			found, what := iniHostLine(line)
			if what != "" {
				if header {
					// "[web" is most likely a header without its "]".
					what = iniBadSection
				}
				return false, lineProblem(n, what)
			}
			keyFile = keyFile || found
		case "vars":
			name, _, ok := strings.Cut(line, "=")
			if !ok {
				return false, lineProblem(n, iniVarsSetting)
			}
			keyFile = keyFile || keyFileVars[pyStrip(name)]
		case "children":
			m := iniGroupName.FindStringSubmatch(line)
			if m == nil {
				return false, lineProblem(n, iniGroupExpected)
			}
			if !g.child(n, group, m[1]) {
				return false, lineProblem(n, iniLoop)
			}
		}
	}
	if line := g.firstPending(); standalone && line > 0 {
		return false, lineProblem(line, iniUndeclared)
	}
	return keyFile, ""
}

// iniGroups follows the groups an inventory file declares and the links
// between them, as Ansible's ini plugin does.
type iniGroups struct {
	declared map[string]bool
	parents  map[string][]string
	// pending holds the groups used before they are declared, and order
	// counts them, because Ansible reports the oldest one.
	pending map[string]*pendingGroup
	order   int
}

type pendingGroup struct {
	line    int
	order   int
	parents []string
}

func newINIGroups() *iniGroups {
	return &iniGroups{
		declared: map[string]bool{"all": true, "ungrouped": true},
		parents:  map[string][]string{},
		pending:  map[string]*pendingGroup{},
	}
}

func (g *iniGroups) addPending(name string, p *pendingGroup) {
	g.order++
	p.order = g.order
	g.pending[name] = p
}

// header handles a section header. It reports false if declaring the
// group links a group under itself.
func (g *iniGroups) header(n int, name, state string) bool {
	if !g.declared[name] {
		// [name:vars] alone does not declare a group, but Ansible creates
		// it and checks at the end that it was declared.
		if _, ok := g.pending[name]; state == "vars" && !ok {
			g.addPending(name, &pendingGroup{line: n})
		}
		g.declared[name] = true
	}
	p, ok := g.pending[name]
	if !ok || state == "vars" {
		return true
	}
	delete(g.pending, name)
	for _, parent := range p.parents {
		if !g.link(parent, name) {
			return false
		}
	}
	return true
}

// child handles a group named in parent's children section.
func (g *iniGroups) child(n int, parent, name string) bool {
	if !g.declared[name] {
		if p, ok := g.pending[name]; ok {
			p.parents = append(p.parents, parent)
		} else {
			g.addPending(name, &pendingGroup{line: n, parents: []string{parent}})
		}
		return true
	}
	return g.link(parent, name)
}

// link makes name a child of parent. It reports false if that would make
// a group its own ancestor. Every group ends up under all, so all cannot
// be anyone's child.
func (g *iniGroups) link(parent, name string) bool {
	if name == parent || name == "all" {
		return false
	}
	if slices.Contains(g.parents[name], parent) {
		return true
	}
	if g.isAncestor(name, parent, map[string]bool{}) {
		return false
	}
	g.parents[name] = append(g.parents[name], parent)
	return true
}

// isAncestor reports whether a is a parent of b, or a parent's parent.
func (g *iniGroups) isAncestor(a, b string, seen map[string]bool) bool {
	for _, p := range g.parents[b] {
		if p == a {
			return true
		}
		if !seen[p] {
			seen[p] = true
			if g.isAncestor(a, p, seen) {
				return true
			}
		}
	}
	return false
}

// firstPending returns the line of the oldest group still not declared,
// or 0.
func (g *iniGroups) firstPending() int {
	var first *pendingGroup
	for _, p := range g.pending {
		if first == nil || p.order < first.order {
			first = p
		}
	}
	if first == nil {
		return 0
	}
	return first.line
}

// iniHostLine checks a host line: a host name or range, then name=value
// settings, split as a POSIX shell would split them, with # starting a
// comment.
func iniHostLine(line string) (keyFile bool, problem string) {
	tokens, ok := shlexSplit(line)
	if !ok {
		return false, iniBadQuote
	}
	if len(tokens) == 0 || !validHostPattern(tokens[0]) {
		return false, iniBadHost
	}
	if pyStrip(tokens[0]) == "---" {
		return false, iniYAML
	}
	for _, t := range tokens[1:] {
		name, _, ok := strings.Cut(t, "=")
		if !ok {
			return false, iniHostSetting
		}
		keyFile = keyFile || keyFileVars[name]
	}
	return keyFile, ""
}

// shlexSplit is Python's shlex.split(s, comments=True). It reports false
// for an unclosed quote or a backslash at the end. Every character it
// treats specially is ASCII, so it can work on bytes.
func shlexSplit(s string) ([]string, bool) {
	const (
		space = iota
		word
		single
		double
		escape
	)
	var tokens []string
	var tok []byte
	started := false // a token is open, even if it is still empty
	state, escaped := space, word
	emit := func() {
		if started {
			tokens = append(tokens, string(tok))
		}
		tok, started = nil, false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch state {
		case space, word:
			switch c {
			case ' ', '\t', '\r', '\n':
				emit()
				state = space
			case '#':
				emit()
				return tokens, true
			case '\\':
				started, escaped, state = true, word, escape
			case '\'':
				started, state = true, single
			case '"':
				started, state = true, double
			default:
				started, state = true, word
				tok = append(tok, c)
			}
		case single:
			if c == '\'' {
				state = word
			} else {
				tok = append(tok, c)
			}
		case double:
			switch c {
			case '"':
				state = word
			case '\\':
				escaped, state = double, escape
			default:
				tok = append(tok, c)
			}
		case escape:
			// Inside double quotes, a backslash only escapes a quote or
			// another backslash.
			if escaped == double && c != '"' && c != '\\' {
				tok = append(tok, '\\')
			}
			tok = append(tok, c)
			state = escaped
		}
	}
	if state != space && state != word {
		return nil, false
	}
	emit()
	return tokens, true
}

// validHostPattern reports whether Ansible accepts a host line's first
// word: not empty, not ending in ":", and with well-formed [a:b] or
// [a:b:step] ranges once a port is taken off.
func validHostPattern(tok string) bool {
	if tok == "" || strings.HasSuffix(pyStrip(tok), ":") {
		return false
	}
	host := tok
	if m := bracketedHostPort.FindStringSubmatch(host); m != nil {
		host = m[1]
	}
	if m := hostPort.FindStringSubmatch(host); m != nil {
		host = m[1]
	}
	return validRanges(host)
}

const asciiLetters = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"

// validRanges follows Ansible's expand_hostname_range: it takes the text
// between the first "[" and the first "]", then the rest after it, until
// no "[" is left.
func validRanges(p string) bool {
	for strings.Contains(p, "[") {
		s := strings.Replace(strings.Replace(p, "[", "|", 1), "]", "|", 1)
		parts := strings.Split(s, "|")
		if len(parts) != 3 {
			return false
		}
		bounds := strings.Split(parts[1], ":")
		if len(bounds) != 2 && len(bounds) != 3 {
			return false
		}
		beg, end, step := bounds[0], bounds[1], "1"
		if len(bounds) == 3 {
			step = bounds[2]
		}
		if beg == "" {
			beg = "0"
		}
		if end == "" {
			return false
		}
		if beg[0] == '0' && len(beg) > 1 && utf8.RuneCountInString(beg) != utf8.RuneCountInString(end) {
			return false
		}
		empty, ok := rangeEmpty(beg, end, step)
		if !ok {
			return false
		}
		if empty {
			// No host names, so nothing more is expanded.
			return true
		}
		p = parts[2]
	}
	return true
}

// rangeEmpty reports whether a range gives no names, and false for ok if
// Ansible would refuse it.
func rangeEmpty(beg, end, step string) (empty, ok bool) {
	ib, ie := strings.Index(asciiLetters, beg), strings.Index(asciiLetters, end)
	if ib >= 0 && ie >= 0 {
		if ib > ie {
			return false, false
		}
		st, ok := pyInt(step)
		if !ok || st.Sign() == 0 {
			return false, false
		}
		return st.Sign() < 0, true
	}
	b, ok1 := pyInt(beg)
	e, ok2 := pyInt(end)
	st, ok3 := pyInt(step)
	if !ok1 || !ok2 || !ok3 || st.Sign() == 0 {
		return false, false
	}
	// range(b, e+1, st)
	stop := new(big.Int).Add(e, big.NewInt(1))
	if st.Sign() > 0 {
		return b.Cmp(stop) >= 0, true
	}
	return b.Cmp(stop) <= 0, true
}

// pyInt is Python's int() for text in ASCII digits: spaces around, an
// optional sign, and single underscores between digits.
func pyInt(s string) (*big.Int, bool) {
	s = pyStrip(s)
	digits := strings.TrimLeft(s, "+-")
	if len(s)-len(digits) > 1 || digits == "" || digits[0] == '_' || digits[len(digits)-1] == '_' || strings.Contains(digits, "__") {
		return nil, false
	}
	n, ok := new(big.Int).SetString(strings.ReplaceAll(s, "_", ""), 10)
	return n, ok
}

// configProblem reads ansible.cfg as Python's configparser does with
// Ansible's settings, and returns what is wrong with the first line it
// would refuse, or "". configparser splits lines on \n only.
func configProblem(data []byte) string {
	sections := map[string]bool{}
	settings := map[[2]string]bool{}
	section, inSection := "", false
	setting := ""
	indent := 0
	for i, raw := range strings.SplitAfter(string(data), "\n") {
		n := i + 1
		clean := configClean(raw)
		if clean == "" {
			// Blank and comment lines neither end a value nor start one.
			continue
		}
		cur := strings.IndexFunc(raw, func(r rune) bool { return !pyIsSpace(r) })
		cur = utf8.RuneCountInString(raw[:cur])
		if inSection && setting != "" && cur > indent {
			// A line indented deeper than a setting continues its value.
			continue
		}
		indent = cur
		if clean[0] == '[' {
			if j := strings.LastIndexByte(clean, ']'); j >= 2 {
				name := clean[1:j]
				if name != "DEFAULT" {
					if sections[name] {
						return lineProblem(n, cfgDupSection)
					}
					sections[name] = true
				}
				section, inSection, setting = name, true, ""
				continue
			}
		}
		if !inSection {
			if clean[0] == '[' {
				return lineProblem(n, iniBadSection)
			}
			return lineProblem(n, cfgNoSection)
		}
		j := strings.IndexAny(clean, "=:")
		if j < 0 {
			if clean[0] == '[' {
				return lineProblem(n, iniBadSection)
			}
			return lineProblem(n, cfgSetting)
		}
		name := strings.ToLower(pyRStrip(clean[:j]))
		if name == "" {
			return lineProblem(n, cfgSetting)
		}
		key := [2]string{section, name}
		if settings[key] {
			return lineProblem(n, cfgDupSetting)
		}
		settings[key] = true
		setting = name
	}
	return ""
}

// configClean is a line without spaces around it and without comments:
// a line that starts with # or ;, or the rest of a line from a ; that
// follows a space. Ansible passes ; as configparser's inline comment
// prefix.
func configClean(raw string) string {
	s := pyStrip(raw)
	if s == "" || s[0] == '#' || s[0] == ';' {
		return ""
	}
	prev := rune(0)
	for i, r := range s {
		if r == ';' && pyIsSpace(prev) {
			return pyRStrip(s[:i])
		}
		prev = r
	}
	return s
}

// The extensions Ansible skips in an inventory folder, from its
// INVENTORY_IGNORE_EXTS default.
var inventoryIgnored = []string{".pyc", ".pyo", ".swp", ".bak", "~", ".rpm", ".md", ".txt", ".rst", ".orig", ".cfg", ".retry"}

// skippedInInventoryFolder reports whether Ansible skips a file of this
// name when it reads an inventory folder: a hidden file, or one with an
// extension it ignores, such as a README.md.
func skippedInInventoryFolder(base string) bool {
	if strings.HasPrefix(base, ".") {
		return true
	}
	for _, ext := range inventoryIgnored {
		if strings.HasSuffix(base, ext) {
			return true
		}
	}
	return false
}

// readsAsINI reports whether Ansible's ini plugin would read an inventory
// file that is not YAML: not a .toml file, which the plugin refuses, not a
// script, which Ansible runs instead and mangest never runs, and not a
// file Ansible skips in an inventory folder. The contract still lists
// such a file as an inventory.
func readsAsINI(p string, data []byte) bool {
	if path.Ext(p) == ".toml" || bytes.HasPrefix(data, []byte("#!")) {
		return false
	}
	base := path.Base(p)
	return inventoryNames[base] || !skippedInInventoryFolder(base)
}
