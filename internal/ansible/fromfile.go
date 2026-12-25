package ansible

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// hostNamePattern is a name mangest gives Ansible to limit a call to, the
// rule a followed file's hosts must meet to become servers: no character
// that Ansible reads as part of a host pattern, and no leading "-".
var hostNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,252}$`)

// LimitName reports whether name can be written in a limit file.
func LimitName(name string) bool { return hostNamePattern.MatchString(name) }

// WriteLimit writes the file of host names that --limit @path reads, one a
// line. Names never go on Ansible's command line.
func WriteLimit(path string, hosts []string) error {
	if len(hosts) == 0 {
		return errors.New("ansible: limit: no host")
	}
	var b strings.Builder
	for _, h := range hosts {
		if !LimitName(h) {
			return fmt.Errorf("ansible: limit: host name %q cannot be limited to", h)
		}
		b.WriteString(h + "\n")
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		return fmt.Errorf("write limit: %w", err)
	}
	return nil
}

// WriteOverlay writes the second inventory that follows a repository's
// file: ansible_user, ansible_ssh_private_key_file, or both, for each of
// hosts. path must end in .yml.
//
// It is block YAML, never JSON. With only the ini and yaml plugins on, the
// ini plugin is tried first: it reads a one-line JSON document as a host
// with a strange name and succeeds, so the yaml plugin never sees it and
// the values are lost (measured on 2.21.4). The ini plugin refuses the
// line "all:", a host pattern that ends in ":", and the yaml plugin then
// reads the file. Each value is marked !unsafe, so it is never a template.
func WriteOverlay(path string, hosts []string, user, keyFile string) error {
	if !strings.HasSuffix(path, ".yml") {
		return fmt.Errorf("ansible: overlay %q does not end in .yml", path)
	}
	if user == "" && keyFile == "" {
		return errors.New("ansible: overlay: no user and no key file")
	}
	if user != "" && (hasControl(user) || !utf8.ValidString(user)) {
		return fmt.Errorf("ansible: overlay: user %q has a control character", user)
	}
	if keyFile != "" {
		if err := CheckSSHPath(keyFile); err != nil {
			return fmt.Errorf("ansible: overlay: key file %q %w", keyFile, err)
		}
	}
	var b strings.Builder
	b.WriteString("# Written by mangest: the followed file's user and key, for the chosen hosts.\nall:\n  hosts:\n")
	for _, h := range hosts {
		if !LimitName(h) {
			return fmt.Errorf("ansible: overlay: host name %q cannot be written", h)
		}
		b.WriteString("    " + yamlQuote(h) + ":\n")
		if user != "" {
			b.WriteString("      ansible_user: !unsafe " + yamlQuote(user) + "\n")
		}
		if keyFile != "" {
			b.WriteString("      ansible_ssh_private_key_file: !unsafe " + yamlQuote(sshPath(keyFile)) + "\n")
		}
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		return fmt.Errorf("write overlay inventory: %w", err)
	}
	return nil
}

// WriteBecomeOverlay writes a 0600 YAML overlay inventory assigning per-host
// ansible_become_password values marked !unsafe so manual runs targeting
// multiple servers with distinct sudo credentials give each host its own
// password without writing secrets into inventory.json.
func WriteBecomeOverlay(path string, hostPasswords map[string]string) error {
	if !strings.HasSuffix(path, ".yml") {
		return fmt.Errorf("ansible: become overlay %q does not end in .yml", path)
	}
	if len(hostPasswords) == 0 {
		return errors.New("ansible: become overlay: no host passwords")
	}
	names := make([]string, 0, len(hostPasswords))
	for h := range hostPasswords {
		names = append(names, h)
	}
	slices.Sort(names)
	var b strings.Builder
	b.WriteString("# Written by mangest: per-server become passwords.\nall:\n  hosts:\n")
	for _, h := range names {
		if !LimitName(h) {
			return fmt.Errorf("ansible: become overlay: host name %q cannot be written", h)
		}
		pw := hostPasswords[h]
		if strings.ContainsAny(pw, "\r\n\x00") || !utf8.ValidString(pw) {
			return fmt.Errorf("ansible: become overlay: invalid password for host %q", h)
		}
		b.WriteString("    " + yamlQuote(h) + ":\n")
		b.WriteString("      ansible_become_password: !unsafe " + yamlQuote(pw) + "\n")
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		return fmt.Errorf("write become overlay inventory: %w", err)
	}
	return nil
}

// WriteSettings writes, as a JSON file of extra vars, the user and key
// file a followed file's source sets, so they replace the repository's
// (docs/api-slice-2.md, "Inventory files").
//
// The overlay alone does not make them win: a host_vars or group_vars
// file beside the repository's inventory outranks any inventory, and
// Ansible's ssh takes ansible_ssh_user over ansible_user and
// ansible_ssh_private_key_file over ansible_private_key_file. Extra vars
// outrank every variable a repository can set, so the values go in as
// extra vars too, under each name Ansible reads them by. They hold for
// every host of the call: the call's hosts all come from the one file,
// whose source the values belong to. Each is marked unsafe (ExtraVars),
// so it is never a template.
func WriteSettings(path, user, keyFile string) error {
	if user == "" && keyFile == "" {
		return errors.New("ansible: settings: no user and no key file")
	}
	extra := map[string]any{}
	if user != "" {
		if hasControl(user) || !utf8.ValidString(user) {
			return fmt.Errorf("ansible: settings: user %q has a control character", user)
		}
		extra["ansible_user"], extra["ansible_ssh_user"] = user, user
	}
	if keyFile != "" {
		if err := CheckSSHPath(keyFile); err != nil {
			return fmt.Errorf("ansible: settings: key file %q %w", keyFile, err)
		}
		extra["ansible_ssh_private_key_file"], extra["ansible_private_key_file"] = sshPath(keyFile), sshPath(keyFile)
	}
	b, err := ExtraVars(extra)
	if err != nil {
		return fmt.Errorf("ansible: settings: %w", err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		return fmt.Errorf("write the file's settings: %w", err)
	}
	return nil
}

// yamlQuote is s as a single-quoted YAML scalar. s has no control
// character, so the scalar is one line.
func yamlQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// secretWords mark a variable whose value mangest hides in a run's output
// (docs/api-slice-2.md, "What mangest hides in output").
var secretWords = []string{"pass", "secret", "token", "api_key"}

// MinSecretLength is the length, in characters, from which a value is
// hidden. A shorter one would hide ordinary words.
const MinSecretLength = 6

// SecretName reports whether a variable named name holds a secret.
func SecretName(name string) bool {
	name = strings.ToLower(name)
	return slices.ContainsFunc(secretWords, func(w string) bool { return strings.Contains(name, w) })
}

// InventorySecrets returns the values of the inventory variables a run on
// call.File could print whose names SecretName marks, each value
// MinSecretLength characters or longer, sorted, without repeats. A value
// inside a list or mapping held by such a variable counts too, as does one
// held by a key so named inside any variable. Nothing it reads is written
// anywhere.
//
// It reads call.File itself, every host's and group's variables, then
// every file of every group_vars and host_vars folder in call.Dir
// (varsFiles). Ansible reads those beside the inventory, beside the
// playbook and beside each play the playbook imports, and, as the
// repository's playbook_vars_root says, beside its roles and task files
// too. Each file is read on its own, so a value that another file
// outranks is found as well. A file Ansible cannot read, such as an
// encrypted one with no password, is left out: the run cannot read
// it either (PlaybookCall.VaultFile).
//
// call.Timeout bounds the whole call. A link in call.Dir to a folder
// outside it is an *OutsideLinkError.
func InventorySecrets(ctx context.Context, call ListCall) ([]string, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, call.Timeout, errListTimedOut)
	defer cancel()
	src := fileSource(call)
	out, err := runList(ctx, call, false, func(scratch string) ([]string, error) {
		args, err := src(scratch)
		// --export keeps a group's variables with the group, so those of
		// a group with no host are found too: a play can add a host to it.
		return append(args, "--export"), err
	})
	if err != nil {
		return nil, err
	}
	values, err := parseSecrets(out)
	if err != nil {
		return nil, err
	}
	files, err := varsFilesWithVault(call.Dir, call.VaultFile != "")
	if err != nil {
		return nil, err
	}
	more, err := varsSecrets(ctx, call, files)
	if err != nil {
		return nil, err
	}
	values = append(values, more...)
	slices.Sort(values)
	return slices.Compact(values), nil
}

// DirSecrets returns the secret values held in group_vars and host_vars
// folders anywhere under call.Dir, decrypting ansible-vault files when
// call.VaultFile is set. Used when a manual-server run supplies a vault
// password credential so decrypted vault variables are hidden in output.
func DirSecrets(ctx context.Context, call ListCall) ([]string, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, call.Timeout, errListTimedOut)
	defer cancel()
	files, err := varsFilesWithVault(call.Dir, call.VaultFile != "")
	if err != nil {
		return nil, err
	}
	values, err := varsSecrets(ctx, call, files)
	if err != nil {
		return nil, err
	}
	slices.Sort(values)
	return slices.Compact(values), nil
}

// varsSecrets reads files, each as the variables of a group of its own
// (varsSource), and returns their secret values. When Ansible cannot read
// them all, it reads each half apart, down to the one file it cannot read,
// which it leaves out.
func varsSecrets(ctx context.Context, call ListCall, files []string) ([]string, error) {
	if len(files) == 0 {
		return nil, nil
	}
	out, err := runList(ctx, call, true, func(scratch string) ([]string, error) {
		return varsSource(scratch, files)
	})
	if err == nil {
		return parseSecrets(out)
	}
	var le *ListError
	if !errors.As(err, &le) {
		return nil, err
	}
	switch {
	case len(files) == 1 && le.Kind == ListFailed && le.ended:
		// Ansible read the file and refused it. The run's Ansible, with
		// the same settings, refuses it too, and prints nothing of it.
		return nil, nil
	case len(files) > 1 && (le.Kind == ListFailed || le.Kind == ListTooLarge):
		half := len(files) / 2
		a, err := varsSecrets(ctx, call, files[:half])
		if err != nil {
			return nil, err
		}
		b, err := varsSecrets(ctx, call, files[half:])
		if err != nil {
			return nil, err
		}
		return append(a, b...), nil
	}
	return nil, err
}

// parseSecrets finds the secret values in ansible-inventory's answer.
func parseSecrets(out []byte) ([]string, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(out, &top); err != nil {
		return nil, &ListError{Kind: ListFailed, Output: "ansible-inventory's answer is not the JSON it gives for --list."}
	}
	found := map[string]bool{}
	var walk func(v any, secret bool)
	walk = func(v any, secret bool) {
		switch v := v.(type) {
		case string:
			if secret && utf8.RuneCountInString(v) >= MinSecretLength {
				found[v] = true
			}
		case json.Number:
			walk(v.String(), secret)
		case []any:
			for _, e := range v {
				walk(e, secret)
			}
		case map[string]any:
			// A value marked !unsafe is printed as {"__ansible_unsafe": v}.
			if u, ok := v["__ansible_unsafe"]; ok && len(v) == 1 {
				walk(u, secret)
				return
			}
			for k, e := range v {
				walk(e, secret || SecretName(k))
			}
		}
	}
	decode := func(raw json.RawMessage) (any, error) {
		dec := json.NewDecoder(strings.NewReader(string(raw)))
		dec.UseNumber()
		var v any
		err := dec.Decode(&v)
		return v, err
	}
	for name, raw := range top {
		var group struct {
			Vars     json.RawMessage `json:"vars"`
			Hostvars json.RawMessage `json:"hostvars"`
		}
		if err := json.Unmarshal(raw, &group); err != nil {
			return nil, &ListError{Kind: ListFailed, Output: "ansible-inventory's answer has a group that is not a mapping."}
		}
		var vars []json.RawMessage
		if name == "_meta" {
			var hostvars map[string]json.RawMessage
			if len(group.Hostvars) > 0 {
				if err := json.Unmarshal(group.Hostvars, &hostvars); err != nil {
					return nil, &ListError{Kind: ListFailed, Output: "ansible-inventory's answer has no readable _meta.hostvars."}
				}
			}
			for _, h := range hostvars {
				vars = append(vars, h)
			}
		} else if len(group.Vars) > 0 {
			vars = append(vars, group.Vars)
		}
		for _, raw := range vars {
			v, err := decode(raw)
			if err != nil {
				return nil, &ListError{Kind: ListFailed, Output: "ansible-inventory's answer has variables that are not JSON."}
			}
			m, ok := v.(map[string]any)
			if !ok {
				continue
			}
			for k, e := range m {
				walk(e, SecretName(k))
			}
		}
	}
	values := make([]string, 0, len(found))
	for v := range found {
		values = append(values, v)
	}
	slices.Sort(values)
	return values, nil
}
