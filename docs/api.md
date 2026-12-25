# mangest API, first slice

This file is the contract for the first slice. It is frozen: the program
follows it, and a change to the program may not change it.

## Program

```
mangest [--listen 127.0.0.1:8080] [--data ./data]
mangest --version
```

- `--listen` takes `host:port`. The host must be a loopback address
  (`127.0.0.1`, `::1` or `localhost`). Anything else makes the program print
  an error and exit with status 2 before it opens a socket. A missing host
  (`:8080`) is refused the same way.
- `--data` is created if it does not exist.
- `git`, `ansible` and `ansible-playbook` are found on `PATH`. The program
  starts without them, and `GET /api/health` reports what is missing.
- `SIGINT` or `SIGTERM` stops the HTTP server, stops running Ansible
  processes, and exits with status 0.

## Conventions

- Base path `/api`. Requests and responses are JSON (`application/json`),
  except live output and artifact downloads.
- Ids are positive integers.
- Times are RFC 3339 in UTC, for example `2026-12-06T02:15:04Z`. A time that
  has not happened yet is `null`.
- Unknown fields in a request body are refused with `validation_error`.
- An empty list is `[]`, never `null`.

### Errors

Every error has this body and a matching HTTP status:

```json
{"error": {"code": "server_busy", "message": "web-1 is in run 12. Wait for it to finish or cancel it.", "details": {}}}
```

`message` is one or two plain sentences a non-specialist can act on.
`details` is an object and may be empty.

| Status | Code | When |
|---|---|---|
| 400 | `invalid_json` | The body is not valid JSON |
| 400 | `invalid_path` | An artifact path leaves the run's artifacts folder |
| 404 | `not_found` | No such route |
| 404 | `server_not_found`, `repository_not_found`, `run_not_found`, `artifact_not_found` | No such record |
| 405 | `method_not_allowed` | Wrong method for the route |
| 409 | `name_taken` | A server or repository with that name exists |
| 409 | `server_busy` | A chosen server is in a running run. `details.servers` lists `{id, name, run_id}` |
| 409 | `repository_busy` | The repository has a running run |
| 409 | `run_not_running` | Cancel on a run that already ended |
| 422 | `validation_error` | A field is missing or invalid. `details.field` names it |
| 422 | `playbook_not_found` | The path is not a playbook the scan found |
| 422 | `reserved_argument` | An argument name starts with `ansible_` or `mangest_`. `details.names` lists them |
| 502 | `clone_failed`, `sync_failed` | git could not reach or read the repository. `details.output` holds git's text |
| 503 | `tool_missing` | `git` or Ansible is not on `PATH`. `details.tool` names it |
| 500 | `internal_error` | Anything else. The message does not include internals |

## Health

`GET /api/health` → 200

```json
{"status": "ok", "version": "0.1.0", "git_version": "2.54.0", "ansible_version": "2.21.4"}
```

A tool that is not found has `null` for its version, and `status` is
`"degraded"`.

## Servers

### Server object

```json
{
  "id": 1,
  "name": "web-1",
  "connection": "ssh",
  "address": "192.0.2.10",
  "ssh_user": "deploy",
  "ssh_port": 22,
  "ssh_key_path": "/home/me/.ssh/id_ed25519",
  "groups": ["web"],
  "uses_sudo": true,
  "created_at": "2026-12-06T02:15:04Z",
  "test": {
    "status": "failed",
    "tested_at": "2026-12-06T02:15:09Z",
    "checks": [
      {"name": "login", "status": "passed", "message": "Logged in as deploy.", "detail": ""},
      {"name": "python", "status": "passed", "message": "Python is usable.", "detail": ""},
      {"name": "sudo", "status": "failed", "message": "sudo asked for a password. mangest only supports sudo without a password for now.", "detail": "sudo: a password is required"}
    ]
  }
}
```

Fields:

| Field | Rule |
|---|---|
| `name` | Required, unique. Matches `^[a-z0-9][a-z0-9-]{0,62}$` |
| `connection` | Required. `"ssh"` or `"local"` |
| `address` | Required for `ssh`: a host name or IP address. Must be `""` or absent for `local` |
| `ssh_user` | Required for `ssh` |
| `ssh_port` | Optional for `ssh`, default 22, 1 to 65535 |
| `ssh_key_path` | Required for `ssh`: an absolute path. The file's contents are never read into the database or returned |
| `groups` | Optional, default `[]`. Each matches `^[a-z_][a-z0-9_]*$` and is not `all` or `ungrouped` |
| `uses_sudo` | Optional, default `false` |

For `local`, the `ssh_*` fields must be absent, and are returned as `""`
and `0`.

`test.checks` always holds `login` and `python`, in that order, and `sudo`
third only when `uses_sudo` is true. A check's `status` is `passed`, `failed`
or `skipped`. A check is `skipped` when an earlier one failed. `test.status`
is `passed` when no check failed. `message` is plain language. `detail` is
Ansible's own text, and may be empty.

For a `local` server, `login` passes with the message that no login is
needed.

When the SSH host key differs from the one recorded, `login` fails and its
message says the server's key changed since mangest first connected.

### Calls

| Call | Result |
|---|---|
| `POST /api/servers` | 201 and the server object. The connection test runs before the response, with a limit of 30 seconds. A failed test still creates the server |
| `GET /api/servers` | 200 `{"servers": [...]}`, ordered by `id` |
| `GET /api/servers/{id}` | 200 and the server object |
| `POST /api/servers/{id}/test` | 200 and the server object with a fresh `test`. No body |
| `DELETE /api/servers/{id}` | 204. `server_busy` if it is in a running run. Past runs keep their results |

## Repositories

### Repository object

```json
{
  "id": 1,
  "name": "ops-playbooks",
  "url": "git@example.com:team/ops-playbooks.git",
  "branch": "main",
  "commit": "9f2c1e7a4b0d3c5e6f708192a3b4c5d6e7f80910",
  "writable": false,
  "synced_at": "2026-12-06T02:16:00Z",
  "created_at": "2026-12-06T02:16:00Z"
}
```

| Field | Rule |
|---|---|
| `name` | Required, unique. Matches `^[a-z0-9][a-z0-9-]{0,62}$` |
| `url` | Required. A git URL or an absolute path to a local repository |
| `branch` | Optional. Default: the branch the remote's `HEAD` points at |
| `writable` | Always `false` in this slice. Sending it in a request is a `validation_error` |

`commit` is the full hash of the checkout's `HEAD`.

### Calls

| Call | Result |
|---|---|
| `POST /api/repositories` | 201 and the repository object. Clones before the response. `clone_failed` leaves nothing behind |
| `GET /api/repositories` | 200 `{"repositories": [...]}`, ordered by `id` |
| `GET /api/repositories/{id}` | 200 and the repository object |
| `POST /api/repositories/{id}/sync` | 200 and the repository object. Fetches and moves the checkout to the remote branch's commit. No body |
| `GET /api/repositories/{id}/scan` | 200 and the scan object, for the checkout as it is now. Does not sync |
| `DELETE /api/repositories/{id}` | 204. Removes the checkout. `repository_busy` if it has a running run |

mangest never commits to, pushes to, or edits files in a checkout. A sync
never merges: if the checkout cannot move to the remote commit cleanly, the
checkout is reset to the remote commit, because mangest holds no changes of
its own.

### Scan object

```json
{
  "commit": "9f2c1e7a4b0d3c5e6f708192a3b4c5d6e7f80910",
  "playbooks": [
    {"path": "playbooks/patch.yml", "plays": [{"name": "Patch servers", "hosts": "all"}]}
  ],
  "inventories": ["inventory/hosts.ini"],
  "roles": [{"name": "common", "path": "roles/common"}],
  "group_vars": ["group_vars/all.yml"],
  "host_vars": [],
  "config": "ansible.cfg",
  "requirements": [{"path": "requirements.yml", "kind": "collections"}],
  "findings": [
    {"kind": "vault_encrypted", "path": "group_vars/prod/vault.yml", "message": "This file is encrypted with Ansible Vault. mangest cannot supply the vault password yet, so playbooks that read it will fail."}
  ],
  "unreadable": [{"path": "playbooks/broken.yml", "reason": "not valid YAML: line 3: ..."}]
}
```

- Paths are relative to the repository root and use `/`.
- Lists are sorted by path. The `.git` folder is never scanned.
- A playbook is a YAML file (`.yml` or `.yaml`) whose top level is a list in
  which every item is a mapping with a `hosts` key or an `import_playbook`
  key. Files under a `roles/` folder, `group_vars/` or `host_vars/` are not
  playbooks. For an `import_playbook` item, `hosts` is `""` and `name` is the
  imported path.
- `hosts` is the play's value as text. A list is joined with `,`.
- `inventories`: files named `hosts`, `hosts.ini`, `hosts.yml`, `hosts.yaml`,
  `inventory`, `inventory.ini`, `inventory.yml` or `inventory.yaml`, and
  every file directly inside a folder named `inventory` or `inventories`.
- `roles`: each folder directly inside a `roles` folder that has a `tasks`,
  `meta` or `defaults` folder.
- `config`: `ansible.cfg` at the repository root, or `null`.
- `requirements`: `requirements.yml` or `requirements.yaml`, at the root, in
  `roles/` or in `collections/`. `kind` is `collections`, `roles` or `mixed`.
- `findings[].kind` is one of:

| Kind | Raised for |
|---|---|
| `vault_encrypted` | A file whose first line starts with `$ANSIBLE_VAULT;`, or a YAML value tagged `!vault` |
| `vars_prompt` | A play with a `vars_prompt` key |
| `ssh_key_file` | An inventory or variables file that sets `ansible_ssh_private_key_file` or `ansible_private_key_file` |
| `control_machine_task` | A task with `delegate_to` set to `localhost` or `127.0.0.1`, a `local_action`, or a play with `connection: local` |

- Findings are advice. They never stop a run.
- A file that cannot be read or parsed goes in `unreadable` and the scan
  carries on. The scan itself only fails if the checkout is missing.

## Runs

### Start a run

`POST /api/runs`

```json
{
  "repository_id": 1,
  "playbook": "playbooks/fetch-file.yml",
  "server_ids": [1, 2],
  "arguments": {"source_path": "/var/log/app/report.txt"},
  "dry_run": false,
  "tags": [],
  "skip_tags": [],
  "timeout_seconds": 1800,
  "use_last_commit": false
}
```

| Field | Rule |
|---|---|
| `repository_id` | Required |
| `playbook` | Required. A `path` from the repository's scan |
| `server_ids` | Required, at least one, no repeats |
| `arguments` | Optional object, default `{}`. Values may be any JSON, apart from the three exceptions below. No name may start with `ansible_` or `mangest_` |
| `dry_run` | Optional, default `false` |
| `tags`, `skip_tags` | Optional lists of text, default `[]`. Each entry matches `^[A-Za-z0-9_.-]+$` |
| `timeout_seconds` | Optional, default 1800, 1 to 86400 |
| `use_last_commit` | Optional, default `false`. When `true`, a failed sync does not refuse the run |

Ansible cannot pass three kinds of argument value through unchanged, so a
run that has one is refused with `validation_error` (`details.field` is
`arguments`) before anything is recorded:

- an object, at any depth, with a key named `__ansible_unsafe`,
  `__ansible_vault` or `__ansible_type`
- nesting deeper than 100 levels
- an integer with more than 4300 digits

Before it answers, the call does these in order, and the first failure is the
error returned:

1. Validate the body.
2. Sync the repository. On failure: `sync_failed`, unless `use_last_commit`
   is `true`.
3. Check `playbook` against a scan of the synced checkout.
4. Check that no chosen server is in a running run.
5. Record the run and start Ansible.

→ 202 and the run object, with `status` `"running"`.

Arguments are stored and shown in run history as sent. This slice has no
secret argument type, so secrets must not be passed as arguments.

### Run object

```json
{
  "id": 12,
  "repository_id": 1,
  "playbook": "playbooks/fetch-file.yml",
  "server_ids": [1, 2],
  "arguments": {"source_path": "/var/log/app/report.txt"},
  "dry_run": false,
  "tags": [],
  "skip_tags": [],
  "timeout_seconds": 1800,
  "status": "failed",
  "reason": "server_failed",
  "message": "web-2 could not be reached.",
  "notes": [],
  "commit": "9f2c1e7a4b0d3c5e6f708192a3b4c5d6e7f80910",
  "used_last_commit": false,
  "ansible_version": "2.21.4",
  "started_by": "admin",
  "started_at": "2026-12-06T02:20:00Z",
  "finished_at": "2026-12-06T02:20:07Z",
  "exit_code": 4,
  "results": [
    {"server_id": 1, "server_name": "web-1", "status": "changed",
     "counts": {"ok": 2, "changed": 2, "unreachable": 0, "failed": 0, "skipped": 0, "rescued": 0, "ignored": 0}},
    {"server_id": 2, "server_name": "web-2", "status": "unreachable",
     "counts": {"ok": 0, "changed": 0, "unreachable": 1, "failed": 0, "skipped": 0, "rescued": 0, "ignored": 0}}
  ]
}
```

`status` is one of `running`, `succeeded`, `failed`, `cancelled`,
`timed_out`.

While a run is `running`: `reason`, `finished_at` and `exit_code` are `null`,
`message` is `""`, and `results` is `[]`.

`results` has one entry per chosen server, in the order of `server_ids`. A
result's `status` comes from its counts in Ansible's end-of-run summary:

| Result status | When |
|---|---|
| `unreachable` | `unreachable` is above 0 |
| `failed` | Otherwise, `failed` is above 0 |
| `changed` | Otherwise, `changed` is above 0 |
| `ok` | Otherwise, the server is in the summary |
| `not_targeted` | The server is not in the summary. All counts are 0 |

How a run ends:

| Run status | `reason` | When |
|---|---|---|
| `succeeded` | `null` | Ansible exited with 0 and at least one chosen server is in the summary |
| `failed` | `server_failed` | A server's result is `failed` or `unreachable` |
| `failed` | `no_servers_targeted` | Ansible exited with 0 and no chosen server is in the summary. `message` names the `hosts` values the playbook asked for and the groups the chosen servers are in |
| `failed` | `ansible_error` | Ansible exited with another status and no server failed, for example a syntax error |
| `failed` | `restarted` | mangest stopped while the run was running. `message` is `"mangest restarted"` |
| `cancelled` | `cancelled` | Someone cancelled it |
| `timed_out` | `timed_out` | It ran longer than `timeout_seconds` |

`notes` holds plain sentences about the run. A dry run always carries this
note: `"Dry run: nothing was changed. Tasks that run commands are skipped in
a dry run, so this is a guide, not a guarantee."`

`exit_code` is Ansible's exit status, or `null` if the process was stopped
by a signal or never started.

### Calls

| Call | Result |
|---|---|
| `POST /api/runs` | See above |
| `GET /api/runs` | 200 `{"runs": [...]}`, newest first. Optional query: `repository_id`, `server_id`, `status`, `limit` (default 50, at most 500) |
| `GET /api/runs/{id}` | 200 and the run object |
| `POST /api/runs/{id}/cancel` | 202 and the run object. No body. The run reaches `cancelled` within 15 seconds. `run_not_running` if it already ended |
| `GET /api/runs/{id}/output` | Live output, below |
| `GET /api/runs/{id}/artifacts` | 200 `{"artifacts": [...]}`, sorted by path |
| `GET /api/runs/{id}/artifacts/{path}` | 200 and the file's bytes |

### How Ansible is started

- Working directory: the run's own copy of the repository at `commit`.
- Inventory: generated from the chosen servers only. Each server is a host
  under its `name`, placed in each of its `groups`.
- Arguments: passed as one JSON file of extra vars, never on the command
  line. mangest adds `mangest_artifacts_dir`, the absolute path of the run's
  artifacts folder, and `mangest_run_id`.
- `--check --diff` for a dry run. `--tags` and `--skip-tags` when given.
- No terminal and empty standard input.
- Output is plain text with no colour codes. Standard error is merged into
  the same stream.

### Live output

`GET /api/runs/{id}/output` → 200, `text/event-stream`.

```
id: 1
event: line
data: {"n": 1, "text": "PLAY [Fetch a file] ****"}

id: 2
event: line
data: {"n": 2, "text": ""}

event: end
data: {"status": "succeeded"}
```

- One `line` event per output line, numbered from 1, without the line ending.
- A client that connects at any time gets every line from the first one,
  then new lines as they arrive.
- After the last line the server sends one `end` event with the run's final
  `status` and closes the connection. For a run that already ended, the
  whole output is sent, then `end`.
- `GET /api/runs/{id}/output?format=text` → 200, `text/plain`: the output so
  far in one response, without waiting for the run to end.

### Artifacts

Artifact object:

```json
{"path": "report.txt", "size": 1482, "modified_at": "2026-12-06T02:20:06Z"}
```

- `path` is relative to the run's artifacts folder and uses `/`. Files in
  subfolders are listed with their full relative path.
- The download answers with `Content-Type: application/octet-stream` and
  `Content-Disposition: attachment` naming the file.
- A path that would leave the artifacts folder, including through `..`, an
  absolute path or a symbolic link, is refused with `invalid_path`. A path
  that stays inside but names no file is `artifact_not_found`.
- Artifacts are available while the run is running and after it ends.
