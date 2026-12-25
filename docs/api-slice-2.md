# mangest API, slice 2

Frozen at the git tag `slice-2-frozen`. It may not be edited.

This file adds to `docs/api.md` (slice 1). Everything there still holds,
except where a section below says **Replaces**. The schema behind it is
`docs/data-model/data-model.sql`.

What slice 2 adds: projects and environments, servers that follow an
inventory file, six server status words, people and groups with roles per
project, a trail of changes, and the fixes for the slice-1 audit.

## Not in this slice

- Signing in. Every request acts as user 1, the owner the migration creates.
  The rules in "Who may call what" are built and tested, and sign-in later
  only changes how the acting person is found.
- Tasks, and handing a task to a group. The tables are designed
  (`task_groups`), and the calls come with tasks.
- The web page is not described here. It uses these calls and adds none.
- Writing to a repository, inventory scripts and plugins, an inventory file
  that lives in another repository than the playbook.

## Paths

Everything that belongs to a project is under
`/api/projects/{project_id}/`. The slice-1 paths `/api/servers`,
`/api/repositories` and `/api/runs`, and every path below them, still work
and mean project 1. They take and return the slice-2 objects.

A project the acting person has no role in answers `project_not_found`, the
same as one that does not exist. A server, repository, run, environment or
inventory source asked for under the wrong project answers its own
`…_not_found`.

## Errors

Added to the slice-1 table:

| Status | Code | When |
|---|---|---|
| 403 | `forbidden` | The acting person's role does not allow the call. `details.needs` is `operator`, `admin` or `owner` |
| 404 | `project_not_found`, `environment_not_found`, `inventory_source_not_found`, `user_not_found`, `group_not_found` | No such record |
| 409 | `name_taken` | Also for a project, environment, group, or a user's email |
| 409 | `environment_in_use` | Deleting an environment that a server or a followed file uses |
| 409 | `repository_in_use` | Deleting a repository that has a followed file |
| 409 | `inventory_followed` | Following a file that this project already follows |
| 409 | `server_from_inventory` | Changing or deleting a server that a followed file still lists |
| 409 | `last_owner` | Removing the owner mark from, or disabling, the only owner |
| 413 | `body_too_large` | The request body is over 1 MiB |
| 422 | `inventory_not_found` | The path is not an inventory file the scan found |
| 422 | `inventory_unreadable` | The file cannot be read as a static inventory. `details.output` holds Ansible's text |
| 422 | `server_not_in_inventory` | A chosen server is no longer in its file. `details.servers` lists `{id, name}` |
| 422 | `mixed_servers` | The chosen servers do not all come from one followed file, or all from being added by hand |
| 422 | `inventory_in_other_repository` | The chosen servers' file is in another repository than the playbook |
| 422 | `confirmation_needed` | The run would change a protected environment and `confirm_protected` is not `true`. `details.environments` lists their names |

## Who is asking

`GET /api/me` → 200

```json
{
  "user": {"id": 1, "email": "admin@localhost", "display_name": "admin", "is_owner": true, "disabled": false, "created_at": "2026-12-06T02:15:04Z"},
  "projects": [{"id": 1, "slug": "default", "name": "Default project", "role": "admin"}]
}
```

`projects` lists the projects the person has a role in, ordered by `id`.

## Who may call what

A person's role in a project is the highest of the role given to them by
name and the roles of the groups they are in. An owner is an admin in every
project. No role means the project is not found.

| Needs | Calls |
|---|---|
| Any role in the project | Every `GET` under the project |
| `operator` | Start and cancel a run, test a server, sync a repository, read a followed file again |
| `admin` | Every other call under the project |
| Owner | `POST /api/projects`, `admins_manage_groups` on a project, every call that changes a user, every call that changes a shared group |
| Owner, or admin of the group's project while that project has `admins_manage_groups` | Every call that changes a project's own group |
| Owner, or admin of any project | `GET /api/users`, `GET /api/groups`, `GET /api/groups/{id}` |

## Projects

```json
{"id": 2, "slug": "field", "name": "Field sites", "description": "", "admins_manage_groups": false, "role": "admin", "created_at": "2026-12-06T02:15:04Z"}
```

`admins_manage_groups` is the owner's delegation: when `true`, the project's
admins may make groups for this project and decide who is in them (see
Groups). It is `false` for a new project.

`role` is the acting person's role. `slug` matches
`^[a-z0-9][a-z0-9-]{0,62}$` and is unique. When it is not sent it is made
from `name`: lower case, each run of other characters becomes `-`, and `-` is
trimmed from both ends.

| Call | Result |
|---|---|
| `GET /api/projects` | 200 `{"projects": [...]}`: those the person has a role in, ordered by `id` |
| `POST /api/projects` | 201 and the project. Body `{"name", "slug", "description"}`; `name` is required, 1 to 80 characters. The new project has one environment, `default`, not protected |
| `GET /api/projects/{project_id}` | 200 and the project |
| `PATCH /api/projects/{project_id}` | 200 and the project. Body: any of `name`, `description`, `admins_manage_groups`. Only an owner may send `admins_manage_groups`; from anyone else it is `forbidden` with `needs` `owner` |

Project 1 holds everything from slice 1. Its slug is `default` and it has one
environment, `default`, which is not protected.

### Environments

```json
{"id": 4, "name": "Production", "protected": true, "position": 0}
```

An environment is a name and one switch. The project's admins choose the
names; mangest gives none of them a meaning. `protected` is the switch: a
run that changes servers in a protected environment must be confirmed (see
Runs).

`name` is 1 to 60 characters after spaces at both ends are removed, with no
control characters, and is unique in its project whatever the case.

| Call | Result |
|---|---|
| `GET /api/projects/{project_id}/environments` | 200 `{"environments": [...]}`, ordered by `position`, then `id` |
| `POST …/environments` | 201 and the environment. Body `{"name", "protected"}`; `protected` defaults to `false`. It is placed last |
| `PATCH …/environments/{id}` | 200 and the environment. Body: any of `name`, `protected`, `position` |
| `DELETE …/environments/{id}` | 204. `environment_in_use` if a server or followed file uses it |

## People and groups

No call takes or returns a password in this slice. An account exists so it
can be given roles.

### Users

```json
{"id": 2, "email": "sari@example.test", "display_name": "Sari Dewi", "is_owner": false, "disabled": false, "created_at": "2026-12-06T02:15:04Z"}
```

| Call | Result |
|---|---|
| `GET /api/users` | 200 `{"users": [...]}`, ordered by `id` |
| `POST /api/users` | 201 and the user. Body `{"email", "display_name", "is_owner"}`. `email` is required, has one `@`, at most 254 characters, and is stored in lower case. `display_name` is required, 1 to 80 characters. `is_owner` defaults to `false` |
| `PATCH /api/users/{id}` | 200 and the user. Body: any of `display_name`, `is_owner`, `disabled` |

A disabled user has no role anywhere.

### Groups

A group is a set of people. A project gives a group a role.

There are two kinds. A **shared** group (`project_id` `null`) is kept by an
owner and any project may use it. A project's **own** group (`project_id`
set) is kept by that project's admins while the project has
`admins_manage_groups`, and only that project can use it. When the owner
turns `admins_manage_groups` off, the project's own groups stay as they are,
with their roles, and only an owner can change them.

```json
{
  "id": 1,
  "project_id": null,
  "slug": "field-technicians",
  "name": "Field technicians",
  "description": "",
  "member_count": 1,
  "members": [{"id": 2, "email": "sari@example.test", "display_name": "Sari Dewi", "is_owner": false, "disabled": false, "created_at": "2026-12-06T02:15:04Z"}],
  "projects": [{"id": 1, "slug": "default", "name": "Default project", "role": "viewer"}],
  "created_at": "2026-12-06T02:15:04Z"
}
```

`members` and `projects` are in `GET /api/groups/{id}` and in the answers to
`POST` and `PATCH`, ordered by `id`. The list call leaves both out.
`projects` holds only projects the acting person has a role in. `slug` is
made from `name` the way a project's is.

| Call | Result |
|---|---|
| `GET /api/groups` | 200 `{"groups": [...]}`, ordered by `id`: the shared groups, and the own groups of the projects the person has a role in. Optional query: `project_id`, for that project's own groups only |
| `POST /api/groups` | 201 and the group. Body `{"name", "description", "project_id"}`; `name` is required, 1 to 80 characters. Without `project_id` the group is shared. `project_id` cannot be changed later |
| `GET /api/groups/{id}` | 200 and the group. `group_not_found` for an own group of a project the person has no role in |
| `PATCH /api/groups/{id}` | 200 and the group. Body: any of `name`, `description`. The slug does not change |
| `DELETE /api/groups/{id}` | 204. The group's roles in every project go with it |
| `PUT /api/groups/{id}/members/{user_id}` | 204. No body. Doing it twice is not an error |
| `DELETE /api/groups/{id}/members/{user_id}` | 204, also when the person was not in the group |

### Access to a project

`GET /api/projects/{project_id}/access` → 200

```json
{
  "people": [
    {"user": {"id": 2, "email": "sari@example.test", "display_name": "Sari Dewi", "is_owner": false, "disabled": false, "created_at": "2026-12-06T02:15:04Z"},
     "role": "viewer", "own_role": null, "groups": [{"id": 1, "name": "Field technicians", "role": "viewer"}]}
  ],
  "groups": [
    {"id": 1, "project_id": null, "slug": "field-technicians", "name": "Field technicians", "description": "", "member_count": 1, "role": "viewer"}
  ]
}
```

`people` holds everyone with a role in the project, ordered by user `id`:
`role` is the one that counts, `own_role` is the role given by name or
`null`, and `groups` lists the groups that bring the person in. An owner with
no role by name and no group is listed with `role` `admin`, `own_role`
`null` and `groups` `[]`. Disabled users are left out. `groups` holds the
groups in the project, ordered by `id`.

| Call | Result |
|---|---|
| `PUT /api/projects/{project_id}/members/{user_id}` | 200 and the access object. Body `{"role"}`: `admin`, `operator` or `viewer`. Adds the person or changes their role |
| `DELETE …/members/{user_id}` | 204, also when the person had no role by name |
| `PUT /api/projects/{project_id}/groups/{group_id}` | 200 and the access object. Body `{"role"}`. Adds the group or changes its role. `group_not_found` for another project's own group |
| `DELETE …/groups/{group_id}` | 204, also when the group was not in the project |

## Servers

**Replaces** the slice-1 server object by adding fields. A server added by
hand:

```json
{
  "id": 1, "name": "web-1", "connection": "ssh", "address": "192.0.2.10",
  "ssh_user": "deploy", "ssh_port": 22, "ssh_key_path": "/home/me/.ssh/id_ed25519",
  "groups": ["web"], "uses_sudo": true, "created_at": "2026-12-06T02:15:04Z",
  "test": {"status": "failed", "tested_at": "2026-12-06T02:15:09Z", "checks": []},
  "project_id": 1,
  "environment": {"id": 1, "name": "default", "protected": false},
  "origin": "manual",
  "inventory_source_id": null,
  "in_inventory": true,
  "left_inventory_at": null,
  "status": "sudo_failed",
  "status_reason": "sudo asked for a password. mangest only supports sudo without a password for now."
}
```

| Field | Rule |
|---|---|
| `environment_id` (request) | Optional. Default: the project's first environment by `position` |
| `origin` | `manual`, or `inventory` for a server a followed file lists |
| `in_inventory` | `false` once the file no longer lists the server. Always `true` for `manual` |
| `status` | One word from the table below |
| `status_reason` | The `message` of the first failed check, or `""` |

For `origin` `inventory`: `name` is the host's name in the file; `address`,
`ssh_port` and `ssh_user` are what the file says (`ansible_host`,
`ansible_port`, `ansible_user`), with the name as the address and 22 as the
port when the file gives none, and `""` as the user when it gives none;
`groups` are the file's groups for the host, parents included, sorted,
without `all` and `ungrouped`; `environment`, `uses_sudo` and `ssh_key_path`
come from the followed file's settings.

### Status

| `status` | When |
|---|---|
| `ready` | Every check passed |
| `unreachable` | The login check failed and the machine did not answer: a timeout, a refused connection, no route, or a name that does not resolve |
| `login_failed` | The login check failed and the machine answered: `Permission denied`, `Authentication failed` or `Too many authentication failures` |
| `sudo_failed` | The sudo check failed |
| `failed` | Any other failed test: a changed host key, no usable Python, or anything mangest does not recognise |
| `not_tested` | No test has finished yet |

### Calls

Under `/api/projects/{project_id}`:

| Call | Result |
|---|---|
| `POST /servers` | As slice 1, with `environment_id`. Always `origin` `manual` |
| `GET /servers` | 200 `{"servers": [...]}`, ordered by `id`. Optional query: `status`, `environment_id`, `group`, `origin`, `in_inventory` (`true` or `false`) |
| `GET /servers/{id}` | 200 and the server |
| `PATCH /servers/{id}` | 200 and the server. Body `{"environment_id"}`. `server_from_inventory` for a server from a file |
| `POST /servers/{id}/test` | As slice 1 |
| `DELETE /servers/{id}` | As slice 1. `server_from_inventory` while `in_inventory` is `true` |

## Inventory files

A project follows inventory files. A followed file is the list: after every
sync of its repository mangest reads it again and makes the project's
servers match it.

```json
{
  "id": 1, "project_id": 1, "repository_id": 1, "path": "inventories/lab.ini",
  "environment": {"id": 1, "name": "default", "protected": false},
  "ssh_user": "", "ssh_key_path": "", "uses_sudo": false,
  "status": "read", "error": "",
  "read_commit": "9f2c1e7a4b0d3c5e6f708192a3b4c5d6e7f80910",
  "read_at": "2026-12-06T02:16:00Z",
  "server_count": 3,
  "skipped": [{"name": "odd-1", "reason": "Its address is worked out when a playbook runs, so mangest cannot know it."}],
  "created_at": "2026-12-06T02:16:00Z"
}
```

| Field | Rule |
|---|---|
| `repository_id`, `path` | Required. `path` is one of the scan's `inventories`. They cannot be changed later |
| `environment_id` (request) | Required |
| `ssh_user`, `ssh_key_path` | Optional, default `""`: log in the way the repository says. A value replaces the repository's for every server from this file. `ssh_key_path` follows the slice-1 rule |
| `uses_sudo` | Optional, default `false` |
| `status` | `read`, or `unreadable` when the latest read failed. `error` is then one plain sentence, and the servers stay as the last good read left them |
| `server_count` | Servers from this file with `in_inventory` `true` |

### How a file is read

- mangest asks `ansible-inventory --list` for the file, in the repository's
  checkout at its commit. Nothing in the file is run: only the `ini` and
  `yaml` inventory plugins are enabled, and no variables plugin is. A script
  or a file that names a plugin is `inventory_unreadable`.
- Of each host's variables only `ansible_host`, `ansible_port`,
  `ansible_user` and `ansible_connection` are read. No other variable is
  stored, logged or returned.
- A host is skipped, with a reason in `skipped`, when: one of those four
  values contains `{{`; its connection is neither `ssh` (also the default
  and `paramiko`, `smart`) nor `local`; its name does not match
  `^[A-Za-z0-9][A-Za-z0-9._-]{0,252}$`; or the project already has a server
  of that name from somewhere else.
- A file that lists more than 2000 hosts is `inventory_unreadable`.

### What a read changes

| In the file | In the project |
|---|---|
| A host that is new | A server is added, `not_tested`, and tested |
| A host whose address, port, user, connection or groups changed | The server is updated. It is tested again if anything but its groups changed |
| A host that is gone | The server stays, with `in_inventory` `false` and `left_inventory_at` set |
| A host that is back | The same server, `in_inventory` `true`, tested again |
| The file cannot be read | Nothing. `status` is `unreadable` |

Connection tests after a read run in the background, at most four at a
time. The call that caused the read does not wait for them.

A connection test of a server from a file gives Ansible the file itself, as
a run does (see Runs).

### Calls

Under `/api/projects/{project_id}`:

| Call | Result |
|---|---|
| `POST /inventory-sources` | 201 and the object, after the first read. `inventory_not_found`, `inventory_unreadable` and `inventory_followed` leave nothing behind |
| `GET /inventory-sources` | 200 `{"inventory_sources": [...]}`, ordered by `id` |
| `GET /inventory-sources/{id}` | 200 and the object |
| `PATCH /inventory-sources/{id}` | 200 and the object. Body: any of `environment_id`, `ssh_user`, `ssh_key_path`, `uses_sudo`. Its servers take the new values and are tested again |
| `POST /inventory-sources/{id}/read` | 200 and the object, after reading the file again in the checkout as it is. No body. Does not sync |
| `DELETE /inventory-sources/{id}` | 204. Its servers are removed; past runs keep their results. `server_busy` if one is in a running run |
| `GET /repositories/{id}/inventory?path=…` | 200 `{"path", "hosts": [{"name", "address", "ssh_port", "ssh_user", "connection", "groups"}], "skipped": [...]}`: what following the file would give. Changes nothing |

## Repositories

Under `/api/projects/{project_id}/repositories`, as slice 1. `name` is
unique in its project. The object gains:

```json
{"project_id": 1, "sync_status": "synced", "sync_error": "", "sync_detail": "", "sync_failed_at": null}
```

A failed sync still answers `sync_failed`. It also sets `sync_status` to
`sync_failed`, `sync_error` to the plain sentence and `sync_detail` to git's
text, and leaves `commit` and `synced_at` at the last good copy. The next
good sync clears them.

`POST …/repositories/{id}/sync` answers the repository object with one more
field, `inventory_changes`, one entry per followed file of this repository,
ordered by source `id`:

```json
{"inventory_changes": [{"source_id": 1, "path": "inventories/lab.ini", "status": "read", "added": ["web-3"], "updated": [], "removed": ["web-2"]}]}
```

Names in each list are sorted. `DELETE` answers `repository_in_use` while a
file of the repository is followed.

## Runs

Under `/api/projects/{project_id}/runs`, as slice 1 with these changes.

### Start a run

Two more fields:

| Field | Rule |
|---|---|
| `confirm_protected` | Optional, default `false` |
| `show_diff` | Optional, default `false`. When `true`, Ansible is given `--diff`, and the output shows the lines it changes in files |

**Replaces** the slice-1 order. The first failure is the error returned:

1. Validate the body. A number that does not fit a 64-bit float, such as
   `1e400`, is a `validation_error` on `arguments`.
2. Sync the repository, then read its followed files again. `sync_failed`
   unless `use_last_commit` is `true`.
3. Check `playbook` against a scan of the synced checkout.
4. Check the servers: all in this project (`server_not_found`); none with
   `in_inventory` `false` (`server_not_in_inventory`); all from one followed
   file, or all `manual` (`mixed_servers`); the file is in the run's
   repository (`inventory_in_other_repository`).
5. If `dry_run` is `false` and a chosen server's environment is protected,
   `confirm_protected` must be `true` (`confirmation_needed`).
6. Check that no chosen server is in a running run.
7. Record the run and start Ansible.

A run that is cancelled before Ansible starts answers 202 with the run as
it is then, `cancelled`.

### Run object

Added fields:

```json
{
  "project_id": 1,
  "started_by_user_id": 1,
  "inventory_path": "inventories/lab.ini",
  "confirmed_protected": false,
  "show_diff": false,
  "ran_for_real": [],
  "results": [
    {"server_id": 1, "server_name": "web-1", "environment": "default", "address": "", "status": "changed",
     "counts": {"ok": 1, "changed": 1, "unreachable": 0, "failed": 0, "skipped": 0, "rescued": 0, "ignored": 0}}
  ]
}
```

- `inventory_path` is `""` for servers added by hand.
- `environment` and `address` in a result are the server's when the run
  started.
- A result's `status` can also be `stopped`: the run was cancelled, timed
  out or was cut off by a restart before Ansible's summary named the server.
  `not_targeted` is now only for a run that ended by itself.

### A dry run says what it did

**Replaces** the slice-1 note. In a dry run mangest reads which tasks Ansible
ran outside dry-run mode.

- `ran_for_real` lists the names of those tasks, in the order they first
  ran, without repeats. It is `[]` for a run that is not a dry run.
- When it is empty, `notes` holds: `"Dry run: every task ran in dry-run
  mode. Tasks that run commands are skipped in a dry run, so this is a
  guide, not a guarantee."`
- When it is not, `notes` holds instead a sentence that starts `"Not a full
  dry run:"`, gives the number of tasks and says they ran for real.
- When a file in the run's copy of the repository sets `check_mode` with a
  template (`{{`), `notes` also holds a sentence that starts `"mangest
  cannot tell"` and names up to five such places as `path:line`.
- No note says that nothing was changed.

### How Ansible is started

**Replaces** the slice-1 inventory rule for servers from a followed file.
Servers added by hand keep the generated inventory.

- Inventory: the followed file itself, in the run's copy of the repository
  at `commit`, so the `group_vars` and `host_vars` beside it apply. After it
  comes a second inventory mangest writes, holding only `ansible_user` and
  `ansible_ssh_private_key_file` for the chosen servers, and only when the
  followed file's `ssh_user` or `ssh_key_path` is set.
- The run is limited to the chosen servers by name, through a file, never on
  the command line.
- Only the `ini` and `yaml` inventory plugins are enabled. An inventory that
  cannot be read fails the run.
- `--diff` only when `show_diff` is `true`.

### What mangest hides in output

Before a line reaches `output.log`, the stream or a download:

- A private key block, from a `-----BEGIN … PRIVATE KEY-----` line to its
  `-----END … PRIVATE KEY-----` line, becomes one line, `[private key
  hidden]`.
- For a run on servers from a followed file: each value, six characters or
  longer, of an inventory variable whose name contains `pass`, `secret`,
  `token` or `api_key` becomes `********`. mangest reads those values when
  the run starts, keeps them in memory for the run, and never stores them.

A secret that mangest does not know, printed by a playbook, still reaches
the output. Use `no_log: true` on such a task.

### Calls

| Call | Result |
|---|---|
| `GET /runs` | As slice 1, within the project. One more optional query: `started_by_user_id` |
| The rest | As slice 1. A run of another project is `run_not_found` |

### After mangest was stopped abruptly

**Replaces** the slice-1 `restarted` row. When mangest starts and finds a run
recorded as `running`, it first stops the Ansible processes that run left
behind, and only then ends the run as `failed` with reason `restarted`. Until
those processes are gone the run stays `running`, its servers stay busy, and
mangest keeps trying. `POST …/cancel` on such a run tries at once.

## Health

`GET /api/health` gains `stuck_runs`: the ids of runs whose old processes
mangest has not been able to stop, `[]` normally. `status` is `degraded`
while it is not empty.

## Changes

Every call in this file that changes something records one event.

`GET /api/projects/{project_id}/events` → 200 `{"events": [...]}`, newest
first. Optional query: `limit` (default 50, at most 500).

```json
{"id": 7, "at": "2026-12-06T02:16:00Z", "actor": "admin", "actor_user_id": 1,
 "action": "group.added", "subject_type": "group", "subject_id": 1, "subject_name": "Field technicians",
 "changes": {"role": [null, "viewer"]}}
```

| `subject_type` | `action` |
|---|---|
| `project` | `project.created`, `project.updated` |
| `group` (a project's own group) | `group.created`, `group.updated`, `group.deleted`, `group.person_added`, `group.person_removed` |
| `environment` | `environment.created`, `environment.updated`, `environment.deleted` |
| `member` | `member.added`, `member.changed`, `member.removed`. The subject is the user |
| `group` | `group.added`, `group.changed`, `group.removed`. The subject is the group |
| `repository` | `repository.connected`, `repository.deleted` |
| `inventory_source` | `inventory_source.followed`, `inventory_source.updated`, `inventory_source.unfollowed` |
| `server` | `server.added`, `server.updated`, `server.left_inventory`, `server.removed` |

`changes` maps a field to `[before, after]` and is `{}` when the action says
it all. It never holds a key path's contents, a password or a token. When
mangest acted by itself, after a sync, `actor` is `"mangest"` and
`actor_user_id` is `null`.

Changes to users and to shared groups themselves are recorded with no
project and are not in this list.

## Small corrections to slice 1

- `POST` calls that take no body (`test`, `sync`, `cancel`, `read`) accept an
  empty body or `{}`. Anything else is a `validation_error`.
- A body over 1 MiB is `body_too_large`, not `invalid_json`.
- A path with an empty segment, such as `/api//health`, is `not_found` as
  JSON, not a redirect.
