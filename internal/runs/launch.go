package runs

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"mangest/internal/ansible"
	"mangest/internal/sandbox"
	"mangest/internal/servers"
)

// launch makes the run's folder and starts Ansible in it, then follows the
// run to its end in a goroutine of its own.
func (s *Service) launch(ctx context.Context, id int64, c checked, inventory []byte, ssh bool, notes []string, a *active) (launchErr error) {
	// The last guard: the run's ssh reads only the keys of its own
	// servers, each confirmed for its present address and port.
	knownHosts, err := servers.RunKnownHosts(s.dataDir, c.Servers)
	if err != nil {
		var ue *servers.UntrustedError
		if errors.As(err, &ue) {
			return &prepareError{UntrustedMessage(ue)}
		}
		return err
	}
	dir := s.Dir(id)
	// Ids are never given out twice, so a folder with this one is left
	// from a database that was replaced, and no run of this one owns it.
	if !c.unit {
		if err := removeTree(dir); err != nil {
			return fmt.Errorf("clear %s: %w", dir, err)
		}
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	if c.unit {
		// Only clean files below a directory this attempt actually created.
		defer func() {
			if launchErr != nil {
				launchErr = errors.Join(launchErr, s.cleanUnit(id), removeTree(filepath.Join(dir, "src")), removeTree(filepath.Join(dir, ".secrets")))
			}
		}()
	}
	artifacts := s.ArtifactsDir(id)
	if err := os.Mkdir(artifacts, 0o700); err != nil {
		return err
	}
	inputs := dir
	if c.unit {
		inputs = filepath.Join(dir, "ro")
		if err := os.Mkdir(inputs, 0700); err != nil {
			return err
		}
	}
	knownHostsPath := filepath.Join(inputs, "known_hosts")
	if err := os.WriteFile(knownHostsPath, knownHosts, 0o600); err != nil {
		return err
	}
	secretsDir := filepath.Join(dir, ".secrets")
	keepSecrets := false
	defer func() {
		if !keepSecrets && !c.unit {
			_ = removeTree(secretsDir)
		}
	}()
	var credSecrets []string
	var becomePassFile, becomeOverlayFile, vaultPassFile, secretExtraVars string
	if !c.unit && s.creds != nil {
		var err error
		credSecrets, becomePassFile, becomeOverlayFile, vaultPassFile, secretExtraVars, inventory, err = s.prepareCredentials(ctx, secretsDir, c, inventory)
		if err != nil {
			return err
		}
	}
	if c.unit && ssh && c.File == nil {
		hosts := make([]ansible.Host, len(c.Servers))
		for i, srv := range c.Servers {
			hosts[i] = srv.AnsibleHost()
			hosts[i].KeyFile = unitKeyPath(fmt.Sprint(id), *srv.SSHCredentialID)
		}
		inventory, err = ansible.UnitInventory(hosts)
		if err != nil {
			return err
		}
	}
	inventoryPath := filepath.Join(inputs, "inventory.json")
	if c.File == nil {
		if err := os.WriteFile(inventoryPath, inventory, 0o600); err != nil {
			return err
		}
	}
	vars := make(map[string]any, len(c.arguments)+2)
	for k, v := range c.arguments {
		vars[k] = v
	}
	vars["mangest_artifacts_dir"] = artifacts
	if c.unit {
		vars["mangest_artifacts_dir"] = sandbox.Artifacts
		for _, srv := range c.Servers {
			if srv.Connection == servers.ConnectionLocal {
				vars["ansible_become"] = false
			}
		}
	}
	vars["mangest_run_id"] = id
	extraVars, err := ansible.ExtraVars(vars)
	if err != nil {
		return err
	}
	argsPath := filepath.Join(inputs, "args.json")
	if err := os.WriteFile(argsPath, extraVars, 0o600); err != nil {
		return err
	}
	src := filepath.Join(dir, "src")
	source := c.Source
	if source == nil {
		source = s.source
	}
	// A copy can take long. A run asked to stop meanwhile stops copying
	// at once, so it ends as promptly as one whose Ansible runs.
	exportCtx, stopExport := context.WithCancelCause(ctx)
	defer stopExport(nil)
	go func() {
		select {
		case <-a.stopRequested:
			stopExport(errStopRequested)
		case <-exportCtx.Done():
		}
	}()
	if err := source.Export(exportCtx, c.RepositoryID, c.Commit, src); err != nil {
		return fmt.Errorf("copy the repository's files: %w", err)
	}
	if c.Verify != nil {
		if err := c.Verify(src); err != nil {
			return err
		}
	}
	// A link in the repository can lead outside its files. Ansible gets
	// the playbook and the repository's ansible.cfg only when each is a
	// file inside this run's copy, links followed.
	if !fileInside(src, c.playbookPath) {
		return &prepareError{fmt.Sprintf("Nothing ran: the playbook %s is not a file inside the repository at commit %.12s. Choose a playbook that is a file in the repository, not a link that leads outside it, then start the run again.",
			c.Playbook, c.Commit)}
	}
	if c.File != nil && c.File.Copy != "" {
		// The other repository's files go inside the run's copy, so the
		// group_vars and host_vars beside the file apply, and
		// they are deleted with the copy however the run ends.
		inv := filepath.Join(src, inventoryCopy)
		if _, err := os.Lstat(inv); !errors.Is(err, fs.ErrNotExist) {
			return &prepareError{fmt.Sprintf("Nothing ran: the repository has a folder named %s at commit %.12s, where mangest puts the inventory's repository. Rename that folder, then start the run again.",
				inventoryCopy, c.Commit)}
		}
		if err := os.Rename(filepath.Join(c.File.Copy, "files"), inv); err != nil {
			return fmt.Errorf("move the inventory's repository into the run's copy: %w", err)
		}
		c.filePath = filepath.Join(inventoryCopy, c.filePath)
	}
	call := ansible.PlaybookCall{
		Dir:                src,
		Playbook:           c.playbookPath,
		Inventory:          inventoryPath,
		Overlay:            becomeOverlayFile,
		ExtraVars:          argsPath,
		SecretExtraVars:    secretExtraVars,
		BecomePasswordFile: becomePassFile,
		Check:              c.DryRun,
		Diff:               c.ShowDiff,
		Tags:               c.Tags,
		SkipTags:           c.SkipTags,
		SSH:                ssh,
		KnownHostsFile:     knownHostsPath,
	}
	// Ansible reads ansible.cfg from its working folder by itself, so one
	// that leads outside cannot just be left out.
	if _, err := os.Lstat(filepath.Join(src, "ansible.cfg")); !errors.Is(err, fs.ErrNotExist) {
		if !fileInside(src, "ansible.cfg") {
			return &prepareError{fmt.Sprintf("Nothing ran: the repository's ansible.cfg at commit %.12s is not a file inside the repository. Make ansible.cfg a plain file in the repository, or remove it, then start the run again.",
				c.Commit)}
		}
		call.Config = filepath.Join(src, "ansible.cfg")
	}
	if vaultPassFile != "" {
		call.VaultFile = vaultPassFile
	}
	var secrets []string
	if c.File != nil && c.unit {
		// The file's values that need hiding are refused instead; the
		// stored key's lines are hidden once it is written (prepareUnit).
		if err := s.unitFile(exportCtx, id, inputs, src, c, call.Config); err != nil {
			return err
		}
	} else if c.File != nil {
		if secrets, err = s.fromFile(exportCtx, dir, src, c, &call); err != nil {
			return err
		}
	} else if call.VaultFile != "" {
		dirSecrets, err := ansible.DirSecrets(exportCtx, ansible.ListCall{
			Dir:       src,
			Config:    call.Config,
			VaultFile: call.VaultFile,
			Timeout:   secretsTimeout,
		})
		if err != nil {
			var ol *ansible.OutsideLinkError
			if errors.As(err, &ol) {
				return &prepareError{fmt.Sprintf("Nothing ran: at commit %.12s the repository has a link, %q, to a folder outside it, where Ansible could read inventory variables that mangest cannot hide. Remove the link, then start the run again.",
					c.Commit, ol.Path)}
			}
			var le *ansible.ListError
			if errors.As(err, &le) {
				return &prepareError{fmt.Sprintf("Nothing ran: mangest could not read the repository's variable files at commit %.12s, so it could not hide vault secrets in the output. Check the repository's group_vars and host_vars, then start the run again.",
					c.Commit)}
			}
			return fmt.Errorf("read the repository's vault secrets: %w", err)
		}
		secrets = append(secrets, dirSecrets...)
	}
	secrets = append(secrets, credSecrets...)
	if c.DryRun {
		// Read before Ansible can change the copy.
		untrusted, err := ansible.UntrustedCheckMode(src)
		if err != nil {
			return err
		}
		a.untrusted = untrusted
	}
	log, err := os.OpenFile(s.OutputPath(id), os.O_WRONLY|os.O_CREATE|os.O_EXCL|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	out := &output{log: log, grew: &a.grew, values: newValueHider(secrets), dir: dir}
	for _, srv := range c.Servers {
		out.names = append(out.names, srv.Name)
	}
	if c.DryRun {
		out.tasks = &ansible.RealTasks{}
	}
	a.logged.Store(true)
	a.grew.notify()
	if c.unit {
		return s.launchUnit(ctx, id, c, call, out, notes, a)
	}
	// A run cancelled while it was prepared starts no process at all. One
	// cancelled from here until its Ansible is let run ends the held
	// process instead (active.release), and one cancelled after is stopped
	// by its guard.
	select {
	case <-a.stopRequested:
		return errors.Join(errStopRequested, out.close())
	default:
	}
	// A bound run's last guard: past it, Ansible may run, and the run is
	// recorded as handed (docs/api-execution.md, 6.4).
	if err := s.authorizeLaunch(context.WithoutCancel(ctx), id, c); err != nil {
		return errors.Join(err, out.close())
	}
	// What Ansible is given, recorded last, so a run that stopped before
	// this point shows that nothing of it reached Ansible.
	if err := s.recordExecution(context.WithoutCancel(ctx), id, c, call); err != nil {
		return errors.Join(err, out.close())
	}
	// The run outlives the call that started it.
	runCtx, cancel := context.WithCancel(context.Background())
	p, err := ansible.StartHeld(runCtx, call, out)
	if err != nil {
		cancel()
		return errors.Join(err, out.close())
	}
	if s.ansibleStarted != nil {
		s.ansibleStarted(id, p.Pid())
	}
	// Ansible runs only once what identifies it is in the run's folder. A
	// mangest stopped abruptly before then leaves a held process, which
	// ends with it before Ansible runs; one stopped after leaves the file
	// a later mangest finds Ansible's processes by. A run asked to stop
	// before then ends here, with no Ansible run, and Start returns it
	// ended as asked.
	ident, err := s.noteAnsible(id, p)
	if err == nil {
		err = a.release(p)
	}
	if err != nil {
		p.Abort()
		_, waitErr := p.Wait()
		cancel()
		return errors.Join(err, waitErr, s.forgetAnsible(id), out.close())
	}
	keepSecrets = true
	s.wg.Add(2)
	go func() {
		defer s.wg.Done()
		defer close(a.guarded)
		a.guardErr = guard(a, p, time.Duration(c.TimeoutSeconds)*time.Second)
	}()
	go func() {
		defer s.wg.Done()
		defer cancel()
		// The file then names the program Ansible's process runs. On
		// macOS, what Ansible starts is found by the versions Ansible has
		// as it runs, after Ansible has exited too; without them, it is
		// still found while Ansible runs, and by Ansible's unique id. It
		// is written here, while the run goes on, and before follow
		// removes the file as the run ends.
		var noteErr error
		if ran := p.Running(ident); ran.Program != ident.Program || !slices.Equal(ran.Versions, ident.Versions) {
			noteErr = s.writeAnsible(id, ran)
		}
		a.err = errors.Join(noteErr, s.follow(id, c, p, out, src, notes, a))
		s.mu.Lock()
		delete(s.active, id)
		s.mu.Unlock()
		close(a.done)
	}()
	return nil
}
