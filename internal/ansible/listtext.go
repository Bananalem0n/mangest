package ansible

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

// When ansible-inventory cannot read a file, its messages copy text of the
// file: "got: …", a whole host line, a group's name, lines around the
// error. Any of that can be a secret, however short, and no rule can tell
// which, so listOutput passes on nothing of Ansible's text as it is. It
// shows a line only when the line is one of the messages below, and then
// writes the message out again from the pattern: Ansible's own words, the
// file's path as the caller named it, the plugin's name and line numbers,
// with "…" where Ansible put text of the file. A line that is none of
// them is left out. The messages are the ones ansible-core 2.21.4 and 2.16.3 print
// for an inventory file: its ini and yaml plugins, its inventory manager,
// and the frame its errors are printed in.
//
// In a pattern {file} is the file's path, {…} text of the file, {n} a
// line or column number, {a|b} one of the words given, and {yaml} the
// YAML parser's message, shown only when it is one of yamlMessages, since
// some of the parser's messages quote the file too.

// listPrefixes come before a message, one or more of them.
var listPrefixes = compileDiagnostics(false,
	"[WARNING]: ",
	"[ERROR]: ",
	"Failed to parse inventory with 'ansible_collections.ansible.builtin.plugins.inventory.{ini|yaml}' plugin: ",
	"Failed to parse inventory: ",
)

// listMessages are whole messages.
var listMessages = compileDiagnostics(true,
	// The frame of an error.
	"",
	"<<< caused by >>>",
	"Origin: {file}",
	"Origin: {file}:{n}",
	"Origin: {file}:{n}:{n}",
	"Origin: <inventory plugin 'ansible_collections.ansible.builtin.plugins.inventory.{ini|yaml}' with source '{file}'>",
	// The inventory manager.
	"Failed to parse inventory.",
	"Failed to parse inventory with 'ansible_collections.ansible.builtin.plugins.inventory.{ini|yaml}' plugin.",
	"Completely failed to parse inventory source {file}",
	"ERROR! Completely failed to parse inventory source {file}",
	"Unable to parse {file} as an inventory source",
	"No inventory was parsed, only implicit localhost is available",
	"{…} is not a known host nor group",
	"{…} is not a known group",
	"Could not find group {…} in inventory",
	"Found both group and host with same name: {…}",
	"Invalid empty/false group name provided: {…}",
	"Invalid empty host name provided: {…}",
	"A duplicate localhost-like entry was found ({…}). First found localhost was {…}",
	"Invalid characters were found in group names but not replaced, use -vvvv to see details",
	"Invalid characters were found in group names and automatically replaced, use -vvvv to see details",
	// Host ranges such as db-[1:3].
	"host range must be begin:end or begin:end:step",
	"host range must specify end value",
	"host range must specify equal-length begin and end formats",
	"host range must have begin <= end",
	"invalid literal for int() with base 10: {…}",
	// The ini plugin.
	"Section [{…}] has unknown type: {…}",
	"Invalid section entry: '{…}'. Please make sure that there are no spaces in the section entry, and that there are no other invalid characters",
	"Expected group name, got: {…}",
	"Expected key=value, got: {…}",
	"Error parsing host definition '{…}': {…}",
	"Expected key=value host variable assignment, got: {…}",
	"Invalid host pattern '{…}' supplied, ending in ':' is not allowed, this character is reserved to provide a port.",
	"Invalid host pattern '{…}' supplied, '---' is normally a sign this is a YAML file.",
	// The yaml plugin.
	"YAML parsing failed.",
	"YAML parsing failed: {yaml}",
	"Parsed empty YAML file",
	"YAML inventory has invalid structure, it should be a dictionary, got: {…}",
	"Plugin configuration YAML file, not YAML inventory",
	"Invalid data from file, expected dictionary and got:",
	"Unable to add group {…}: {…}",
	`Invalid "{hosts|vars|children}" entry for "{…}" group, requires a dictionary, found "{…}" instead.`,
	"Skipping key ({…}) in group ({…}) as it is not a mapping, it is a {…}",
	`Skipping unexpected key ({…}) in group ({…}), only "vars", "children" and "hosts" are valid`,
	"Skipping '{…}' as this is not a valid group definition",
	"Host pattern {…} must be a string. Enclose integers/floats in quotation marks.",
	"Could not add host {…} to group {…}: {…}",
)

// yamlMessages are the messages Ansible gives for a YAML file the parser
// refuses: libyaml's context and problem joined, or a problem alone, with
// the first letter raised and a full stop added; and Ansible's own hints.
// libyaml's phrases are fixed text (libyaml 0.2.5); a message that is not
// one of these is shown as "…".
var yamlMessages = func() map[string]bool {
	contexts := []string{
		"while parsing a %TAG directive", "while parsing a block collection", "while parsing a block mapping",
		"while parsing a block node", "while parsing a flow mapping", "while parsing a flow node",
		"while parsing a flow sequence", "while parsing a node", "while parsing a quoted scalar",
		"while parsing a tag", "while parsing a tag directive", "while scanning a %TAG directive",
		"while scanning a %YAML directive", "while scanning a block scalar", "while scanning a directive",
		"while scanning a plain scalar", "while scanning a quoted scalar", "while scanning a simple key",
		"while scanning a tag", "while scanning a tag directive", "while scanning an alias",
		"while scanning an anchor", "while scanning for the next token",
		"found duplicate anchor; first occurrence",
	}
	problems := []string{
		"block sequence entries are not allowed in this context", "control characters are not allowed",
		"could not find expected ':'", "could not find expected directive name",
		"did not find URI escaped octet", "did not find expected '!'", "did not find expected ',' or ']'",
		"did not find expected ',' or '}'", "did not find expected '-' indicator",
		"did not find expected <document start>", "did not find expected <stream-start>",
		"did not find expected alphabetic or numeric character", "did not find expected comment or line break",
		"did not find expected digit or '.' character", "did not find expected hexdecimal number",
		"did not find expected key", "did not find expected node content", "did not find expected tag URI",
		"did not find expected version number", "did not find expected whitespace",
		"did not find expected whitespace or line break", "did not find the expected '>'",
		"found a tab character that violates indentation",
		"found a tab character where an indentation space is expected",
		"found an incorrect leading UTF-8 octet", "found an incorrect trailing UTF-8 octet",
		"found an indentation indicator equal to 0", "found character that cannot start any token",
		"found duplicate %TAG directive", "found duplicate %YAML directive", "found extremely long version number",
		"found incompatible YAML document", "found invalid Unicode character escape code",
		"found undefined alias", "found undefined tag handle", "found unexpected ':'",
		"found unexpected document indicator", "found unexpected end of stream",
		"found unexpected non-alphabetical character", "found unknown directive name",
		"found unknown escape character", "incomplete UTF-16 character", "incomplete UTF-16 surrogate pair",
		"incomplete UTF-8 octet sequence", "input is too long", "invalid Unicode character",
		"invalid leading UTF-8 octet", "invalid length of a UTF-8 sequence", "invalid trailing UTF-8 octet",
		"mapping keys are not allowed in this context", "mapping values are not allowed in this context",
		"second occurrence",
	}
	sentence := func(s string) string { return strings.ToUpper(s[:1]) + s[1:] + "." }
	m := map[string]bool{
		"Tabs are usually invalid in YAML.":                                                      true,
		"This may be an issue with missing quotes around a template block.":                      true,
		"Colons in unquoted values must be followed by a non-space character.":                   true,
		"Values starting with a quote must end with the same quote.":                             true,
		"Values starting with a quote must end with the same quote, and not contain that quote.": true,
	}
	for _, p := range problems {
		m[sentence(p)] = true
		for _, c := range contexts {
			m[sentence(c+" "+p)] = true
		}
	}
	return m
}()

type holeKind int

const (
	literal holeKind = iota
	holeFile
	holeQuoted
	holeNumber
	holeWord
	holeYAML
)

// piece is a part of a pattern: its own text, or a hole.
type piece struct {
	kind holeKind
	text string
}

type diagnostic struct {
	re     *regexp.Regexp
	pieces []piece
}

func compileDiagnostics(whole bool, patterns ...string) []diagnostic {
	out := make([]diagnostic, 0, len(patterns))
	for _, p := range patterns {
		out = append(out, compileDiagnostic(p, whole))
	}
	return out
}

// compileDiagnostic turns a pattern into a regular expression that
// matches the start of a line, or the whole line if whole is set.
func compileDiagnostic(pattern string, whole bool) diagnostic {
	var d diagnostic
	var re strings.Builder
	re.WriteString("^")
	for rest := pattern; rest != ""; {
		open := strings.IndexByte(rest, '{')
		if open < 0 {
			open = len(rest)
		}
		if open > 0 {
			d.pieces = append(d.pieces, piece{kind: literal, text: rest[:open]})
			re.WriteString(regexp.QuoteMeta(rest[:open]))
			rest = rest[open:]
			continue
		}
		end := strings.IndexByte(rest, '}')
		if end < 0 {
			panic("ansible: unclosed hole in " + pattern)
		}
		name := rest[1:end]
		rest = rest[end+1:]
		switch {
		case name == "file":
			d.pieces = append(d.pieces, piece{kind: holeFile})
			re.WriteString(`(.+)`)
		case name == "…":
			d.pieces = append(d.pieces, piece{kind: holeQuoted})
			re.WriteString(`(.*)`)
		case name == "n":
			d.pieces = append(d.pieces, piece{kind: holeNumber})
			re.WriteString(`([0-9]{1,9})`)
		case name == "yaml":
			d.pieces = append(d.pieces, piece{kind: holeYAML})
			re.WriteString(`(.*)`)
		case strings.Contains(name, "|"):
			words := strings.Split(name, "|")
			for i, w := range words {
				words[i] = regexp.QuoteMeta(w)
			}
			d.pieces = append(d.pieces, piece{kind: holeWord})
			re.WriteString(`(` + strings.Join(words, "|") + `)`)
		default:
			panic("ansible: unknown hole {" + name + "} in " + pattern)
		}
	}
	if whole {
		re.WriteString("$")
	}
	d.re = regexp.MustCompile(re.String())
	return d
}

// fileNames are the ways Ansible may write the file's path, and the way
// mangest shows it.
type fileNames struct {
	shown string
	paths map[string]bool
}

func listFileNames(call ListCall) fileNames {
	native := filepath.FromSlash(call.File)
	f := fileNames{shown: call.File, paths: map[string]bool{call.File: true, native: true}}
	abs := filepath.Join(call.Dir, native)
	f.paths[abs] = true
	if real, err := filepath.EvalSymlinks(call.Dir); err == nil {
		f.paths[filepath.Join(real, native)] = true
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		f.paths[real] = true
	}
	return f
}

// write writes the message d out again for line, which it must match from
// the start, and says how much of line it matched.
func (d diagnostic) write(b *strings.Builder, line string, file fileNames) (end int, quoted, ok bool) {
	m := d.re.FindStringSubmatchIndex(line)
	if m == nil {
		return 0, false, false
	}
	var out strings.Builder
	group := 1
	for _, p := range d.pieces {
		if p.kind == literal {
			out.WriteString(p.text)
			continue
		}
		s := line[m[2*group]:m[2*group+1]]
		group++
		switch p.kind {
		case holeFile:
			if !file.paths[s] {
				return 0, false, false
			}
			out.WriteString(file.shown)
		case holeNumber, holeWord:
			// Only digits, or one of the pattern's own words.
			out.WriteString(s)
		case holeYAML:
			if yamlMessages[s] {
				out.WriteString(s)
				break
			}
			out.WriteString("…")
			quoted = true
		default:
			out.WriteString("…")
			quoted = true
		}
	}
	b.WriteString(out.String())
	return m[1], quoted, true
}

// maxPrefixes is the most prefixes Ansible puts before a message: a
// warning, the plugin, and the parse failure.
const maxPrefixes = 3

// maxDiagnosticLine bounds a line that is matched at all. Ansible's
// messages are short; a longer line is mostly text of the file.
const maxDiagnosticLine = 4096

// writeLine writes line out again as at most prefixes prefixes and one
// message, or reports that it is none.
func writeLine(b *strings.Builder, line string, file fileNames, prefixes int) (quoted, ok bool) {
	for _, d := range listMessages {
		if _, q, ok := d.write(b, line, file); ok {
			return q, true
		}
	}
	if prefixes == 0 {
		return false, false
	}
	for _, d := range listPrefixes {
		var prefix strings.Builder
		end, q, ok := d.write(&prefix, line, file)
		if !ok || end == 0 {
			continue
		}
		var rest strings.Builder
		if q2, ok := writeLine(&rest, line[end:], file, prefixes-1); ok {
			b.WriteString(prefix.String())
			b.WriteString(rest.String())
			return q || q2, true
		}
	}
	return false, false
}

// Core 2.16 wraps warnings across lines. Strip the INI plugin frame only
// for messages whose entire variable part is redacted by listMessages.
var wrappedINI = regexp.MustCompile(`^\[WARNING\]: +\* Failed to parse .+ with ` +
	`(?:ansible\.builtin\.|ansible_collections\.ansible\.builtin\.plugins\.inventory\.)?ini plugin: .+:[0-9]+: ` +
	`(Error parsing host definition '.+': .+|Expected key=value host variable assignment, got: .+)$`)

func inventoryWarning(lines []string) (string, int) {
	line := lines[0]
	if !strings.HasPrefix(line, "[WARNING]:  * Failed to parse") && !strings.HasPrefix(line, "[WARNING]: Unable to parse") {
		return line, 1
	}
	size := len(line)
	n := 1
	for n < len(lines) && lines[n] != "" && !strings.HasPrefix(lines[n], "[") && !strings.HasPrefix(lines[n], "ERROR!") {
		size += 1 + len(lines[n])
		if size > maxDiagnosticLine {
			break
		}
		n++
	}
	line = strings.Join(lines[:n], " ")
	if len(line) <= maxDiagnosticLine {
		if m := wrappedINI.FindStringSubmatch(line); m != nil {
			return m[1], n
		}
		if strings.HasPrefix(line, "[WARNING]: Unable to parse") && strings.HasSuffix(line, " as an inventory source") {
			return line, n
		}
	}
	return lines[0], 1
}

// listOutput is what mangest shows of Ansible's standard error for a file
// it could not read: the lines that are Ansible's known messages, written
// out again without text of the file, and a last line that says what was
// held back.
func listOutput(stderr string, call ListCall) string {
	file := listFileNames(call)
	var kept []string
	left, quoted := 0, false
	for lines := strings.Split(stderr, "\n"); len(lines) > 0; {
		line, consumed := inventoryWarning(lines)
		lines = lines[consumed:]
		line = strings.TrimRightFunc(line, unicode.IsSpace)
		if len(line) > maxDiagnosticLine {
			left++
			continue
		}
		var b strings.Builder
		q, ok := writeLine(&b, line, file, maxPrefixes)
		if !ok {
			left++
			continue
		}
		quoted = quoted || q
		if b.Len() == 0 && (len(kept) == 0 || kept[len(kept)-1] == "") {
			continue
		}
		kept = append(kept, b.String())
	}
	out := strings.TrimSpace(strings.Join(kept, "\n"))
	var notes []string
	if quoted {
		notes = append(notes, "… stands for text of the file, which mangest does not show.")
	}
	switch {
	case left == 1:
		notes = append(notes, "mangest left out 1 line of Ansible's text that it does not recognise, since it may quote the file.")
	case left > 1:
		notes = append(notes, fmt.Sprintf("mangest left out %d lines of Ansible's text that it does not recognise, since they may quote the file.", left))
	}
	if len(notes) > 0 {
		if out != "" {
			out += "\n\n"
		}
		out += "(" + strings.Join(notes, " ") + ")"
	}
	return out
}
