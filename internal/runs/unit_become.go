package runs

import (
	"bufio"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v4"
)

// Catch declared escalation before handoff. This is a compatibility check,
// not enforcement: repository code can construct tasks dynamically. The
// unit must still enforce NoNewPrivileges and an unprivileged identity.
func rejectLocalBecome(src, playbook string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return errors.New("unsupported runner source entry")
		}
		ext := strings.ToLower(filepath.Ext(path))
		config := path == filepath.Join(src, "ansible.cfg")
		if !config && path != filepath.Join(src, playbook) && ext != ".yaml" && ext != ".yml" {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		if config {
			scanner := bufio.NewScanner(f)
			for scanner.Scan() {
				line := strings.ToLower(strings.TrimSpace(scanner.Text()))
				if strings.HasPrefix(line, "become") {
					return &prepareError{"Nothing ran. Remove local privilege escalation settings from ansible.cfg."}
				}
			}
			return scanner.Err()
		}
		dec := yaml.NewDecoder(f)
		for {
			var doc yaml.Node
			err := dec.Decode(&doc)
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil || requestsBecome(&doc) {
				return &prepareError{"Nothing ran. Check the local playbook and remove requests for elevated privileges."}
			}
		}
	})
}

func requestsBecome(n *yaml.Node) bool {
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if k.Kind == yaml.AliasNode {
				k = k.Alias
			}
			if k != nil && (k.Value == "become" || k.Value == "ansible_become") {
				switch strings.ToLower(v.Value) {
				case "false", "no", "0", "off":
				default:
					return true
				}
			}
		}
	}
	for _, child := range n.Content {
		if requestsBecome(child) {
			return true
		}
	}
	return false
}
