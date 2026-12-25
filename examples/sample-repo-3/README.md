# Sample repository for slice 3

A "task pack": playbooks and the task files that describe them, with no
inventory of its own. Used by `scripts/demo-slice-3.sh` and by tests. The
servers come from the project that connects it: servers added by hand, or
a followed inventory file in another repository of the same project, such
as `examples/sample-repo-2/inventories/lab.ini`. Every playbook writes into
the run's artifacts folder on the machine mangest runs on, so nothing here
needs a network or a login.

- `.mangest/tasks/show-values.yml`: a task file for
  `playbooks/show-values.yml`, with a form of three fields.
- `playbooks/show-values.yml`: writes the values it was given into one
  file per server.
- `playbooks/show-greeting.yml`: writes the `greeting` variable each server
  gets, or `none`, into one file per server. The variable is set only by
  the `group_vars` beside an inventory file.
- `playbooks/web-only.yml`: targets the `web` group but not `canary`.
- `playbooks/by-variable.yml`: its `hosts` line is a variable, so mangest
  cannot tell which servers it targets.
