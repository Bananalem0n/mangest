package repos

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"
)

// Scan is what mangest found in a checkout. docs/api.md, "Scan object",
// gives the rule for every field. Every list is sorted by path.
type Scan struct {
	Commit       string         `json:"commit"`
	Playbooks    []Playbook     `json:"playbooks"`
	Inventories  []string       `json:"inventories"`
	Roles        []Role         `json:"roles"`
	GroupVars    []string       `json:"group_vars"`
	HostVars     []string       `json:"host_vars"`
	Config       *string        `json:"config"`
	Requirements []Requirements `json:"requirements"`
	Findings     []Finding      `json:"findings"`
	Unreadable   []Unreadable   `json:"unreadable"`
}

// Playbook is a file whose top level is a list of plays.
type Playbook struct {
	Path  string `json:"path"`
	Plays []Play `json:"plays"`
}

// Play is one item of a playbook. For an import_playbook item, Name is
// the imported path and Hosts is empty.
type Play struct {
	Name  string `json:"name"`
	Hosts string `json:"hosts"`
}

// Role is a folder directly inside a roles folder.
type Role struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// Requirements is a requirements file. Kind is "collections", "roles" or
// "mixed".
type Requirements struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
}

// Finding is advice about a file: something that needs attention before
// a playbook that uses it runs from mangest. It never stops a run.
type Finding struct {
	Kind    string `json:"kind"`
	Path    string `json:"path"`
	Message string `json:"message"`
}

// Unreadable is a file the scan could not read or parse.
type Unreadable struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// Finding kinds.
const (
	FindingVault       = "vault_encrypted"
	FindingVarsPrompt  = "vars_prompt"
	FindingSSHKeyFile  = "ssh_key_file"
	FindingControlTask = "control_machine_task"
)

// What a finding says, by cause. With no terminal and no answer, Ansible
// skips a vars_prompt and leaves the variable at its default or unset;
// an extra var of the same name answers it (measured with core 2.21).
const (
	msgVaultFile   = "This file is encrypted with Ansible Vault. mangest cannot supply the vault password yet, so playbooks that read it will fail; run only playbooks that do not need it."
	msgVaultValues = "This file holds values encrypted with Ansible Vault. mangest cannot supply the vault password yet, so playbooks that read them will fail; run only playbooks that do not need them."
	msgVarsPrompt  = "A play in this playbook asks for a value when it starts, and mangest cannot answer, so the play gets the question's default or no value. Give the value as a run argument with the same name."
	// mangest writes each run's inventory from its own servers, with each
	// server's key file, so an inventory in the repository is not used. A
	// variables file can still outrank that inventory: playbook host_vars,
	// vars_files and role vars all do.
	msgSSHKeyInventory = "This inventory names an SSH key file to log in with. mangest builds its own inventory for each run, so this file is not used; set the key file on each server in mangest instead."
	msgSSHKeyVars      = "This file names an SSH key file to log in with, which can take the place of the key file set on a server in mangest and make the login fail. Remove the setting so that mangest's key file is used."
	msgControl         = "Part of this file runs on the computer mangest runs on, not on the chosen servers. Check that this computer has what it needs, and that this is what you want, before you run it."
)

// Why a file is unreadable. None of them holds a path on this machine.
const (
	reasonNotYAML  = "not valid YAML: "
	reasonNotINI   = "not valid INI: "
	reasonRead     = "could not be read: "
	reasonTooLarge = "larger than 4 MB, so mangest does not read it"
	reasonNotFile  = "not a regular file, so mangest does not read it"
	reasonOutside  = "a symbolic link that leads outside the repository or names a full path, so mangest does not follow it"
	reasonDangling = "a symbolic link to a file that does not exist"
	reasonLoop     = "a symbolic link that leads back to itself"
	reasonGit      = "a symbolic link that leads into the .git folder, which mangest does not scan"
)

// maxParsed bounds the size of a file the scan reads in full. Larger
// files are only checked for a vault header.
const maxParsed = 4 << 20

// maxLinks bounds the symbolic links followed for one path, as Linux does.
const maxLinks = 40

// Why realPath refused a path.
var (
	errOutside = errors.New("the path leads outside the checkout or names a full path")
	errInGit   = errors.New("the path leads into a .git folder")
)

// ErrCheckoutMissing means the repository's checkout is not in the data
// folder.
var ErrCheckoutMissing = errors.New("the repository's checkout is missing")

// Scan reads the repository's checkout as it is now, without syncing it,
// and reports what it holds. Errors: ErrNotFound, ErrCheckoutMissing, or
// the context's cause.
func (s *Service) Scan(ctx context.Context, id int64) (Scan, error) {
	// A sync swaps the checkout folder; waiting for it means the scan
	// never sees the folder half moved, and its commit is the record's.
	unlock, err := s.locks.lock(ctx, id)
	if err != nil {
		return Scan{}, err
	}
	defer unlock()
	return s.scan(ctx, id)
}

// scan is Scan for a caller that holds the repository's lock.
func (s *Service) scan(ctx context.Context, id int64) (Scan, error) {
	repo, err := s.byID(ctx, id)
	if err != nil {
		return Scan{}, err
	}
	// Files without their history are no copy: nothing says they are the
	// record's commit.
	if !s.hasCheckout(id) {
		return Scan{}, ErrCheckoutMissing
	}
	sc, err := scanTree(ctx, s.CheckoutDir(id))
	if err != nil {
		return Scan{}, err
	}
	// Sync and start-up keep the record's commit equal to the checkout's
	// HEAD, so the scan needs no git.
	sc.Commit = repo.Commit
	return sc, nil
}

// scanTree scans the folder dir. Every read goes through an os.Root, which
// refuses a symbolic link that leads outside dir, so a repository cannot
// make mangest read a file elsewhere on this machine. Every path is also
// resolved first, so that no link leads a read into .git.
func scanTree(ctx context.Context, dir string) (Scan, error) {
	w := &walker{
		findings:  map[findingKey]string{},
		listed:    map[string]bool{},
		varsRead:  map[string]bool{},
		varsFiles: map[string]bool{},
		sc: Scan{
			Playbooks:    []Playbook{},
			Inventories:  []string{},
			Roles:        []Role{},
			GroupVars:    []string{},
			HostVars:     []string{},
			Requirements: []Requirements{},
			Findings:     []Finding{},
			Unreadable:   []Unreadable{},
		},
	}
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return Scan{}, ErrCheckoutMissing
	}
	if err != nil {
		// The checkout is there but cannot be opened, for example because
		// its permissions were changed. Only a missing checkout fails the
		// scan, so this one is reported like any folder it cannot read.
		w.unreadable(".", readReason(err))
		return w.finish(), nil
	}
	// root is only read from, so closing it cannot lose anything.
	defer func() { _ = root.Close() }()
	w.root = root

	// WalkDir does not follow symbolic links to folders, so it stays in
	// the checkout and cannot loop.
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, walkErr error) error {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		if walkErr != nil {
			// The folder's contents are skipped and the walk goes on. For
			// the checkout itself, that leaves only this entry.
			w.unreadable(p, readReason(walkErr))
			return nil
		}
		if d.Name() == ".git" {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			w.folder(p)
			return nil
		}
		w.entry(p, d.Type())
		return nil
	})
	if err != nil {
		return Scan{}, err
	}
	if err := w.referencedVarsFiles(ctx); err != nil {
		return Scan{}, err
	}
	return w.finish(), nil
}

type findingKey struct{ path, kind string }

type walker struct {
	root *os.Root
	sc   Scan
	// findings keeps one message per file and kind.
	findings map[findingKey]string
	// listed holds the paths already in sc.Unreadable.
	listed map[string]bool
	// varsRead holds the files already checked as variables files.
	varsRead map[string]bool
	// varsFiles holds the files that plays name in vars_files.
	varsFiles map[string]bool
}

func (w *walker) unreadable(p, reason string) {
	if w.listed[p] {
		return
	}
	w.listed[p] = true
	w.sc.Unreadable = append(w.sc.Unreadable, Unreadable{Path: p, Reason: reason})
}

func (w *walker) finding(p, kind, message string) {
	k := findingKey{p, kind}
	if _, ok := w.findings[k]; !ok {
		w.findings[k] = message
	}
}

// folder notes a folder, or a link to one inside the checkout, that is a
// role.
func (w *walker) folder(p string) {
	if path.Base(path.Dir(p)) != "roles" {
		return
	}
	for _, sub := range []string{"tasks", "meta", "defaults"} {
		if info, err := w.stat(p + "/" + sub); err == nil && info.IsDir() {
			w.sc.Roles = append(w.sc.Roles, Role{Name: path.Base(p), Path: p})
			return
		}
	}
}

// entry handles anything WalkDir does not descend into: files, and
// symbolic links, which are followed only while they stay in the
// checkout and out of .git.
func (w *walker) entry(p string, typ fs.FileMode) {
	if typ&fs.ModeSymlink != 0 {
		info, err := w.stat(p)
		if err != nil {
			w.unreadable(p, linkReason(err))
			return
		}
		if info.IsDir() {
			// Its contents are scanned where they really are.
			w.folder(p)
			return
		}
		typ = info.Mode().Type()
	}
	if !typ.IsRegular() {
		w.unreadable(p, reasonNotFile)
		return
	}
	w.file(p)
}

// place is what a file's location says about it.
type place struct {
	inRoles, inGroupVars, inHostVars bool
	// roleData is a role's templates or files folder, which hold files
	// that are copied, not read by Ansible.
	roleData bool
	// roleVars is a role's vars or defaults folder.
	roleVars bool
	// varsDir is any folder named vars, where playbooks keep the files
	// they name in vars_files.
	varsDir      bool
	inventory    bool
	requirements bool
}

var inventoryNames = map[string]bool{
	"hosts": true, "hosts.ini": true, "hosts.yml": true, "hosts.yaml": true,
	"inventory": true, "inventory.ini": true, "inventory.yml": true, "inventory.yaml": true,
}

func placeOf(p string) place {
	parts := strings.Split(p, "/")
	dirs, base := parts[:len(parts)-1], parts[len(parts)-1]
	var pl place
	for i, d := range dirs {
		switch d {
		case "roles":
			pl.inRoles = true
			if i+2 < len(dirs) {
				switch dirs[i+2] {
				case "templates", "files":
					pl.roleData = true
				case "vars", "defaults":
					pl.roleVars = true
				}
			}
		case "group_vars":
			pl.inGroupVars = true
		case "host_vars":
			pl.inHostVars = true
		case "vars":
			pl.varsDir = true
		}
	}
	if inventoryNames[base] {
		pl.inventory = true
	} else if n := len(dirs); n > 0 && (dirs[n-1] == "inventory" || dirs[n-1] == "inventories") {
		pl.inventory = true
	}
	if base == "requirements.yml" || base == "requirements.yaml" {
		pl.requirements = len(dirs) == 0 || len(dirs) == 1 && (dirs[0] == "roles" || dirs[0] == "collections")
	}
	return pl
}

var vaultHeader = []byte("$ANSIBLE_VAULT;")

// file lists a regular file where its location puts it, then reads it if
// it is one Ansible reads as YAML, or an inventory.
func (w *walker) file(p string) {
	pl := placeOf(p)
	if pl.inventory {
		w.sc.Inventories = append(w.sc.Inventories, p)
	}
	if pl.inGroupVars {
		w.sc.GroupVars = append(w.sc.GroupVars, p)
	}
	if pl.inHostVars {
		w.sc.HostVars = append(w.sc.HostVars, p)
	}
	if p == "ansible.cfg" {
		cfg := p
		w.sc.Config = &cfg
	}

	ext := path.Ext(p)
	yamlExt := ext == ".yml" || ext == ".yaml"
	// Ansible reads variables files with these extensions, or none.
	varsFile := (pl.inGroupVars || pl.inHostVars || pl.roleVars) && (ext == "" || yamlExt || ext == ".json")

	if !yamlExt && !varsFile && !pl.inventory && !pl.requirements && p != "ansible.cfg" {
		w.vaultHeaderOnly(p)
		return
	}
	data, err := w.read(p, maxParsed+1)
	if err != nil {
		w.unreadable(p, readReason(err))
		return
	}
	if bytes.HasPrefix(data, vaultHeader) {
		w.finding(p, FindingVault, msgVaultFile)
		return
	}
	if len(data) > maxParsed {
		w.unreadable(p, reasonTooLarge)
		return
	}
	if p == "ansible.cfg" {
		if problem := configProblem(data); problem != "" {
			w.unreadable(p, reasonNotINI+problem)
		}
		return
	}
	if pl.roleData && !varsFile && !pl.inventory && !pl.requirements {
		w.roleData(p, data)
		return
	}
	keyMsg := msgSSHKeyVars
	if pl.inventory && !varsFile && !pl.varsDir {
		keyMsg = msgSSHKeyInventory
	}
	if pl.inventory && !varsFile && !yamlExt && ext != ".json" {
		w.inventory(p, data, keyMsg)
		return
	}
	docs, err := parseYAML(data)
	if err != nil {
		w.unreadable(p, notYAML(err))
		return
	}
	if varsFile || pl.inventory || pl.varsDir {
		w.variables(p, docs, keyMsg)
	} else if anyNode(docs, isVaultValue) {
		w.finding(p, FindingVault, msgVaultValues)
	}
	if varsFile {
		// group_vars, host_vars and a role's variables hold no plays or
		// tasks.
		return
	}
	if pl.requirements {
		w.sc.Requirements = append(w.sc.Requirements, Requirements{Path: p, Kind: requirementsKind(p, docs)})
	}
	w.playsAndTasks(p, docs, !pl.inRoles)
}

func notYAML(err error) string {
	return reasonNotYAML + strings.TrimPrefix(err.Error(), "yaml: ")
}

// roleData checks a YAML file in a role's templates or files folder.
// Ansible copies these to servers rather than reading them, so they are
// never playbooks and only values tagged !vault are looked for. A file
// that does not parse is unreadable, unless it holds Jinja syntax: then
// it is a template, which is YAML only once it is filled in.
func (w *walker) roleData(p string, data []byte) {
	docs, err := parseYAML(data)
	if err != nil {
		if !hasJinja(data) {
			w.unreadable(p, notYAML(err))
		}
		return
	}
	if anyNode(docs, isVaultValue) {
		w.finding(p, FindingVault, msgVaultValues)
	}
}

// hasJinja reports whether data holds one of Jinja's default opening
// delimiters, the ones Ansible's template module fills in.
func hasJinja(data []byte) bool {
	for _, open := range []string{"{{", "{%", "{#"} {
		if bytes.Contains(data, []byte(open)) {
			return true
		}
	}
	return false
}

// inventory checks an inventory whose extension is not .yml, .yaml or
// .json. Ansible tries one with no extension as YAML first, then reads it
// as INI.
func (w *walker) inventory(p string, data []byte, keyMsg string) {
	if path.Ext(p) == "" {
		if docs, err := parseYAML(data); err == nil && len(docs) == 1 && isMapping(top(docs[0])) {
			w.variables(p, docs, keyMsg)
			return
		}
	}
	if !readsAsINI(p, data) {
		return
	}
	// A file inside an inventory folder may be read with the rest of the
	// folder, so it is not read as standalone.
	standalone := !slices.ContainsFunc(strings.Split(path.Dir(p), "/"), func(d string) bool {
		return d == "inventory" || d == "inventories"
	})
	keyFile, problem := iniInventory(data, standalone)
	if problem != "" {
		w.unreadable(p, reasonNotINI+problem)
		return
	}
	if keyFile {
		w.finding(p, FindingSSHKeyFile, keyMsg)
	}
}

// variables checks a variables file or an inventory for vault values and
// a key file setting.
func (w *walker) variables(p string, docs []*yamlNode, keyMsg string) {
	w.varsRead[p] = true
	if anyNode(docs, isVaultValue) {
		w.finding(p, FindingVault, msgVaultValues)
	}
	if anyNode(docs, setsKeyFile) {
		w.finding(p, FindingSSHKeyFile, keyMsg)
	}
}

// noteVarsFiles remembers the files a play names in vars_files, in both
// places Ansible looks for one: a vars folder beside the playbook, then
// the playbook's own folder. A name with a template in it, a full path,
// or one that leads out of the checkout or into .git is skipped.
func (w *walker) noteVarsFiles(p string, play *yamlNode) {
	for _, name := range varsFileNames(value(play, "vars_files")) {
		if name == "" || strings.Contains(name, "{{") || strings.Contains(name, "{%") ||
			strings.HasPrefix(name, "/") || strings.HasPrefix(name, "~") {
			continue
		}
		candidates := []string{path.Join(path.Dir(p), name)}
		if first, _, _ := strings.Cut(name, "/"); first != "vars" {
			candidates = append(candidates, path.Join(path.Dir(p), "vars", name))
		}
		for _, c := range candidates {
			if c == "." || c == ".." || strings.HasPrefix(c, "../") || slices.Contains(strings.Split(c, "/"), ".git") {
				continue
			}
			w.varsFiles[c] = true
		}
	}
}

// referencedVarsFiles checks the files that plays name in vars_files
// which the walk did not already check as variables files, such as
// secrets/settings.yml. Ansible reads one as YAML whatever its extension.
// A name that matches no file is left for Ansible to report when it runs.
func (w *walker) referencedVarsFiles(ctx context.Context) error {
	for _, p := range slices.Sorted(maps.Keys(w.varsFiles)) {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		if w.varsRead[p] || w.listed[p] {
			continue
		}
		// A name that leads out of the checkout or into .git is not
		// read either.
		if info, err := w.stat(p); err != nil || !info.Mode().IsRegular() {
			continue
		}
		data, err := w.read(p, maxParsed+1)
		switch {
		case err != nil:
			w.unreadable(p, readReason(err))
		case bytes.HasPrefix(data, vaultHeader):
			w.finding(p, FindingVault, msgVaultFile)
		case len(data) > maxParsed:
			w.unreadable(p, reasonTooLarge)
		default:
			if docs, err := parseYAML(data); err != nil {
				w.unreadable(p, notYAML(err))
			} else {
				w.variables(p, docs, msgSSHKeyVars)
			}
		}
	}
	return nil
}

// vaultHeaderOnly checks a file the scan does not otherwise read.
func (w *walker) vaultHeaderOnly(p string) {
	head, err := w.read(p, int64(len(vaultHeader)))
	if err != nil {
		w.unreadable(p, readReason(err))
		return
	}
	if bytes.Equal(head, vaultHeader) {
		w.finding(p, FindingVault, msgVaultFile)
	}
}

// playsAndTasks lists a playbook when listable, and checks plays and task
// lists for findings wherever they are, such as a role's tasks.
func (w *walker) playsAndTasks(p string, docs []*yamlNode, listable bool) {
	if len(docs) == 1 {
		if items, ok := playItems(docs[0]); ok {
			plays := make([]Play, 0, len(items))
			for _, item := range items {
				if imported := importOf(item); imported != nil {
					plays = append(plays, Play{Name: text(imported)})
					continue
				}
				plays = append(plays, Play{Name: text(value(item, "name")), Hosts: hostsText(value(item, "hosts"))})
				w.noteVarsFiles(p, item)
				if value(item, "vars_prompt") != nil {
					w.finding(p, FindingVarsPrompt, msgVarsPrompt)
				}
				if text(value(item, "connection")) == "local" {
					w.finding(p, FindingControlTask, msgControl)
				}
				for _, section := range []string{"pre_tasks", "tasks", "post_tasks", "handlers"} {
					if runsLocally(value(item, section), map[*yamlNode]bool{}) {
						w.finding(p, FindingControlTask, msgControl)
					}
				}
			}
			if listable {
				w.sc.Playbooks = append(w.sc.Playbooks, Playbook{Path: p, Plays: plays})
			}
			return
		}
	}
	// Any other list is read as tasks: a role's tasks or handlers, or a
	// file a playbook includes.
	seen := map[*yamlNode]bool{}
	for _, doc := range docs {
		if runsLocally(top(doc), seen) {
			w.finding(p, FindingControlTask, msgControl)
			return
		}
	}
}

func (w *walker) read(p string, limit int64) ([]byte, error) {
	real, err := w.realPath(p)
	if err != nil {
		return nil, err
	}
	f, err := w.root.Open(real)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() // read only
	return io.ReadAll(io.LimitReader(f, limit))
}

// stat follows p's links as realPath does, then stats what they lead to.
func (w *walker) stat(p string) (fs.FileInfo, error) {
	real, err := w.realPath(p)
	if err != nil {
		return nil, err
	}
	return w.root.Stat(real)
}

// realPath follows the symbolic links in p, a slash path inside the
// checkout, and returns the path with no links that they lead to. os.Root
// keeps a link from leaving the checkout, but cannot say where one leads;
// this refuses any path that goes through a folder named .git, which the
// walk skips, even when a link inside it leads back out. Links that leave
// the checkout or name a full path are refused as os.Root refuses them.
func (w *walker) realPath(p string) (string, error) {
	var done []string
	todo := strings.Split(p, "/")
	links := 0
	for len(todo) > 0 {
		name := todo[0]
		todo = todo[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			if len(done) == 0 {
				return "", errOutside
			}
			done = done[:len(done)-1]
			continue
		case ".git":
			return "", errInGit
		}
		cur := strings.Join(append(slices.Clip(done), name), "/")
		info, err := w.root.Lstat(cur)
		if err != nil {
			return "", err
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			done = append(done, name)
			continue
		}
		if links++; links > maxLinks {
			return "", &fs.PathError{Op: "readlink", Path: cur, Err: syscall.ELOOP}
		}
		target, err := w.root.Readlink(cur)
		if err != nil {
			return "", err
		}
		if target == "" {
			return "", &fs.PathError{Op: "readlink", Path: cur, Err: syscall.ENOENT}
		}
		if path.IsAbs(target) {
			return "", errOutside
		}
		todo = append(strings.Split(target, "/"), todo...)
	}
	if len(done) == 0 {
		return ".", nil
	}
	return strings.Join(done, "/"), nil
}

// finish sorts every list and returns the scan.
func (w *walker) finish() Scan {
	for k, msg := range w.findings {
		w.sc.Findings = append(w.sc.Findings, Finding{Kind: k.kind, Path: k.path, Message: msg})
	}
	slices.SortFunc(w.sc.Findings, func(a, b Finding) int {
		return cmp.Or(strings.Compare(a.Path, b.Path), strings.Compare(a.Kind, b.Kind))
	})
	slices.SortFunc(w.sc.Playbooks, func(a, b Playbook) int { return strings.Compare(a.Path, b.Path) })
	slices.SortFunc(w.sc.Roles, func(a, b Role) int { return strings.Compare(a.Path, b.Path) })
	slices.SortFunc(w.sc.Requirements, func(a, b Requirements) int { return strings.Compare(a.Path, b.Path) })
	slices.SortFunc(w.sc.Unreadable, func(a, b Unreadable) int { return strings.Compare(a.Path, b.Path) })
	slices.Sort(w.sc.Inventories)
	slices.Sort(w.sc.GroupVars)
	slices.Sort(w.sc.HostVars)
	return w.sc
}

// readReason says why a file or folder could not be read. Only the
// system's own reason is kept: the error's path is a path on this machine.
func readReason(err error) string {
	switch {
	case errors.Is(err, errInGit):
		return reasonGit
	case errors.Is(err, errOutside):
		return reasonOutside
	}
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return reasonRead + pe.Err.Error()
	}
	return reasonRead + "an unknown error"
}

// linkReason says why a symbolic link was not followed. A link out of the
// checkout or to a full path is refused with errOutside by realPath, or
// by os.Root with an error that is not a system error number, so that is
// the remaining case.
func linkReason(err error) string {
	var errno syscall.Errno
	switch {
	case errors.Is(err, errInGit):
		return reasonGit
	case errors.Is(err, fs.ErrNotExist):
		return reasonDangling
	case errors.Is(err, syscall.ELOOP):
		return reasonLoop
	case errors.As(err, &errno):
		return readReason(err)
	}
	return reasonOutside
}

// keyFileVars are the variables that name an SSH private key file.
var keyFileVars = map[string]bool{"ansible_ssh_private_key_file": true, "ansible_private_key_file": true}

// requirementsKind reads a requirements file's kind from its content: a
// list is the old roles-only form. A file that names neither falls back
// to its folder.
func requirementsKind(p string, docs []*yamlNode) string {
	if len(docs) > 0 {
		t := top(docs[0])
		if t != nil && t.Kind == yamlSequence {
			return "roles"
		}
		roles, collections := value(t, "roles") != nil, value(t, "collections") != nil
		switch {
		case roles && collections:
			return "mixed"
		case collections:
			return "collections"
		case roles:
			return "roles"
		}
	}
	if strings.HasPrefix(p, "collections/") {
		return "collections"
	}
	return "roles"
}
