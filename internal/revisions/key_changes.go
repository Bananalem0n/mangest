package revisions

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"path"
	"strings"

	"go.yaml.in/yaml/v4"
)

var vaultHeader = []byte("$ANSIBLE_VAULT")

// keyChanges compares the keys of one file in the two revisions. enc is
// true when either side is encrypted with ansible-vault as a whole.
func keyChanges(class, basePath, candPath string, inBase, inCand bool, visible map[string]bool) (*KeyChanges, bool, error) {
	read := func(p string, present bool) (map[string]string, bool, error) {
		if !present {
			return map[string]string{}, false, nil
		}
		info, err := os.Lstat(p)
		if err != nil {
			return nil, false, err
		}
		if info.Size() > maxParsedSize {
			return nil, false, errors.New("too large")
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, false, err
		}
		if bytes.HasPrefix(bytes.TrimLeft(data, " \t\r\n"), vaultHeader) {
			return nil, true, nil
		}
		switch class {
		case ClassConfig:
			return iniSettings(data), false, nil
		case ClassInventory:
			m, err := inventoryHosts(candPath, data)
			return m, false, err
		}
		m, err := topKeys(data)
		return m, false, err
	}
	b, encB, errB := read(basePath, inBase)
	c, encC, errC := read(candPath, inCand)
	if encB || encC {
		return nil, true, nil
	}
	if err := errors.Join(errB, errC); err != nil {
		return nil, false, err
	}
	out := &KeyChanges{Added: []string{}, Removed: []string{}, Changed: []string{}}
	hide := func(k string) bool { return class == ClassInventory && !visible[k] }
	for _, k := range sortedKeys(c) {
		bv, ok := b[k]
		switch {
		case ok && bv == c[k]:
			continue
		case hide(k):
			out.Hidden++
		case !ok:
			out.Added = append(out.Added, k)
		default:
			out.Changed = append(out.Changed, k)
		}
	}
	for _, k := range sortedKeys(b) {
		if _, ok := c[k]; ok {
			continue
		}
		if hide(k) {
			out.Hidden++
		} else {
			out.Removed = append(out.Removed, k)
		}
	}
	return out, false, nil
}

// topKeys reads a YAML or JSON variables file's top-level keys, each with
// its value as YAML text to compare. The text is never returned.
func topKeys(data []byte) (map[string]string, error) {
	out := map[string]string{}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	for {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		if len(doc.Content) == 0 {
			continue
		}
		top := doc.Content[0]
		if top.Kind == yaml.ScalarNode && top.Tag == "!!null" {
			continue
		}
		if top.Kind != yaml.MappingNode {
			return nil, errors.New("not a mapping")
		}
		for i := 0; i+1 < len(top.Content); i += 2 {
			v, err := yaml.Marshal(top.Content[i+1])
			if err != nil {
				return nil, err
			}
			out[top.Content[i].Value] = string(v)
		}
	}
}

// iniSettings reads ansible.cfg's settings as section.key, each with its
// value to compare.
func iniSettings(data []byte) map[string]string {
	out := map[string]string{}
	section := ""
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64*1024), maxParsedSize)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if line[0] == '[' && strings.HasSuffix(line, "]") {
			section = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			k, v, _ = strings.Cut(line, ":")
		}
		out[section+"."+strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return out
}

// inventoryHosts reads an inventory file's hosts, each with what the file
// says about it, to compare: INI, or YAML for a .yml or .yaml file.
func inventoryHosts(p string, data []byte) (map[string]string, error) {
	if ext := strings.ToLower(path.Ext(p)); ext == ".yml" || ext == ".yaml" {
		out := map[string]string{}
		var doc yaml.Node
		if err := yaml.Unmarshal(data, &doc); err != nil {
			return nil, err
		}
		seen := map[*yaml.Node]bool{}
		var walk func(n *yaml.Node)
		walk = func(n *yaml.Node) {
			if n == nil || seen[n] {
				return
			}
			seen[n] = true
			if n.Kind == yaml.MappingNode {
				for i := 0; i+1 < len(n.Content); i += 2 {
					if n.Content[i].Value == "hosts" && n.Content[i+1].Kind == yaml.MappingNode {
						h := n.Content[i+1]
						for j := 0; j+1 < len(h.Content); j += 2 {
							v, _ := yaml.Marshal(h.Content[j+1])
							out[h.Content[j].Value] += string(v)
						}
					}
				}
			}
			for _, c := range n.Content {
				walk(c)
			}
		}
		walk(&doc)
		return out, nil
	}
	out := map[string]string{}
	section := ""
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64*1024), maxParsedSize)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if line[0] == '[' && strings.HasSuffix(line, "]") {
			section = line[1 : len(line)-1]
			continue
		}
		if strings.HasSuffix(section, ":vars") || strings.HasSuffix(section, ":children") {
			continue
		}
		words := strings.Fields(line)
		out[words[0]] += section + "|" + strings.Join(words[1:], " ") + "\n"
	}
	return out, sc.Err()
}
