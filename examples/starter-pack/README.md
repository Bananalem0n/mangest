# Starter pack

**Not yet run on a Linux server.** The pack was written and checked on a
Mac. Every playbook passes `ansible-playbook --syntax-check`, and mangest
reads every task file without an error (`scripts/demo-starter-pack.sh`).
None of the steps that do the work has run on Debian, Ubuntu or a
RHEL-family system. Task by task:

| Task | What was proven here | Not proven |
|---|---|---|
| Install security updates | Syntax; read by mangest | Everything on a server: the apt and dnf steps, finding security updates, `unattended-upgrade` |
| Restart if an update needs it | Syntax; read by mangest | The restart flag on Debian and Ubuntu, `dnf needs-restarting`, the restart itself |
| Keep the clock in sync | Syntax; read by mangest | Installing chrony, its service name, `chronyc tracking` |
| Automatic security updates switched on | Syntax; read by mangest | unattended-upgrades and dnf-automatic, their files and timers |
| Monitoring agent installed and running | Syntax; read by mangest; the listen address check (tested with sample values) | The packages, the EPEL package's program path and service name, the start settings |
| Disk space report | Syntax; read by mangest; started on this Mac, where it stops at the system check; the disk rules (tested with sample Linux disks) | Reading real disks on Linux |
| SSH: no password sign-in, no root sign-in | Syntax; read by mangest | Every step: the checks, writing `sshd_config`, the reload, `sshd -T` |
| Who can sign in | Syntax; read by mangest; started on this Mac, where it stops at the system check; the report's wording (tested with sample accounts) | Reading real accounts, keys and SSH settings on Linux |

Run each one as a dry run on one test server before you trust it.

## What it is

Eight tasks for routine server work, ready to connect to mangest. Each is
a playbook in `playbooks/` and a task file in `.mangest/tasks/` that gives
it a plain name, a summary, guidance and a form. They are written to be
marked as standards: a dry run that would change nothing means the server
meets it.

| Task | Changes servers | Form |
|---|---|---|
| Install security updates | yes | Which updates: security (default) or all |
| Restart if an update needs it | yes, one server at a time | none |
| Keep the clock in sync | yes | none |
| Automatic security updates switched on | yes | none |
| Monitoring agent installed and running | yes | Listen address, default `127.0.0.1:9100` |
| Disk space report | no | Fail at percent used, default 85 |
| SSH: no password sign-in, no root sign-in | yes | none |
| Who can sign in | no | none |

## What the servers need

- Debian, Ubuntu, or a RHEL-family system 8 or later (Red Hat, Rocky,
  Alma). Each playbook reads the system from the server and stops at its
  first step on anything else, before it changes anything.
- A user mangest signs in as that may use sudo. Give the server a sudo
  password credential if sudo asks for one.
- For the monitoring agent on RHEL-family systems: EPEL switched on.
- Software comes only from the package sources the server already uses.
  No playbook downloads anything from elsewhere.

## Start with it

1. Copy this folder into a git repository of your own, so that
   `playbooks/` and `.mangest/` are at its top.
2. In mangest, connect that repository (Repositories, Connect).
3. In the repository's panel, tick **Task files: Read .mangest/tasks/**.
   The eight tasks appear on the Tasks page. The plain tasks mangest made
   on its own for these playbooks are archived at that moment, since a
   task file now describes each.
4. Run each task as a dry run on one server and read what it says.
5. For the ones you want every server to meet, pin the servers on the
   task's Edit page and switch on **This is a standard**. The Standards
   page then shows which servers meet it.

## Dry runs

Every step that changes a server uses an Ansible module that supports dry
runs, or is skipped in one. A few steps that only read run in a dry run
too, so it can say what a real run would do: `apt-get --simulate`,
`dnf needs-restarting`, `chronyc tracking` and `sshd -T`. mangest lists
them in the run's notes as steps that ran for real.

A dry run of "Install security updates" on Debian and Ubuntu uses the
package lists the server already has; the system refreshes them every day.

## Changing the pack

- Keep each playbook's first play name different from its task file's
  name. mangest makes a plain task for each playbook on its own, named
  after the first play; if that name gives the same slug as the task file,
  the task file is skipped.
- Use `ansible.builtin` modules only, so the pack needs no collection.
- A step that runs a command needs `changed_when` and an answer for dry
  runs (`check_mode: false` for a step that only reads).
