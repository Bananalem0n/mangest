package api

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"mangest/internal/access"
	"mangest/internal/ansible"
	"mangest/internal/repos"
	"mangest/internal/sandbox"
	"mangest/internal/servers"
	"mangest/internal/targets"
	"mangest/internal/tasks"
)

func (s *Server) routeTargets() {
	s.handleProject("GET", "/tasks/{id}/targets", access.Viewer, s.taskTargets)
}

type targetServer struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	// Targeted is nil when mangest cannot tell.
	Targeted *bool `json:"targeted"`
	MayRun   bool  `json:"may_run"`
}

type targetsAnswer struct {
	Playbook        string         `json:"playbook"`
	Commit          string         `json:"commit"`
	Servers         []targetServer `json:"servers"`
	PinnedServerIDs []int64        `json:"pinned_server_ids"`
	Notes           []string       `json:"notes"`
}

// taskTargets answers which of the project's servers the task's playbook
// targets (docs/api-slice-3.md, "Which servers the playbook targets"). It
// reads the checkout as it is and never syncs.
func (s *Server) taskTargets(w http.ResponseWriter, r *http.Request, sc scope) error {
	t, err := s.projectTask(r, sc)
	if err != nil {
		return err
	}
	if s.targets == nil || s.servers == nil || s.repos == nil {
		return errNoTasks
	}
	ctx := r.Context()
	in := true
	list, err := s.servers.List(ctx, sc.project, servers.Filter{InInventory: &in})
	if err != nil {
		return err
	}
	scan, err := s.repos.Scan(ctx, t.RepositoryID)
	if err != nil {
		return repoError(err, "")
	}
	out := targetsAnswer{Playbook: t.Playbook, Commit: scan.Commit, Servers: []targetServer{}, PinnedServerIDs: []int64{}, Notes: []string{}}
	answer := map[int64]*bool{}
	reason := ""
	switch {
	case tasks.PlaybookStatus(scan, t.Playbook) != tasks.PlaybookPresent:
		reason = fmt.Sprintf("the playbook %s is not in the repository at commit %.12s", t.Playbook, scan.Commit)
	case templated(scan.Playbooks, t.Playbook):
		reason = "its hosts line, or a play's name, is a variable"
	}
	// Servers by where they come from: 0 for those added by hand.
	bySource := map[int64][]servers.Server{}
	var order []int64
	for _, srv := range list {
		var src int64
		if srv.InventorySourceID != nil {
			src = *srv.InventorySourceID
		}
		if _, ok := bySource[src]; !ok {
			order = append(order, src)
		}
		bySource[src] = append(bySource[src], srv)
	}
	for _, src := range order {
		group := bySource[src]
		what := "the servers added by hand"
		inv := targets.Inventory{}
		if src == 0 {
			for _, srv := range group {
				inv.Hosts = append(inv.Hosts, srv.AnsibleHost())
			}
		} else {
			f, err := s.inventory.Get(ctx, sc.project, src)
			if err != nil {
				return inventoryError(err)
			}
			what = "the servers from " + f.Path
			inv.RepositoryID, inv.Commit, inv.Path = f.RepositoryID, f.ReadCommit, f.Path
		}
		why := reason
		var names map[string]bool
		if why == "" && src != 0 && inv.Commit == "" {
			why = "its file has not been read yet"
		}
		if why == "" {
			names, err = s.targets.Targeted(ctx, t.RepositoryID, scan.Commit, t.Playbook, inv)
			var le *ansible.ListHostsError
			var te *targets.TemplatedError
			switch {
			case errors.As(err, &te) && te.Keyword == "":
				why = fmt.Sprintf("%s cannot be read as a playbook", te.Playbook)
			case errors.As(err, &te):
				why = fmt.Sprintf("a play's %s in %s is a variable, and Ansible would run it to list the hosts", te.Keyword, te.Playbook)
			case errors.As(err, &le):
				why = "Ansible could not list them"
				s.log.Warn("ansible could not list a playbook's hosts", "task", t.ID, "output", le.Output)
			case errors.Is(err, sandbox.ErrReadIsolation):
				why = "mangest cannot list targets in a sandbox"
			case errors.Is(err, repos.ErrCheckoutMissing):
				why = "mangest's copy of the repository of " + inv.Path + " is missing; sync that repository"
			case errors.Is(err, ansible.ErrPlaybookNotInstalled):
				why = "Ansible is not installed"
			case err != nil:
				s.log.Error("list a playbook's hosts", "task", t.ID, "error", err)
				why = "Ansible could not list them"
			}
		}
		if why != "" {
			out.Notes = append(out.Notes, fmt.Sprintf("mangest cannot tell which of %s this playbook targets: %s. All of them are offered.", what, why))
		}
		for _, srv := range group {
			if why != "" {
				answer[srv.ID] = nil
				continue
			}
			hit := names[srv.Name]
			answer[srv.ID] = &hit
		}
	}
	mayProtected, err := s.access.MayRunTaskProtected(ctx, sc.person, sc.role, sc.project, t.ID)
	if err != nil {
		return err
	}
	runnable := map[int64]bool{}
	for _, srv := range list {
		mr := !srv.Environment.Protected || mayProtected
		t := answer[srv.ID]
		if (t == nil || *t) && mr {
			runnable[srv.ID] = true
		}
		out.Servers = append(out.Servers, targetServer{
			ID:       srv.ID,
			Name:     srv.Name,
			Targeted: t,
			MayRun:   mr,
		})
	}
	for _, sid := range t.PinnedServerIDs {
		if runnable[sid] {
			out.PinnedServerIDs = append(out.PinnedServerIDs, sid)
		}
	}
	if len(t.Pins) > 0 && len(out.PinnedServerIDs) == 0 {
		out.Notes = append(out.Notes, "This task's pinned server groups currently match no runnable servers.")
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// templated reports whether a play of playbook has a template in its hosts
// or its name: Ansible would evaluate it to list the hosts, with values
// only a run has, and a lookup in it would run on this machine.
func templated(list []repos.Playbook, playbook string) bool {
	for _, p := range list {
		if p.Path != playbook {
			continue
		}
		for _, play := range p.Plays {
			if strings.Contains(play.Hosts, "{{") || strings.Contains(play.Name, "{{") ||
				strings.Contains(play.Hosts, "{%") || strings.Contains(play.Name, "{%") {
				return true
			}
		}
	}
	return false
}
