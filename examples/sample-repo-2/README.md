# Sample repository for slice 2

A small Ansible repository with an inventory file, used by
`scripts/demo-slice-2.sh` and by tests. Every host connects to the machine
the playbook runs from (`ansible_connection=local`), so nothing here needs a
network or a login.

- `inventories/lab.ini`: three hosts in two groups, and a parent group.
- `inventories/group_vars/web.yml`: a variable only the `web` group has. It
  reaches a playbook only when Ansible is given this inventory file itself.
- `playbooks/show-greeting.yml`: writes one file per server into the run's
  artifacts folder, holding that variable's value.
- `playbooks/not-so-dry.yml`: has a task that switches dry-run mode off, to
  show what a dry run reports then.
- `playbooks/ping.yml`: checks that each server answers.
