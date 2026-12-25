# mangest API, runner isolation: the setting, health, the refusal

This file adds to `docs/api.md` through `docs/api-slice-8.md` and
`docs/api-workspace.md`. Everything there still holds.

## The setting

`--runner-isolation off|auto|required` on the server command, or the
environment variable `MANGEST_RUNNER_ISOLATION`. The flag wins when it is
given on the command line; else the variable, when set and not empty; else
`auto`. The values are matched exactly, in lower case. Any other value, from
either source, stops mangest with exit status 2 and one sentence on stderr
naming the source and the three values, before a socket is opened or the
data folder is touched. The subcommands (`set-password`, `backup`, ...)
ignore the setting.

| Mode | Backend works | Backend missing or failing its probe |
|---|---|---|
| `off` | not used | today's behaviour, with the warning |
| `auto` | used | today's behaviour, with the warning |
| `required` | used | the run is refused before it is handed to Ansible |

The warning is one startup log line at warning level: "Runs are not
isolated, so tasks run with mangest's own access to this machine." with the
mode, backend, available and reason. In `required` with no working backend
the line, also a warning, says every run will be refused. Otherwise the line
is at info level.

## Health

`GET /api/health` gains one field, with the same access as the rest of the
reply:

```json
"runner_isolation": {
  "mode": "auto",
  "backend": "systemd",
  "available": false,
  "isolated": false,
  "reason": "the systemd runner is not part of this version of mangest"
}
```

- `mode`: the setting.
- `backend`: `"systemd"`, `"macOS sandbox-exec"`, or `""` on other systems.
- `available`: the backend passed its probe.
- `isolated`: runs go inside the backend (the mode uses an available one).
- `reason`: fixed text, never a path or a user name.

The probe runs once, at startup. `status` does not change with it.

## The refused run

In `required` with no working backend, every start reaching the run service
(custom run, task run, schedule, approval launch, webhook) is recorded and
ended at once, before the service starts any Ansible process, reads the
repository or writes any credential file:

- `status`: `failed`
- `reason`: `ansible_error`, as for every run that could not be prepared.
  The message is what tells this refusal apart; it has no reason of its own
  yet, because the runs table lists the reasons it accepts.
- `message`: "mangest could not start this run in its sandbox, so nothing
  ran. Ask an admin to check the runner, then start the run again."

The start call answers `500 internal_error` with that message and
`details.run_id`, as for any run that could not be prepared. The probe's raw
reason goes to mangest's log with the run id, as the raw error of every
such run does. No handoff is recorded and the evidence has no execution
record.

## Evidence

New runs record execution evidence version 2. Existing version 1 evidence remains readable. Isolation fields include `sandbox`, `mode`, `os_user`, `uid`, `network`, `unit`, `invocation_id`, `template_sha256`, `properties`, `note` and `detail`. With no backend, evidence records `sandbox: "none"`, the configured mode, `os_user: "mangest"`, `network: "not_restricted"`, and a non-secret detail explaining why no backend ran. No systemd properties are invented or recorded until an actual backend applies them.

Secret values remain excluded; evidence names credentials only by ID, name, kind and value version.

## Repository reads and stored SSH keys

Inventory reads and target listing use separate units without SSH credentials.
`required` refuses a missing read backend. `auto` can read directly if no
backend was configured, but never retries a failed unit outside the sandbox.
`off` retains direct reads. If listing fails, the targets reply can return
`targeted: null` with a note (slice 3).

For a followed SSH server, select a stored SSH key in the same project on the
inventory source, clear the key path, sync and confirm the host key. The
server and source must agree on the credential. A connection test or facts
request first checks the inventory against the saved destination without a
key. Only then does a fresh unit receive one generated host, its verified
host key and the stored identity through systemd. This check has no checkout
or repository plugins, uses a fixed private Ansible configuration
(`/work/ro/ansible.cfg`), disables inherited SSH configuration (`-F /dev/null`),
and checks only the server's single verified host key (`/work/ro/known_hosts`).
It can test login and Python, collect facts, or check passwordless sudo when
requested. It cannot supply a sudo password.

Managed-server host-key probes, trust checks, and post-refusal rescans run in a
credential-free, checkout-free sandbox unit in `required` and configured `auto`
modes without falling back to direct `ssh-keyscan` on failure (`off` and
unconfigured `auto` keep direct scans; repository git host-key scans remain
separate). One shared connection-test deadline bounds repository export,
inventory preflight, SSH checks (`ping`, `sudo`), and any post-refusal host-key
rescan.

Isolated playbooks still run repository code with the selected credential.
Use only trusted playbooks. The inventory must be a static `.yml` or `.yaml`
file in the playbook repository. Use block mappings, literal values and
explicit SSH users. Secret variables in the file, templates, external variable
folders, vault passwords and key paths are not supported. The runner checks
the selected hosts against the pinned inventory before passing the original
file, selection limit and SSH settings to the playbook. Network restrictions
still apply, including the restriction on loopback.

Refused sandbox reads return `500 internal_error` with a sandbox
message. Git sync may already have completed. A refused refresh during
run preparation can precede run recording, in which case there is no run ID.
