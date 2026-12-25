package ansible

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// A run in the isolated runner cannot read a followed file's secrets with
// ansible-inventory on mangest's side (InventorySecrets), and the runner's
// inventory read prints only connection variables. So the file is checked
// here, without Ansible, against a narrow subset of YAML whose meaning is
// certain, and a variable whose value would have to be hidden is refused
// instead of hidden.

// UnitFileError says why a followed file cannot be run in the runner.
// Reason is whole sentences that hold no value from the file.
type UnitFileError struct{ Reason string }

func (e *UnitFileError) Error() string {
	return "ansible: followed file not supported by the runner: " + e.Reason
}

const (
	maxUnitFile   = 1 << 20
	maxUnitDepth  = 32
	maxUnitConfig = 1 << 20
	maxShownVar   = 64
)

var (
	// A key YAML 1.1 can only read as text: it starts with a letter or an
	// underscore, or is a dotted IPv4 address, which matches neither the
	// integer nor the float form.
	unitKey     = regexp.MustCompile(`^(?:[A-Za-z_][A-Za-z0-9_.-]*|[0-9]{1,3}(?:\.[0-9]{1,3}){3})$`)
	unitVarName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	// Plain scalars YAML 1.1 reads as true, false or null in some case.
	unitWords = []string{"y", "yes", "n", "no", "true", "false", "on", "off", "null"}
	// The ansible_ variables a followed file may set for the runner. Key
	// paths, passwords, ssh options and host key settings are refused.
	unitFileVars = map[string]bool{VarHost: true, VarPort: true, VarUser: true, VarConnection: true, "ansible_python_interpreter": true}
)

var errUnitSyntax = &UnitFileError{Reason: "Write it as plain YAML mappings of groups, hosts and vars, one value a line, without double quotes, anchors, tags, lists, braces or multi-line values."}

type unitNode struct {
	key      string
	value    string
	scalar   bool
	indent   int
	childAt  int
	children []*unitNode
	keys     map[string]bool
}

// CheckUnitFile checks file, relative to dir, for a run in the runner and
// returns the names of the hosts it lists, sorted. A file it cannot be
// sure of is a *UnitFileError. A link is followed only inside dir.
func CheckUnitFile(dir, file string) ([]string, error) {
	b, err := readUnitFile(dir, file)
	if err != nil {
		return nil, err
	}
	root, err := parseUnitYAML(b)
	if err != nil {
		return nil, err
	}
	hosts := map[string]bool{}
	groups := map[string]bool{"all": true, "ungrouped": true}
	for _, g := range root.children {
		if err := unitGroup(g, hosts, groups, 0); err != nil {
			return nil, err
		}
	}
	// Ansible resolves a limit as a pattern, not just a host name.
	for name := range hosts {
		if groups[name] {
			return nil, &UnitFileError{Reason: "A host name also selects a group. Give the host a unique name."}
		}
	}
	if len(hosts) == 0 {
		return nil, &UnitFileError{Reason: "It lists no host."}
	}
	if len(hosts) > MaxListedHosts {
		return nil, &UnitFileError{Reason: fmt.Sprintf("It lists more than %d hosts.", MaxListedHosts)}
	}
	return slices.Sorted(maps.Keys(hosts)), nil
}

func readUnitFile(dir, file string) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.Open(filepath.FromSlash(file))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, &UnitFileError{Reason: "It is not a plain file."}
	}
	if info.Mode().Perm()&0o111 != 0 {
		return nil, &UnitFileError{Reason: "It is a script, which mangest does not read."}
	}
	b, err := io.ReadAll(io.LimitReader(f, maxUnitFile+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxUnitFile {
		return nil, &UnitFileError{Reason: "It is larger than 1 MiB."}
	}
	if bytes.HasPrefix(b, []byte("#!")) {
		return nil, &UnitFileError{Reason: "It is a script, which mangest does not read."}
	}
	return b, nil
}

// parseUnitYAML reads block mappings only. Every line is a key, with an
// inline scalar or nothing, so each line's meaning is fixed by its indent.
func parseUnitYAML(b []byte) (*unitNode, error) {
	if !utf8.Valid(b) || bytes.HasPrefix(b, []byte("\xef\xbb\xbf")) {
		return nil, errUnitSyntax
	}
	root := &unitNode{indent: -1, childAt: -1}
	stack := []*unitNode{root}
	seen := false
	for _, line := range strings.Split(string(b), "\n") {
		// Tabs, carriage returns and every other control character, and
		// the characters YAML 1.1 also reads as line breaks.
		if hasControl(line) || strings.ContainsFunc(line, func(r rune) bool { return r >= 0x80 && r <= 0x9f || r == 0x2028 || r == 0x2029 || r == 0xfeff }) {
			return nil, errUnitSyntax
		}
		body := strings.TrimLeft(line, " ")
		if body == "" || body[0] == '#' {
			continue
		}
		if !seen && line == "---" {
			seen = true
			continue
		}
		seen = true
		indent := len(line) - len(body)
		n, err := parseUnitLine(body, indent)
		if err != nil {
			return nil, err
		}
		for stack[len(stack)-1].indent >= indent {
			stack = stack[:len(stack)-1]
		}
		parent := stack[len(stack)-1]
		switch {
		case parent.scalar:
			return nil, errUnitSyntax
		case parent.childAt < 0:
			if parent == root && indent != 0 {
				return nil, errUnitSyntax
			}
			parent.childAt = indent
		case parent.childAt != indent:
			return nil, errUnitSyntax
		}
		if parent.keys == nil {
			parent.keys = make(map[string]bool)
		}
		if parent.keys[n.key] {
			return nil, &UnitFileError{Reason: "It sets the same key twice in one place."}
		}
		parent.keys[n.key] = true
		parent.children = append(parent.children, n)
		stack = append(stack, n)
		if len(stack) > maxUnitDepth+1 {
			return nil, errUnitSyntax
		}
	}
	return root, nil
}

func parseUnitLine(body string, indent int) (*unitNode, error) {
	key, rest, ok := strings.Cut(body, ":")
	if !ok || !unitKey.MatchString(key) || slices.Contains(unitWords, strings.ToLower(key)) {
		return nil, errUnitSyntax
	}
	n := &unitNode{key: key, indent: indent, childAt: -1}
	if rest == "" {
		return n, nil
	}
	if rest[0] != ' ' {
		return nil, errUnitSyntax
	}
	rest = strings.TrimLeft(rest, " ")
	if rest == "" || rest[0] == '#' {
		return n, nil
	}
	v, err := unitScalar(rest)
	if err != nil {
		return nil, err
	}
	n.value, n.scalar = v, true
	return n, nil
}

// unitScalar reads a single-quoted scalar closed on its line, or a plain
// scalar that cannot start a flow collection, alias, anchor, tag, block
// scalar, double-quoted scalar or nested mapping.
func unitScalar(s string) (string, error) {
	if s[0] == '\'' {
		var b strings.Builder
		for i := 1; i < len(s); i++ {
			if s[i] != '\'' {
				b.WriteByte(s[i])
				continue
			}
			if i+1 < len(s) && s[i+1] == '\'' {
				b.WriteByte('\'')
				i++
				continue
			}
			if !unitTrailer(s[i+1:]) {
				return "", errUnitSyntax
			}
			return b.String(), nil
		}
		return "", errUnitSyntax
	}
	if strings.ContainsRune("-?:,[]{}#&*!|>\"'%@`", rune(s[0])) {
		return "", errUnitSyntax
	}
	v := s
	if i := strings.Index(s, " #"); i >= 0 {
		v = s[:i]
	}
	v = strings.TrimRight(v, " ")
	if strings.Contains(v, ": ") || strings.HasSuffix(v, ":") {
		return "", errUnitSyntax
	}
	return v, nil
}

// unitTrailer accepts nothing, spaces, or a comment after spaces.
func unitTrailer(s string) bool {
	t := strings.TrimLeft(s, " ")
	return t == "" || t[0] == '#' && len(t) < len(s)
}

// unitGroup follows the yaml inventory plugin: a group holds hosts, vars
// and children, each a mapping or empty.
func unitGroup(g *unitNode, hosts, groups map[string]bool, depth int) error {
	groups[g.key] = true
	if g.scalar || depth > maxUnitDepth {
		return errUnitSyntax
	}
	for _, part := range g.children {
		if part.scalar {
			return errUnitSyntax
		}
		switch part.key {
		case "hosts":
			for _, h := range part.children {
				if h.scalar {
					return errUnitSyntax
				}
				hosts[h.key] = true
				if err := unitVars(h.children); err != nil {
					return err
				}
			}
		case "vars":
			if err := unitVars(part.children); err != nil {
				return err
			}
		case "children":
			for _, child := range part.children {
				if err := unitGroup(child, hosts, groups, depth+1); err != nil {
					return err
				}
			}
		default:
			return &UnitFileError{Reason: "A group in it has a key other than hosts, vars or children."}
		}
	}
	return nil
}

func unitVars(vars []*unitNode) error {
	for _, v := range vars {
		name := v.key
		if len(name) > maxShownVar {
			name = "a variable"
		}
		switch {
		case !unitVarName.MatchString(v.key):
			return &UnitFileError{Reason: "It has a variable whose name is not letters, digits and underscores."}
		case SecretName(v.key):
			return &UnitFileError{Reason: fmt.Sprintf("It sets %s, which holds a secret. Store the value as a credential instead.", name)}
		case len(v.children) > 0:
			// The home inventory maps control IDs to plain exception reasons.
			// Connection settings, in contrast, must stay scalar.
			if strings.HasPrefix(strings.ToLower(v.key), "ansible_") {
				return errUnitSyntax
			}
			for _, item := range v.children {
				if !item.scalar || SecretName(item.key) || strings.HasPrefix(strings.ToLower(item.key), "ansible_") || strings.ContainsAny(item.value, "{}") {
					return &UnitFileError{Reason: "Use only plain, non-secret values in inventory mappings."}
				}
			}
		case strings.HasPrefix(strings.ToLower(v.key), "ansible_") && !unitFileVars[v.key]:
			return &UnitFileError{Reason: fmt.Sprintf("It sets %s, which this runner does not take from a followed file yet.", name)}
		case strings.Contains(v.value, "{{"), strings.Contains(v.value, "{%"), strings.Contains(v.value, "{#"):
			return &UnitFileError{Reason: fmt.Sprintf("It sets %s with a template, which this runner cannot check yet.", name)}
		}
	}
	return nil
}

// VarsFolders reports whether dir holds any file the host_group_vars plugin
// could read, encrypted ones included, or more than it would count. A link
// to a folder outside dir is an *OutsideLinkError.
func VarsFolders(dir string) (bool, error) {
	files, err := varsFilesWithVault(dir, true)
	var le *ListError
	if errors.As(err, &le) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return len(files) > 0, nil
}

// ConfigSetsTransport reports whether the ansible.cfg at path may name a
// default connection, which decides how a host with no ansible_connection
// is reached. Anything that looks like the setting counts.
func ConfigSetsTransport(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxUnitConfig+1))
	if err != nil {
		return false, err
	}
	if len(b) > maxUnitConfig {
		return true, nil
	}
	for _, line := range strings.Split(string(b), "\n") {
		t := strings.TrimSpace(line)
		if t == "" || t[0] == '#' || t[0] == ';' || t[0] == '[' {
			continue
		}
		if i := strings.IndexAny(t, "=:"); i >= 0 && strings.EqualFold(strings.TrimSpace(t[:i]), "transport") {
			return true, nil
		}
	}
	return false, nil
}
