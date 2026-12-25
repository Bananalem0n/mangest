package ansible

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"
)

// checkModeMarker is what the default callback adds after the closing
// bracket of the banner of a task that runs in dry-run mode, when
// ANSIBLE_CHECK_MODE_MARKERS is on.
const checkModeMarker = " [CHECK MODE]"

// taskBanners start the banner of a task and of a handler. The task's name
// follows, then "]".
var taskBanners = []string{"TASK [", "RUNNING HANDLER ["}

// bannerEnd ends every banner the default callback prints with cowsay off:
// one space and at least three stars.
var bannerEnd = regexp.MustCompile(` \*{3,}$`)

// maxBanner bounds a banner that spans lines because its task's name does.
// Past it, what was gathered is dropped as not a banner.
const maxBanner = 64 << 10

// RealTasks reads, from the output of a dry run one line at a time, the
// tasks Ansible ran outside dry-run mode: those whose banner has no
// " [CHECK MODE]" after the task's name. The banner is printed before
// the task runs, so a task named in it was started for real.
//
// The marker is read only right after the name's closing bracket, so a
// task named "x [CHECK MODE]" that runs for real is still read as real:
// its banner is "TASK [x [CHECK MODE]] ***". A name that ends in
// "] [CHECK MODE" gives the same banner as a dry task named by what comes
// before it, and is read as that dry task: the output cannot tell them
// apart.
type RealTasks struct {
	names []string
	// banner gathers a banner whose task name runs on to the next lines.
	banner strings.Builder
	inside bool
}

// Line takes one complete output line, without its line ending.
func (r *RealTasks) Line(line string) {
	line = colourCode.ReplaceAllString(strings.TrimSuffix(line, "\r"), "")
	if isTaskBanner(line) {
		// A banner always ends before the next one starts, so what was
		// gathered was not one.
		r.banner.Reset()
		r.inside = false
		if bannerEnd.MatchString(line) && r.read(line) {
			return
		}
		r.banner.WriteString(line)
		r.inside = true
		return
	}
	if !r.inside {
		return
	}
	r.banner.WriteByte('\n')
	r.banner.WriteString(line)
	// A line of the name can itself end in stars; reading goes on until
	// the gathered text is a whole banner.
	if (bannerEnd.MatchString(line) && r.read(r.banner.String())) || r.banner.Len() > maxBanner {
		r.banner.Reset()
		r.inside = false
	}
}

func isTaskBanner(line string) bool {
	for _, p := range taskBanners {
		if strings.HasPrefix(line, p) {
			return true
		}
	}
	return false
}

// read takes a whole banner, stars included, notes its task when it ran
// for real, and reports whether text had a banner's shape.
func (r *RealTasks) read(text string) bool {
	text = bannerEnd.ReplaceAllString(text, "")
	var rest string
	for _, p := range taskBanners {
		if after, ok := strings.CutPrefix(text, p); ok {
			rest = after
			break
		}
	}
	if strings.HasSuffix(rest, "]"+checkModeMarker) {
		return true
	}
	name, ok := strings.CutSuffix(rest, "]")
	if !ok {
		return false
	}
	if !slices.Contains(r.names, name) {
		r.names = append(r.names, name)
	}
	return true
}

// Names returns the tasks that ran for real, in the order each first
// started, each once. It is empty, not nil, when there are none.
func (r *RealTasks) Names() []string {
	return append([]string{}, r.names...)
}

// UntrustedCheckMode returns the places in the YAML files under root where
// check_mode is set so that Ansible can mark a task as dry when it runs for
// real, as path:line with the path relative to root and
// slash-separated, in the order of the paths and then the lines. The line
// is the check_mode key's. Where these apply the markers RealTasks reads
// cannot be trusted.
//
// Each file that could hold a check_mode key is read as YAML, whatever its
// size: Ansible reads a file it includes in full, so text is no safe
// substitute for a big one. A file that cannot be read as YAML is read as
// text instead, and then every line that mentions check_mode counts, which
// errs towards a warning. Links are not followed, so nothing outside root
// is read; a file they lead to inside root is read under its own path. A
// missing root has no places.
func UntrustedCheckMode(root string) ([]string, error) {
	var places []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == root && errors.Is(err, fs.ErrNotExist) {
				return fs.SkipAll
			}
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" && path != root {
				return fs.SkipDir
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(d.Name()))
		if !d.Type().IsRegular() || (ext != ".yml" && ext != ".yaml") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		lines, err := untrustedLines(path)
		if err != nil {
			return err
		}
		for _, n := range lines {
			places = append(places, fmt.Sprintf("%s:%d", filepath.ToSlash(rel), n))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("look for check_mode values Ansible can misreport: %w", err)
	}
	return places, nil
}

// untrustedLines returns the lines of one file's check_mode keys whose
// value cannot be trusted, in order, each once.
func untrustedLines(path string) ([]int, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	may, err := mayHoldCheckMode(f)
	if err != nil || !may {
		return nil, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	if lines, err := parsedLines(f); err == nil {
		return lines, nil
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	return keyLines(f)
}

// keyWord is check_mode as YAML writes it without escapes.
var keyWord = []byte("check_mode")

// mayHoldCheckMode reports whether r could hold a check_mode key: only if
// it holds the word, or a backslash, which starts an escape that can spell
// the word in a double-quoted key. Without an escape the word is written
// whole, since every other way of carrying a scalar over to the next line
// leaves a space or a line break in it. r is read in pieces, so a big file
// of other data is neither held in memory nor parsed: parsed, a file of
// many small values takes about 60 times its size in memory.
func mayHoldCheckMode(r io.Reader) (bool, error) {
	// The last bytes of a full piece are kept for the next, so a word
	// split between two reads is still found.
	const kept = len("check_mode") - 1
	buf := make([]byte, 64<<10)
	n := 0
	for {
		m, err := r.Read(buf[n:])
		if bytes.Contains(buf[max(0, n-kept):n+m], keyWord) || bytes.IndexByte(buf[n:n+m], '\\') >= 0 {
			return true, nil
		}
		n += m
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if n == len(buf) {
			n = copy(buf, buf[n-kept:])
		}
	}
}

// parsedLines reads r as YAML and returns the lines of the check_mode keys
// whose value cannot be trusted. Reading the YAML, not its text, keeps to
// the value: a comment or a later entry on the key's line is not part of
// it, and a value on a later line, after a tag or written with escapes, is.
func parsedLines(r io.Reader) ([]int, error) {
	var lines []int
	// The walk visits each node once and does not follow aliases, whose
	// targets it visits where they are defined, so a file of nested
	// aliases cannot make it expand them.
	seen := map[*yaml.Node]bool{}
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		if n == nil || seen[n] {
			return
		}
		seen[n] = true
		if n.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(n.Content); i += 2 {
				k := resolve(n.Content[i])
				if k != nil && k.Kind == yaml.ScalarNode && k.Value == "check_mode" && untrusted(n.Content[i+1]) {
					lines = append(lines, n.Content[i].Line)
				}
			}
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	dec := yaml.NewDecoder(r)
	for {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		walk(&doc)
	}
	slices.Sort(lines)
	return slices.Compact(lines), nil
}

// resolve returns the node an alias stands for. Anchors cannot name an
// alias, so one step is enough.
func resolve(n *yaml.Node) *yaml.Node {
	if n != nil && n.Kind == yaml.AliasNode {
		return n.Alias
	}
	return n
}

// templateStarts open Jinja's expressions, statements and comments. Ansible
// templates text that holds any of them.
var templateStarts = []string{"{{", "{%", "{#"}

// falseWords are the texts Ansible's conversion to a boolean reads as
// false, in lower case and trimmed of spaces as it compares them.
var falseWords = map[string]bool{"f": true, "false": true, "n": true, "no": true, "off": true, "0": true}

// notText are the unquoted, untagged forms of falseWords that Ansible's
// YAML 1.1 parser reads as a boolean or a number. go-yaml reads YAML 1.2,
// in which no and off are text, so its tags cannot be used for this.
var notText = map[string]bool{"false": true, "False": true, "FALSE": true, "no": true, "No": true, "NO": true,
	"off": true, "Off": true, "OFF": true, "0": true}

// nonTextTags are the tags that make a value a boolean, a number or null.
var nonTextTags = map[string]bool{"!!bool": true, "!!int": true, "!!float": true, "!!null": true}

// written are the styles of a scalar that is text whatever it says.
const written = yaml.DoubleQuotedStyle | yaml.SingleQuotedStyle | yaml.LiteralStyle | yaml.FoldedStyle

// untrusted reports whether a check_mode value can have Ansible mark a
// task as dry while it runs for real. The marker follows the value as
// written, where any text but "" means dry, while the task runs dry only
// when the value, templated and then converted to a boolean, is true.
// The two can differ for a template, for text that converts to
// false such as "no" in quotes, and for an encrypted or encoded value that
// mangest cannot read. Anything else that is not a boolean either stops
// the task before it runs or has no marker.
func untrusted(v *yaml.Node) bool {
	v = resolve(v)
	if v == nil || v.Kind != yaml.ScalarNode {
		return false
	}
	for _, s := range templateStarts {
		if strings.Contains(v.Value, s) {
			return true
		}
	}
	tagged := v.Style&yaml.TaggedStyle != 0
	switch {
	case tagged && (v.Tag == "!vault" || v.Tag == "!!binary"):
		return true
	case tagged && nonTextTags[v.Tag]:
		return false
	case !tagged && v.Style&written == 0 && notText[v.Value]:
		return false
	}
	return falseWords[strings.ToLower(strings.TrimSpace(v.Value))]
}

// checkModeWord finds check_mode in a file read as text wherever it could
// be a key: before a colon, after a question mark, alone on a line below
// one, or after a colon, where it can still be the key of a mapping on
// that line. A name that only starts or ends with it, such as
// ansible_check_mode, is not it.
var checkModeWord = regexp.MustCompile(`(?:^|[^A-Za-z0-9_])check_mode(?:$|[^A-Za-z0-9_])`)

// keyLines returns the lines of r that mention check_mode and are not
// comments: every one, since the text alone cannot say which is a key or
// what its value is.
func keyLines(r io.Reader) ([]int, error) {
	var lines []int
	br := bufio.NewReader(r)
	for n := 1; ; n++ {
		text, err := br.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		line := strings.TrimRight(text, "\r\n")
		if !strings.HasPrefix(strings.TrimSpace(line), "#") && checkModeWord.MatchString(line) {
			lines = append(lines, n)
		}
		if err != nil {
			return lines, nil
		}
	}
}
