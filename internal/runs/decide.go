package runs

import (
	"fmt"
	"strings"

	"mangest/internal/ansible"
)

// chosen is a chosen server as the end of a run needs it.
type chosen struct {
	ID     int64
	Name   string
	Groups []string
}

// outcome is how a run ended: the run's status, reason and message, and
// each chosen server's result.
type outcome struct {
	Status string
	// Reason is "" for a run that succeeded.
	Reason  string
	Message string
	Results []Result
}

// decide applies the two tables in docs/api.md, section Run object, to
// what Ansible reported. hosts is the end-of-run summary, empty when
// Ansible printed none. exitCode is Ansible's exit status, or -1 when it
// did not exit on its own. playbookHosts are the host patterns the
// playbook asked for, for the message when no chosen server was targeted.
func decide(servers []chosen, hosts map[string]ansible.Counts, exitCode int, playbookHosts []string) outcome {
	out := outcome{Results: make([]Result, 0, len(servers))}
	var targeted, notTargeted, failed, unreachable []string
	for _, s := range servers {
		r := Result{ServerID: s.ID, ServerName: s.Name}
		c, inSummary := hosts[s.Name]
		switch {
		case !inSummary:
			r.Status = ResultNotTargeted
			notTargeted = append(notTargeted, s.Name)
		default:
			r.Status = resultStatus(c)
			switch r.Status {
			case ResultUnreachable:
				unreachable = append(unreachable, s.Name)
			case ResultFailed:
				failed = append(failed, s.Name)
			}
		}
		if inSummary {
			r.Counts = c
			targeted = append(targeted, s.Name)
		}
		out.Results = append(out.Results, r)
	}

	switch {
	case len(failed) > 0 || len(unreachable) > 0:
		out.Status, out.Reason = StatusFailed, ReasonServerFailed
		out.Message = serverFailedMessage(failed, unreachable)
	case exitCode == 0 && len(targeted) > 0:
		out.Status = StatusSucceeded
		out.Message = fmt.Sprintf("The playbook finished on %s.", joinAnd(targeted))
		if len(notTargeted) > 0 {
			out.Message += fmt.Sprintf(" It did not run on %s, which %s not in the hosts it is for.",
				joinAnd(notTargeted), plural(len(notTargeted), "is", "are"))
		}
	case exitCode == 0:
		out.Status, out.Reason = StatusFailed, ReasonNoServersTargeted
		out.Message = noServersMessage(servers, playbookHosts)
	case exitCode > 0:
		out.Status, out.Reason = StatusFailed, ReasonAnsibleError
		out.Message = "Ansible stopped with an error before the playbook could finish, for example because of a mistake in the playbook. The run's output shows what went wrong."
	default:
		out.Status, out.Reason = StatusFailed, ReasonAnsibleError
		out.Message = "Ansible was stopped before the playbook finished. The run's output shows how far it got."
	}
	return out
}

// resultStatus is the result of a server Ansible's summary names with c.
func resultStatus(c ansible.Counts) string {
	switch {
	case c.Unreachable > 0:
		return ResultUnreachable
	case c.Failed > 0:
		return ResultFailed
	case c.Changed > 0:
		return ResultChanged
	}
	return ResultOK
}

func serverFailedMessage(failed, unreachable []string) string {
	switch {
	case len(unreachable) == 0:
		return fmt.Sprintf("A task failed on %s. The run's output shows which task and why.", joinAnd(failed))
	case len(failed) == 0:
		return fmt.Sprintf("%s could not be reached. The run's output shows why.", joinAnd(unreachable))
	}
	return fmt.Sprintf("A task failed on %s, and %s could not be reached. The run's output shows why.",
		joinAnd(failed), joinAnd(unreachable))
}

// noServersMessage names the hosts values the playbook asked for and the
// groups each chosen server is in.
func noServersMessage(servers []chosen, playbookHosts []string) string {
	var where []string
	for _, s := range servers {
		switch len(s.Groups) {
		case 0:
			where = append(where, s.Name+" is in no group")
		case 1:
			where = append(where, s.Name+" is in the group "+s.Groups[0])
		default:
			where = append(where, s.Name+" is in the groups "+joinAnd(s.Groups))
		}
	}
	groups := strings.Join(where, ", ")

	var hosts []string
	seen := map[string]bool{}
	for _, h := range playbookHosts {
		if h = strings.TrimSpace(h); h != "" && !seen[h] {
			seen[h] = true
			hosts = append(hosts, h)
		}
	}
	switch len(hosts) {
	case 0:
		return fmt.Sprintf("Nothing ran: no chosen server is in the hosts the playbook is for (%s). Choose a server the playbook is for, or add one to the right group.", groups)
	case 1:
		return fmt.Sprintf("Nothing ran: the playbook is for %s, which no chosen server matches (%s). Choose a server in %s, or add one to that group.", hosts[0], groups, hosts[0])
	}
	return fmt.Sprintf("Nothing ran: the playbook is for %s, which no chosen server matches (%s). Choose a server in %s, or add one to one of those groups.",
		joinAnd(hosts), groups, joinOr(hosts))
}

func joinAnd(items []string) string { return join(items, "and") }
func joinOr(items []string) string  { return join(items, "or") }

// join writes a list the way a sentence does: "a", "a and b", "a, b and c".
func join(items []string, word string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	}
	return strings.Join(items[:len(items)-1], ", ") + " " + word + " " + items[len(items)-1]
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
