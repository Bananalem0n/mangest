# Home servers: maintenance and CIS Level 1

**Not yet run on a Linux server.** The pack was written and checked on a
Mac. Every playbook passes `ansible-playbook --syntax-check` with the
inventory below, and mangest reads every task file without an error
(`scripts/demo-home-servers.sh`). The steps that decide, from what a
server answers, what is met and what would change were run on sample
answers (`scripts/test-home-servers.sh`). None of the steps that read or
change a server has run on Ubuntu or AlmaLinux. Task by task:

| Task | What was proven here | Not proven |
|---|---|---|
| CIS check: disks and start-up | Syntax; read by mangest; started on this Mac, where it stops at the system check; the judging (sample Ubuntu and Alma answers) | Every read on a server: `modprobe --showconfig`, the module files, `aa-status`, `sestatus`, `update-crypto-policies`, `systemd-analyze cat-config`, the banner and bootloader files |
| CIS check: services | Syntax; read by mangest; stops at the system check on this Mac; the judging and the `ss` parsing (sample answers) | `systemctl show` for many units at once, `ss -Htulnp`, chrony's process user, the package names on Alma 10 |
| CIS check: network settings | Syntax; read by mangest; stops at the system check on this Mac; the judging (samples) | `sysctl -e`, the wireless and Bluetooth reads |
| CIS check: firewall | Syntax; read by mangest; stops at the system check on this Mac; the judging (ufw off, ufw on, firewalld samples) | `ufw status verbose`, `firewall-cmd --list-all`, `nft list ruleset`, and whether firewalld's own rules drop 127.0.0.0/8 |
| CIS check: sign-in | Syntax; read by mangest; stops at the system check on this Mac; the judging (samples) | `sshd -T` (which fails on Ubuntu 24.04 until SSH has started once), the sudo, PAM and shell file reads, the `awk` over `/etc/shadow` |
| CIS check: logs and file checks | Syntax; read by mangest; stops at the system check on this Mac; the judging (samples) | journald's commented defaults as `systemd-analyze` prints them, the `find` over `/var/log`, the AIDE timer and cron reads |
| CIS check: system files and accounts | Syntax; read by mangest; stops at the system check on this Mac; the judging (samples) | The disk scan (`find -xdev` with its skips) and how long it takes on a real disk |
| Updates waiting | Syntax; read by mangest; stops at the system check on this Mac; the counting (samples) | `apt-get --simulate dist-upgrade`, `dnf check-update`, `dnf updateinfo`, `dnf needs-restarting` |
| Services that failed | Syntax; read by mangest; stops at the system check on this Mac; the parsing (samples) | `systemctl list-units --state=failed` on a server |
| Old kernels and unneeded packages | Syntax; read by mangest; stops at the system check on this Mac; the judging, the running kernel kept (samples) | `apt-get --simulate autoremove`, `dpkg-query`, `dnf repoquery --unneeded` and `--latest-limit` |
| CIS fix: kernel network settings | Syntax; read by mangest; what a dry run would change (samples); the settings file's text (rendered here) | Writing the file, `sysctl -e -p`, the check afterwards |
| CIS fix: process hardening | Syntax; read by mangest; what a dry run would change, a stricter ptrace kept (samples) | Every step on a server, including stopping apport |
| CIS fix: unused kernel modules off | Syntax; read by mangest; which loaded modules a dry run lists (samples); the settings file's text (rendered here) | Writing the file, `modprobe -r` |
| CIS fix: rights on system files | Syntax; read by mangest; what a dry run lists (samples); that each "take away" mode gives the rights wanted and never adds one (nine cases on files in a temporary folder here) | Every step on a server |
| CIS fix: SSH server settings | Syntax; read by mangest; what a dry run would change, stricter values kept, the check after a run (samples) | Every step after the guards: `sshd -t`, the reload, `sshd -T` on a server |
| CIS fix: sudo settings | Syntax; read by mangest; the re-ask time, a stricter one kept (samples) | `visudo -cf`, the file, sudo afterwards |
| CIS fix: password and account rules | Syntax; read by mangest; every value it writes, stricter ones kept, the accounts it lists (samples) | Every write on a server |
| CIS fix: sign-in warnings | Syntax; read by mangest; the text check (backslash, two lines, system name) | Writing the three files |
| CIS fix: journald and log file rights | Syntax; read by mangest; which log files a dry run lists, and the rights each loses (samples) | The drop-in, journald's restart, `rsyslogd -N1`, the rights on a server |
| CIS fix: AIDE installed with its first database | Syntax; read by mangest | Everything on a server: the packages, `aideinit`, `aide --init`, the skip lists, the daily timer and cron line, how long the first build takes |
| Remove old kernels and unneeded packages | Syntax; read by mangest; what a dry run lists, the running kernel kept (samples) | apt's and dnf's removal on a server |
| Keep the journal under a size | Syntax; read by mangest; the size reading, over and under the limit (samples) | The drop-in, journald's restart, `journalctl --vacuum-size` |

Ansible 2.21 ran everything here. Ubuntu 24.04 ships Ansible 2.16; the
nightly workflow runs `scripts/test-home-servers.sh` with it.

Run each one as a dry run on one server before you trust it. Run the
checks first: they change nothing.

## What it is

Twenty-two tasks for two example servers: ten that change nothing
and report, and twelve that change servers. Each is a playbook in
`playbooks/` and a task file in `.mangest/tasks/`, as in
`examples/starter-pack/`. The CIS tasks follow the CIS Level 1 Server
benchmarks for Ubuntu Linux 24.04 LTS and AlmaLinux OS 10.
They do not cover every control of either benchmark.

This pack is not affiliated with, endorsed by or certified by the Center
for Internet Security (CIS). A server that passes its checks is not thereby
compliant with a CIS benchmark.

Your repository is **this folder plus the starter pack's
`playbooks/` and `.mangest/tasks/`**: copy both packs' files into one
repository, so that `inventory/`, `playbooks/` and `.mangest/` are at its
top. No file name is in both packs, so nothing is overwritten. That
repository holds thirty tasks.

| Task | Changes servers | Form |
|---|---|---|
| CIS check: disks and start-up | no | none |
| CIS check: services | no | none |
| CIS check: network settings | no | none |
| CIS check: firewall | no | none |
| CIS check: sign-in | no | none |
| CIS check: logs and file checks | no | none |
| CIS check: system files and accounts | no | none |
| Updates waiting | no | Fail on: security (default) or all |
| Services that failed | no | none |
| Old kernels and unneeded packages | no | Kernels to keep, default 2 (RHEL family) |
| CIS fix: kernel network settings | yes | Forwarding: leave (default) or off |
| CIS fix: process hardening | yes | Crash reporter (Ubuntu): off (default) or leave |
| CIS fix: unused kernel modules off | yes | Switch off USB drives, default yes |
| CIS fix: rights on system files | yes | none |
| CIS fix: SSH server settings | yes | none |
| CIS fix: sudo settings | yes | none |
| CIS fix: password and account rules | yes | Default umask: 027 (default) or leave |
| CIS fix: sign-in warnings | yes | Warning text |
| CIS fix: journald and log file rights | yes | none |
| CIS fix: AIDE installed with its first database | yes | Check every day, default yes |
| Remove old kernels and unneeded packages | yes | Kernels to keep, default 2 (RHEL family) |
| Keep the journal under a size | yes | Largest size in MB, default 500 |

Every check fails when something is not met, so it can be marked as a
standard. Each ends with one list: what is met, what is not (with an id
in brackets), and what was not checked. Every fix can be marked as a
standard too: a dry run that would change nothing means the server meets
it.

On Ubuntu 24.04, "CIS check: sign-in" also leaves a findings file that
mangest reads. It lists each setting with what was seen and what is
wanted. Accepting a finding is then done in mangest with an owner and an
end date, not in the inventory.

## The servers

`inventory/servers.yml` holds the two servers, with no user names and no
keys: mangest's server settings say how it signs in.

| | web-1 | desk-1 |
|---|---|---|
| Group | `ubuntu` | `alma` |
| System | Ubuntu 24.04 | AlmaLinux 10 |
| Address | `192.0.2.10` | `192.0.2.20` |
| Accepted on purpose | a web server (nginx) | forwarding (a container runtime), avahi and cups (the desktop) |

## Accepted differences

A server may differ from the benchmark on purpose. Add the finding's id
(the word in brackets in the check's list) under `cis_accepted` for that
server in the inventory, with the reason:

```yaml
web-1:
  cis_accepted:
    server-web: This server is a web server.
```

The check then lists it as "met, accepted difference on this server" and
does not fail on it. The inventory reaches the playbooks when the
servers come from it (mangest follows the inventory file); for a server
added by hand, nothing is accepted.

Reverse-path filtering at 2 (loose) is always an accepted difference,
for every server: see below.

## What no task breaks

- **A VPN the servers are reached through.** VPN tunnels need loose
  reverse-path filtering (`rp_filter=2`). No task sets `rp_filter`; the
  network check reports 2 as an accepted difference. No task switches a
  firewall on.
- **The container runtime on desk-1** needs `net.ipv4.ip_forward=1`. "CIS fix:
  kernel network settings" leaves forwarding as it is unless you choose
  off.
- **The way mangest signs in.** "CIS fix: SSH server settings" keeps
  every guard of the starter pack's SSH task: it refuses when mangest
  signs in as root, with a password, or without a key in its own
  `authorized_keys`. Where mangest signs in through another SSH service,
  such as a VPN's own, and sshd has no keys, it therefore refuses. SSH checks
  the settings (`sshd -t`) before they are saved.
- **sudo without a password.** The benchmark wants a password. "CIS
  check: sign-in" reports it; no task changes it. "CIS fix: sudo
  settings" never changes who may use sudo, and `visudo -cf` checks its
  file before it is put in place.
- **Existing accounts.** No task changes the age or the password of an
  account that exists: new dates could expire the account mangest uses.
  They are listed instead.
- **The PAM stack.** No task edits it. "CIS fix: password and account
  rules" writes settings files only.

## Report only, on purpose

- **Firewall on.** A firewall that refuses by default, on a server
  reached only remotely, can lock everyone out in one step. That needs a
  later task with a rule set tested on one server, which keeps SSH, and
  any VPN the server is reached through, open.
- **Removing server and client software.** The desktop on
  desk-1 uses some of it (avahi, cups), and web-1 serves its site with
  nginx. The services check lists the rest.
- **Mount options.** Remounting `/tmp` or `/dev/shm` with new options can
  break programs that run, and a separate `/tmp` means changing the disk
  layout.
- **The PAM stack, auditd, a bootloader password.** A mistake in the PAM
  stack locks everyone out; auditd's rules are Level 2 for the most part;
  a bootloader password makes every unattended restart of a remote
  server wait for someone at its console.

## Start with it

1. Make your repository as above, with your own servers in the inventory, and connect it in mangest
   (Repositories, Connect). Follow `inventory/servers.yml` for the
   servers, so that `cis_accepted` reaches the runs.
2. Tick **Task files: Read .mangest/tasks/**. Thirty tasks appear.
3. Run the seven CIS checks on both servers and read the lists.
4. Run each fix as a dry run on one server, read what it would change,
   then run it for real there before the other server. A suggested
   order, from the least to the most likely to surprise: sign-in
   warnings, journal size, kernel network settings, process hardening,
   unused modules, rights on system files, journald and log rights,
   sudo settings, password and account rules, SSH settings, AIDE,
   removing old packages.
5. Pin the servers and switch on **This is a standard** for the ones you
   want every server to meet.

## Dry runs

Every step that changes a server uses an Ansible module that supports
dry runs, or is skipped in one. Steps that only read run in a dry run
too, so it can say what a real run would change: `sysctl`, `sshd -T`,
`systemctl show`, `apt-get --simulate`, `dnf repoquery`, `journalctl
--disk-usage` and others. mangest lists them in the run's notes as steps
that ran for real. A fix's dry run says, in plain words, what a real run
would change.

## Changing the pack

- The rules of the starter pack apply: a playbook's first play name
  differs from its task file's name, `ansible.builtin` modules only, and
  every command step has `changed_when` and an answer for dry runs.
- The steps that decide from what a server answered are tagged `judge`
  and read only registered values, never the server. Each has sample
  answers in `scripts/testdata/home-servers/`; run
  `scripts/test-home-servers.sh` after a change.
- In Jinja strings, write no backslash escape whose meaning would change
  if Python read it (`\n`, `\1`, `\t`, `\'`): Ansible 2.21 reads them
  differently inside `{{ }}` and `{% %}`. Use a variable holding the
  character, `splitlines()`, double quotes around an apostrophe, and
  named groups (`(?P<n>...)` with `\g<n>`). Regex escapes Python leaves
  alone (`\s`, `\d`, `\.`) are fine.
