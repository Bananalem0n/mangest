package ansible

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// OutsideLinkError means a link in a run's copy of the repository leads to
// a folder outside the copy. A play imported through it would have Ansible
// read the group_vars and host_vars there, which InventorySecrets does not
// look through.
type OutsideLinkError struct {
	// Path is the link's path in the copy, with forward slashes.
	Path string
}

func (e *OutsideLinkError) Error() string {
	return fmt.Sprintf("the link %q leads to a folder outside the repository", e.Path)
}

// maxVarsFiles bounds how many group_vars and host_vars files
// InventorySecrets reads. More is a *ListError of kind ListTooLarge.
const maxVarsFiles = 10000

// vaultHeader starts a file ansible-vault encrypted (is_encrypted in
// ansible/parsing/vault).
var vaultHeader = []byte("$ANSIBLE_VAULT")

// varsFiles returns the absolute paths, links not resolved, of the files
// Ansible's host_group_vars plugin could read anywhere in dir: every file
// under every group_vars or host_vars folder, sorted. For a host or group
// named X, the plugin reads X, X.yml, X.yaml or X.json in such a folder,
// or the files of a folder X there. X is any name, so every file at the
// top of the folder is taken; below it, as Ansible does, hidden and
// backup files are skipped and so is a folder whose name has an
// extension. Any extension is taken, since ansible.cfg can add to the
// ones Ansible reads.
//
// A file encrypted with ansible-vault is left out: neither this read nor
// a run from a followed file has its password (PlaybookCall.VaultFile).
//
// A folder is a group_vars or host_vars folder when the file system finds
// it by that name (isVarsFolder), as Ansible finds it, whatever case its
// own name has.
//
// Links are followed inside a group_vars or host_vars folder, as Ansible
// follows them. Elsewhere a link to a folder inside dir adds nothing, its
// files being walked where they are, and one to a folder outside dir is
// an *OutsideLinkError.
//
// There is no depth past which a file is skipped: Ansible reads a group's
// folder to any depth. Each folder is read once, so a link that loops
// ends. A folder that cannot be listed is an error, not skipped: Ansible
// may still open a file in it by name.
func varsFiles(dir string) ([]string, error) {
	return varsFilesWithVault(dir, false)
}

func varsFilesWithVault(dir string, includeVaulted bool) ([]string, error) {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, fmt.Errorf("ansible: inventory variables: %w", err)
	}
	c := varsCollector{seen: map[string]bool{}, followed: map[string]bool{}, includeVaulted: includeVaulted}
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == dir || !d.IsDir() && d.Type()&fs.ModeSymlink == 0 {
			return nil
		}
		vars, err := isVarsFolder(p)
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			info, err := os.Stat(p)
			if err != nil || !info.IsDir() {
				// A broken link, or one to a file: no folder of Ansible's.
				return nil
			}
			if vars {
				return c.folder(p)
			}
			if c.followed[p] {
				// A group's folder of files that a link stands for,
				// followed where it leads, as Ansible follows it.
				return nil
			}
			real, err := filepath.EvalSymlinks(p)
			if err != nil {
				return err
			}
			if rel, err := filepath.Rel(root, real); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				rel, _ := filepath.Rel(dir, p)
				return &OutsideLinkError{Path: filepath.ToSlash(rel)}
			}
			return nil
		}
		if d.IsDir() && vars {
			// The walk goes on below it: a group_vars folder further down,
			// in a folder that a group's files skip such as one named
			// "x.d", is one beside a playbook there.
			return c.folder(p)
		}
		return nil
	})
	if err != nil {
		var ol *OutsideLinkError
		var le *ListError
		if errors.As(err, &ol) || errors.As(err, &le) {
			return nil, err
		}
		return nil, fmt.Errorf("ansible: inventory variables: %w", err)
	}
	slices.Sort(c.files)
	return slices.Compact(c.files), nil
}

// varsNames are the folders the host_group_vars plugin opens beside an
// inventory or a playbook.
var varsNames = [...]string{"group_vars", "host_vars"}

// isVarsFolder reports whether the entry at p is the one its folder's
// file system finds for the name group_vars or host_vars. Ansible opens
// those names through the file system, and a volume that folds case, as a
// Mac's does by default, finds Group_Vars, HOST_VARS and even "hoﬆ_vars"
// (its "ﬆ" folds to "st") for them. Asking the file system, rather than
// comparing names, finds what Ansible finds on any volume.
func isVarsFolder(p string) (bool, error) {
	name := filepath.Base(p)
	if slices.Contains(varsNames[:], name) {
		return true, nil
	}
	entry, err := os.Lstat(p)
	if err != nil {
		return false, err
	}
	for _, v := range varsNames {
		found, err := os.Lstat(filepath.Join(filepath.Dir(p), v))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		if os.SameFile(entry, found) {
			return true, nil
		}
	}
	return false, nil
}

type varsCollector struct {
	files          []string
	includeVaulted bool
	// seen holds the folders read, links resolved, so a link that loops
	// ends.
	seen map[string]bool
	// followed holds the paths, links not resolved, of the folders read
	// for a group's or host's files, links among them.
	followed map[string]bool
}

// folder takes the files of a group_vars or host_vars folder.
func (c *varsCollector) folder(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		// A broken link, or one that loops: Ansible finds no file there
		// either.
		info, err := os.Stat(p)
		if err != nil {
			continue
		}
		if info.IsDir() {
			if err := c.below(p); err != nil {
				return err
			}
		} else if info.Mode().IsRegular() {
			if err := c.add(p); err != nil {
				return err
			}
		}
	}
	return nil
}

// below takes the files of a folder for one host or group, the way
// _get_dir_vars_files in ansible/parsing/dataloader.py finds them, to any
// depth.
func (c *varsCollector) below(dir string) error {
	c.followed[dir] = true
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	if c.seen[real] {
		return nil
	}
	c.seen[real] = true
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") || strings.HasSuffix(name, "~") {
			continue
		}
		p := filepath.Join(dir, name)
		info, err := os.Stat(p)
		if err != nil {
			continue
		}
		switch {
		case info.IsDir() && filepath.Ext(name) == "":
			if err := c.below(p); err != nil {
				return err
			}
		case info.Mode().IsRegular():
			if err := c.add(p); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *varsCollector) add(p string) error {
	if !c.includeVaulted && vaulted(p) {
		return nil
	}
	if len(c.files) >= maxVarsFiles {
		return &ListError{Kind: ListTooLarge}
	}
	c.files = append(c.files, p)
	return nil
}

// maxVaultedSize bounds how much of a file vaulted reads. A larger one is
// taken as not encrypted, and read.
const maxVaultedSize = 16 << 20

// vaulted reports whether Ansible takes the file at p for one encrypted
// with ansible-vault: text of ASCII only that starts with its header.
func vaulted(p string) bool {
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxVaultedSize+1))
	if err != nil || len(b) > maxVaultedSize || !bytes.HasPrefix(b, vaultHeader) {
		return false
	}
	for _, c := range b {
		if c >= 0x80 {
			return false
		}
	}
	return true
}

// varsSource writes in scratch an inventory of one empty group for each
// of files, named f0, f1 and so on, beside a group_vars folder that links
// each group's name to its file, and returns the arguments that have
// ansible-inventory read it with each group's variables. The links are
// the files' paths as they are, so Ansible follows the links the run
// follows. No group has a host, so nothing would connect anywhere.
func varsSource(scratch string, files []string) ([]string, error) {
	dir := filepath.Join(scratch, "vars")
	if err := os.MkdirAll(filepath.Join(dir, "group_vars"), 0o700); err != nil {
		return nil, err
	}
	var inv strings.Builder
	for i, f := range files {
		name := "f" + strconv.Itoa(i)
		if err := os.Symlink(f, filepath.Join(dir, "group_vars", name)); err != nil {
			return nil, err
		}
		inv.WriteString("[" + name + "]\n")
	}
	path := filepath.Join(dir, "groups.ini")
	if err := os.WriteFile(path, []byte(inv.String()), 0o600); err != nil {
		return nil, err
	}
	// --export keeps each group's variables with the group: none has a
	// host to hold them.
	return []string{"--export", "--inventory", path}, nil
}

// WriteVaultFile writes, for a run from a followed file, a vault password
// file whose password is random and opens nothing, and returns an error
// if Ansible could not read its path in a list of paths. With it in place
// of the repository's or the machine's (PlaybookCall.VaultFile), the run
// cannot decrypt what InventorySecrets cannot read, so every value it can
// print has been seen. Encrypted variables are not supported here.
func WriteVaultFile(path string) error {
	// Ansible splits the identity list on ",".
	if strings.Contains(path, ",") {
		return fmt.Errorf("ansible: vault file: %q has a \",\" in its path", path)
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return fmt.Errorf("ansible: vault file: %w", err)
	}
	if err := os.WriteFile(path, []byte(hex.EncodeToString(b)+"\n"), 0o600); err != nil {
		return fmt.Errorf("write vault file: %w", err)
	}
	return nil
}
