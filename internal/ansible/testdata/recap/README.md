# Recorded ansible-playbook output

What `ansible-playbook` printed, standard error merged into standard output,
with the environment mangest gives it (`ANSIBLE_STDOUT_CALLBACK=ansible.builtin.default`,
`ANSIBLE_NOCOLOR=1`), Ansible core 2.21.4, on 2026-12-06. Every run was real,
against two `local` hosts on this machine: `web-1`, in the group `web`, and
`db-primary-eu-west-1-replica-02`, whose name is longer than the 26
characters the summary pads names to. The folder the playbooks ran in is
written as `/home/me/ops`.

| File | Exit | Playbook |
|---|---|---|
| `fetch-two-servers.txt` | 0 | `examples/sample-repo/playbooks/fetch-file.yml` |
| `task-failed.txt` | 2 | A `fail` task on `web-1` only, then a `ping` |
| `unknown-module.txt` | 4 | A task naming a module that does not exist. No summary is printed |
| `no-hosts-matched.txt` | 0 | A play for `hosts: db`, a group no host is in. The summary is empty |
