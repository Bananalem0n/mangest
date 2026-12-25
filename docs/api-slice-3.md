# mangest API, slice 3

This file adds to `docs/api.md` (slice 1) and `docs/api-slice-2.md`
(slice 2). Everything there still holds, except where a section below says
**Replaces**.

What slice 3 adds: tasks (a playbook with a name, a form and a rule for who
may run it), their versions, task files kept in a repository, running a
task, filling the run dialog from a person's past runs, the servers a
playbook targets, and inventory files from another repository of the same
project. Added on 2026-12-08: tags on
servers, repositories, tasks and playbooks, and what people write about a
playbook.

## Not in this slice

- Signing in. Every request still acts as user 1, and tests replace the
  acting person as in slice 2.
- Writing to a repository. mangest reads task files and never writes one.
- Secret form fields, pinned servers, drafting a form from a playbook.
- The web page. It uses these calls and adds none.

## Errors

Added to the slice-1 and slice-2 tables:

| Status | Code | When |
|---|---|---|
| 403 | `task_forbidden` | The acting person may see the task but not run it (section "Who may run a task") |
| 403 | `kept_for_groups` | A custom run of a playbook whose every active task is kept for groups the operator is not in |
| 404 | `task_not_found`, `version_not_found` | No such record in this project |
| 409 | `slug_taken` | Another task of the project has that slug, archived or not |
| 409 | `task_changed` | The task's version is not `base_version`. `details.version` is the version it has now. Nothing is saved |
| 409 | `task_from_file` | The call would change the definition of a task read from a file. `details.path` is the file |
| 409 | `task_archived` | Editing, restoring or running an archived task |
| 409 | `task_playbook_missing` | Running a task whose `playbook_status` is not `present`. `details.playbook_status` says which |
| 422 | `group_not_in_project` | A task is handed to a group that has no role in the project. `details.group_ids` lists them |

A run's `validation_error` on a value names the field as `values.<variable>`
in `details.field`.

## Who may call what

**Replaces** the slice-2 table's rows for runs. The rest of it holds.

| Needs | Calls |
|---|---|
| Any role in the project | Every `GET` under the project, including tasks, versions, task files, targets and a person's own recent runs |
| Any role, and "may run" below | `POST …/tasks/{id}/runs` |
| `operator` | `POST …/runs` (the custom run), with the guard in "The custom run" |
| Any role, for a run the person started; `operator` for any run | `POST …/runs/{id}/cancel` |
| `admin` | Make, edit, archive, unarchive, restore and copy a task; hand a task to groups; switch task files on or off for a repository; set tags; write a playbook's note |

### Who may run a task

A person may run a task when any of these holds:

1. their role in the project is `admin`;
2. they are in a group the task was handed to (`groups`), and that group
   still has a role in the project;
3. the task's `run_access` is `operators` and their role is `operator`.

A person with a role who may not run it gets `task_forbidden`. A person
with no role gets `project_not_found`, as for every call under a project.
The task object's `may_run` gives the answer for the acting person.

## Tasks

Everything below is under `/api/projects/{project_id}`.

### Task object

```json
{
  "id": 3,
  "project_id": 1,
  "repository_id": 1,
  "playbook": "playbooks/fetch-file.yml",
  "slug": "fetch-a-file",
  "name": "Fetch a file",
  "summary": "Copy one file from each server and offer it as a download.",
  "guidance": "Use it when someone asks for a log or a config file from a server.",
  "changes_servers": false,
  "timeout_seconds": 600,
  "fields": [
    {"variable": "remote_path", "label": "File on the server", "kind": "text", "default": null, "choices": [], "help": "An absolute path, such as /var/log/syslog.", "required": true},
    {"variable": "lines", "label": "Last lines only", "kind": "number", "default": 500, "choices": [], "help": "", "required": false}
  ],
  "origin": "app",
  "source_path": "",
  "source_error": "",
  "version": 4,
  "playbook_status": "present",
  "playbook_hosts": ["web:!canary"],
  "run_access": "operators",
  "groups": [{"id": 1, "name": "Field technicians"}],
  "may_run": true,
  "created_by_user_id": 1,
  "created_at": "2026-12-07T02:15:04Z",
  "updated_by_user_id": 1,
  "updated_at": "2026-12-07T02:20:00Z",
  "archived_at": null
}
```

| Field | Rule |
|---|---|
| `repository_id` | Required on create. A repository of the project. Cannot be changed |
| `playbook` | Required on create. A `path` from the repository's scan of the checkout as it is (no sync): `playbook_not_found` otherwise |
| `slug` | Optional on create, made from `name` as a project's is. Matches `^[a-z0-9][a-z0-9-]{0,62}$`, unique in the project among all tasks, archived ones too. Cannot be changed |
| `name` | Required, 1 to 80 characters after spaces at both ends are removed, no control characters |
| `summary` | Optional, default `""`, at most 200 characters, one line |
| `guidance` | Optional, default `""`, at most 2000 characters |
| `changes_servers` | Optional, default `true`. `false` marks a task that only reads (see "Run a task") |
| `timeout_seconds` | Optional, default 1800, 1 to 86400. The time limit of the task's runs |
| `fields` | Optional, default `[]`, at most 50. The form, in order. See "Form fields" |
| `origin` | `app` for a task made in mangest, `file` for one read from a task file |
| `source_path` | For `file`, the file's path in the repository, such as `.mangest/tasks/fetch-a-file.yml`. `""` for `app` |
| `source_error` | For `file`, one plain sentence when the latest read of the file failed, with its line; `""` otherwise. The task keeps its last good version meanwhile |
| `version` | The number of the version the task holds now, from 1 |
| `playbook_status` | `present`, `missing` (the repository at its commit has no such playbook, or the path leaves the repository) or `unreadable` (the file is there but is not a playbook mangest can read). Worked out on create and after every sync of the repository |
| `playbook_hosts` | The `hosts` value of each play of the playbook, from the scan, each once, in order. `[]` when the playbook is not `present` |
| `run_access` | `operators` (default) or `groups`. See "Who may run a task" |
| `groups` | The groups the task was handed to, ordered by `id`, as `{id, name}` |
| `may_run` | Whether the acting person may run the task (section "Who may run a task") |
| `created_by_user_id`, `updated_by_user_id` | The account, or `null` when mangest read the task from a file |
| `archived_at` | `null`, or when the task was archived |

### Form fields

```json
{"variable": "level", "label": "Log level", "kind": "choice", "default": "info", "choices": ["info", "debug"], "help": "", "required": false}
```

| Field | Rule |
|---|---|
| `variable` | Required. Matches `^[A-Za-z_][A-Za-z0-9_]*$`, at most 64 characters, does not start with `ansible_` or `mangest_`, and is unique in the form |
| `label` | Required, 1 to 80 characters |
| `kind` | Required. `text`, `number`, `yes_no` or `choice` |
| `default` | Optional, default `null`. When not `null`: a string for `text`, a number for `number`, `true` or `false` for `yes_no`, one of `choices` for `choice` |
| `choices` | Required and not empty for `choice`, each a string or a number, no repeats, at most 100. Must be `[]` or absent for every other kind |
| `help` | Optional, default `""`, at most 500 characters |
| `required` | Optional, default `false` |

A field's error names it in `details.field` as `fields.<position>.<name>`,
counting from 0, such as `fields.1.variable`.

### Calls

| Call | Result |
|---|---|
| `GET /tasks` | 200 `{"tasks": [...]}`, ordered by `id`. Archived tasks are left out unless `archived=true` is in the query. Optional query: `repository_id` |
| `POST /tasks` | 201 and the task, version 1. Body: the fields above that a request may set, and `note` |
| `GET /tasks/{id}` | 200 and the task, archived or not |
| `PATCH /tasks/{id}` | 200 and the task. Body: `base_version` (required) and any of `name`, `summary`, `guidance`, `playbook`, `changes_servers`, `timeout_seconds`, `fields`, `note`. See "Versions" |
| `POST /tasks/{id}/archive` | 200 and the task. No body. Archiving an archived task changes nothing. `task_from_file` for a file task: remove its file instead |
| `POST /tasks/{id}/unarchive` | 200 and the task. No body. `task_from_file` for a file task. `slug_taken` cannot happen: an archived task keeps its slug |
| `GET /tasks/{id}/versions` | 200 `{"versions": [...]}`, newest first |
| `GET /tasks/{id}/versions/{version}` | 200 and the version with its `definition` and `changes` |
| `POST /tasks/{id}/versions/{version}/restore` | 200 and the task, at a new version. Body `{}` or `{"base_version"}` |
| `GET /tasks/{id}/file` | 200, `application/yaml`, `Content-Disposition: attachment; filename="<slug>.yml"`: the task as a task file |
| `POST /tasks/{id}/copy` | 201 and a new `app` task, version 1, of the same definition. Body `{}` or any of `slug`, `name`. Without `slug` the copy's is the task's slug with `-copy` added, then `-copy-2`, `-copy-3` and so on until one is free |
| `PUT /tasks/{id}/access` | 200 and the task. Body `{"run_access", "group_ids"}`, both required. Replaces who may run the task |
| `POST /tasks/{id}/runs` | See "Run a task" |
| `GET /tasks/{id}/recent-runs` | See "Fill the dialog from a past run" |
| `GET /tasks/{id}/targets` | See "Which servers the playbook targets" |

A `POST`, `PATCH` or `PUT` on a task of another project, or on an id that
does not exist, is `task_not_found`. Every call above but the `GET`s
refuses `task_from_file` before it reads a body field, apart from `copy`,
`access` and `runs`, which work on a file task too.

## Versions

Every save of a task's definition writes one version. The definition is
`playbook`, `name`, `summary`, `guidance`, `changes_servers`,
`timeout_seconds` and `fields`. Who may run the task (`run_access`,
`groups`) is not part of it.

```json
{"version": 4, "note": "Restored version 2", "source_commit": "", "saved_by_user_id": 1, "saved_by": "admin", "saved_at": "2026-12-07T02:20:00Z"}
```

`saved_by` is the person's display name as it is now (the version keeps
the account, not the name), or `"mangest"` for a read of a file, whose
`saved_by_user_id` is `null` and whose `source_commit` is the commit the
file was read at.

`GET …/versions/{version}` adds two fields:

```json
{
  "definition": {"playbook": "playbooks/fetch-file.yml", "name": "Fetch a file", "summary": "", "guidance": "", "changes_servers": false, "timeout_seconds": 600, "fields": []},
  "changes": {"timeout_seconds": [1800, 600]}
}
```

`changes` maps each definition field that differs from the version before
to `[before, after]`; `fields` is compared as a whole list. Version 1 has
`{}`.

### Edits

- `PATCH` sends `base_version`, the version the edit started from. When the
  task holds another version, the answer is `task_changed` with
  `details.version`, and nothing is saved.
- A `PATCH` whose definition fields are all equal to the task's saves no
  version and answers the task as it is.
- `note` is optional, at most 200 characters, one line. It is kept on the
  version only.
- `PATCH` of an archived task is `task_archived`.

### Restore

`POST …/versions/{n}/restore` writes a new version whose definition is
version `n`'s, with the note `Restored version n`. Nothing is rewritten or
removed. When `base_version` is sent and the task holds another version, it
is `task_changed`. Restoring the version the task holds already still
writes a new version. A file task is `task_from_file`; an archived task is
`task_archived`.

## Task files

A repository may hold task files at `.mangest/tasks/<slug>.yml`, one task
per file. The file name without `.yml` is the slug and must match the slug
pattern; other files in that folder are skipped. The file is the task
object's definition fields, with `fields` as in "Form fields":

```yaml
name: Fetch a file
summary: Copy one file from each server and offer it as a download.
guidance: Use it when someone asks for a log or a config file from a server.
playbook: playbooks/fetch-file.yml
changes_servers: false
timeout_seconds: 600
fields:
  - variable: remote_path
    label: File on the server
    kind: text
    required: true
```

- `name` and `playbook` are required; the others take the defaults of the
  task object. A key that is not in the list, a value of the wrong type, a
  field named `ansible_…` or `mangest_…`, a YAML tag (`!!str` included), an
  anchor or alias, more than one YAML document, or a file of 64 KiB or more
  makes the file unreadable, with the line where it can be told. No
  template is evaluated.
- The files are read from git's record of the commit, never from the
  checkout's folder. A link or a submodule in the folder is unreadable.
- `playbook` is a path from the repository's root. A path that leaves the
  repository, or names no playbook of the scan, gives `playbook_status`
  `missing`.

### The switch

The repository object gains `task_files`, `false` for a new repository.

| Call | Result |
|---|---|
| `PATCH /repositories/{id}` | 200 and the repository. Body `{"task_files"}`. Switching it on reads the files of the checkout as it is at once, and the answer has `task_changes`. Switching it off archives the repository's file tasks, and the answer has `task_changes` too |

### What a read changes

After every good `POST …/repositories/{id}/sync` of a repository with
`task_files` on, mangest reads its task files again and makes the project's
file tasks of that repository match them. The sync a run starts with does
not read task files; it only works out `playbook_status` again. The sync's
answer gains `task_changes`:

```json
{"task_changes": {"added": ["fetch-a-file"], "updated": [], "archived": ["old-task"], "unreadable": [{"path": ".mangest/tasks/broken.yml", "error": "Line 3: unknown key \"nmae\"."}], "skipped": [{"path": ".mangest/tasks/ping.yml", "reason": "The project already has a task with the slug ping, made in mangest. Rename the file to give this task another slug."}]}}
```

Every list is sorted. With `task_files` off, `task_changes` is
`{"added": [], "updated": [], "archived": [], "unreadable": [], "skipped": []}`.

| In the repository | In mangest |
|---|---|
| A new file | A task is added, `origin` `file`, version 1, with the commit |
| A file of an archived file task of this repository | The task is brought back, at a new version if its definition changed. Its slug is listed in `added` |
| A file that changed | A new version, with the commit |
| A file that is the same | Nothing |
| A file that is gone | The task is archived. Its versions and runs stay |
| A file that cannot be read | The task's `source_error` is set and nothing else changes. A new file that cannot be read adds no task |
| A file whose name is not `<slug>.yml` | Skipped, with a reason |
| A slug another task of the project has | The file is skipped, with a reason naming both |

After every sync, whatever `task_files` says, each task of the repository
has its `playbook_status` worked out again at the new commit.

## Run a task

`POST /api/projects/{project_id}/tasks/{task_id}/runs`

```json
{"values": {"remote_path": "/var/log/syslog"}, "server_ids": [1, 2], "dry_run": false, "confirm_protected": false, "show_diff": false, "use_last_commit": false}
```

| Field | Rule |
|---|---|
| `values` | Optional object, default `{}`. One entry per form field the person fills in |
| `server_ids`, `dry_run`, `confirm_protected`, `show_diff`, `use_last_commit` | As for `POST …/runs` |

There is no `playbook`, `repository_id`, `arguments`, `tags`, `skip_tags` or
`timeout_seconds`: they come from the task. Sending one is a
`validation_error`.

The checks, in order. The first failure is the error returned:

1. Validate the body.
2. The task is in this project (`task_not_found`), is not archived
   (`task_archived`), and its `playbook_status` is `present`
   (`task_playbook_missing`).
3. The person may run it (`task_forbidden`).
4. The values match the form: only the form's variables; `text` a string,
   `number` a number, `yes_no` `true` or `false`, `choice` one of its
   choices; every `required` field given and, for `text`, not `""`. A field
   not sent takes its default; one whose default is `null` is then left
   out. A value may be `null` only for a field that is not required, and
   is then left out. Each failure is a `validation_error` on
   `values.<variable>`.
5. The checks of slice 2's "Start a run", from its step 2, with the task's
   repository and playbook. Step 5 applies only when the task's
   `changes_servers` is `true`: a task that only reads needs no
   `confirm_protected`.

→ 202 and the run object.

The run records the task: `task_id`, `task_name` and `task_version` as they
were when it started, and `arguments` as given to Ansible, defaults filled
in. Its `timeout_seconds` is the task's. A run never changes when the task
changes later.

### Run object

Added fields. `null`, `""` and `null` for a run started from a playbook:

```json
{"task_id": 3, "task_name": "Fetch a file", "task_version": 4}
```

`GET …/runs` gains one more optional query: `task_id`.

### Cancel

**Replaces** the role of `POST …/runs/{id}/cancel`. The person who started
a run may cancel it whatever their role. Anyone else needs `operator`; a
viewer gets `forbidden` with `needs` `operator`.

### The custom run

`POST …/runs` stays as slice 2 has it, for operators and admins, with one
more check after step 3 (the playbook is checked against the scan): when
the playbook has at least one task in the project that is not archived,
and every such task has `run_access` `groups` and is handed to no group the
person is in, an operator gets `kept_for_groups`. An admin never does.

## Fill the dialog from a past run

`GET …/tasks/{id}/recent-runs` → 200

```json
{"runs": [
  {"run_id": 41, "started_at": "2026-12-07T02:20:00Z", "dry_run": false, "show_diff": false,
   "server_ids": [1, 2], "values": {"remote_path": "/var/log/syslog", "lines": 500},
   "dropped_servers": [{"id": 7, "name": "web-7"}], "dropped_values": ["old_field"]}
]}
```

- The acting person's own runs of this task that started in the last 7
  days (168 hours before the call), newest first, at most 20.
- `server_ids` are the run's servers that are still in the project with
  `in_inventory` `true`, in the run's order. The others are in
  `dropped_servers` with the name the run recorded.
- `values` are the run's arguments for the variables the task's form has
  now. The others are named in `dropped_values`, sorted.
- Nothing is stored for this: it is read from the runs. It never holds
  `confirm_protected`.

## Which servers the playbook targets

`GET …/tasks/{id}/targets` → 200

```json
{
  "playbook": "playbooks/fetch-file.yml",
  "commit": "9f2c1e7a4b0d3c5e6f708192a3b4c5d6e7f80910",
  "servers": [
    {"id": 1, "name": "web-1", "targeted": true},
    {"id": 3, "name": "canary-1", "targeted": false},
    {"id": 9, "name": "edge-1", "targeted": null}
  ],
  "notes": ["mangest cannot tell which of the servers added by hand this playbook targets: its hosts line is a variable. All of them are offered."]
}
```

- `servers` lists every server of the project with `in_inventory` `true`,
  ordered by `id`.
- `targeted` is `true` when Ansible lists the server for a play of the
  playbook, `false` when it lists it for none, and `null` when mangest
  cannot tell. A page offers a server unless `targeted` is `false`.
- mangest cannot tell when any play-level value of the playbook, or of a
  playbook it imports, holds `{{`, `{%` or `{#`, apart from `tasks`,
  `pre_tasks`, `post_tasks`, `handlers`, `roles` and `vars`; when an
  `import_playbook` is templated or leaves the repository; or when the
  playbook cannot be read as YAML. Ansible evaluates play keywords such as
  `hosts`, `name`, `vars_files`, `vars_prompt`, `serial` and `strategy`
  while it lists hosts, and a lookup in one would run on this machine,
  so mangest does not ask it.
  It also cannot tell when the playbook is not in the checkout, when a followed file
  has not been read yet, or when Ansible could not list the hosts. `notes` then holds one plain sentence per
  inventory it could not tell for, saying why.
- mangest asks `ansible-playbook --list-hosts`, with no extra vars, once
  per inventory: each followed file of the project, at its repository's
  checkout commit, and one for the servers added by hand. It keeps each
  answer in memory by the playbook's repository, commit and path and the
  inventory's commit or contents, so the same question does not start
  Ansible again. Nothing is stored in the database.
- The playbook is read from the checkout as it is. The call does not sync.

## Inventory from another repository

**Replaces** slice 2's step 4 rule `inventory_in_other_repository`: the
chosen servers may come from a followed file in any repository of the
project. The code is no longer given.

- The playbook's repository is synced as before. The inventory's repository
  is not synced; the run uses the followed file's `read_commit`, the commit
  its servers were last read at. That repository is copied before the
  run's own repository is held, so two runs never wait for each other.
  When the file is read again between the copy and the check of the
  servers, the run answers `repository_busy`; start it again.
- Ansible is given the followed file in a copy of that repository at that
  commit, so the `group_vars` and `host_vars` beside the file apply. The
  playbook's repository stays the working folder, and its `ansible.cfg` is
  the one Ansible reads. The copy is put in the run's copy of the playbook's
  repository, in a folder `.mangest-inventory`; a repository that has a
  folder of that name cannot run with an inventory from another
  repository.
- The run object gains `inventory_repository_id` (the followed file's
  repository, or `null` for servers added by hand) and `inventory_commit`
  (that copy's commit, or `""`). For a file in the playbook's repository
  they are that repository and `commit`.

## A task for each playbook

Added on 2026-12-08. A repository has a
second switch, `auto_tasks`, on by default (also for repositories connected
before it). While it is on, mangest makes a plain task for each playbook of
the repository that has no task yet, archived ones included, so a task
someone archived is not made again:

- when the repository is connected, after every `POST …/repositories/{id}/sync`,
  and when the switch is turned on;
- not after the sync a run starts, which holds the repository's pin;
- for playbooks with at least one play of their own (`hosts` set); a
  playbook that only imports others gets none;
- named after the first play's `name`, or after the file's name when the
  play has none or it holds `{` or `}`; the slug is made from the name, with
  `-2`, `-3` and so on when it is taken;
- `origin` `app`, `created_by_user_id` `null`, `changes_servers` `true`,
  `timeout_seconds` 1800, no fields; version 1 has the note "Made by mangest
  for this playbook. Edit it to give it a form and a description.", and the
  trail records `task.created` with `actor` `"mangest"`.

When task files are read and a file gives a playbook its task, the task
mangest made for that playbook is archived if nobody changed it (still
version 1, made by no one); an edited one stays.

| Field or call | Rule |
|---|---|
| Repository object | Gains `auto_tasks`, `true` or `false` |
| `POST …/repositories` | Takes `auto_tasks`, optional, default `true`; `null` is a `validation_error` |
| `PATCH …/repositories/{id}` | Takes `task_files`, `auto_tasks` or both; at least one, or `validation_error` on `task_files`. Task files are read first. The answer gains `tasks_made` |
| `POST …/repositories/{id}/sync` | The answer gains `tasks_made`: the slugs of the tasks made, in the scan's order, `[]` when none |

## Tags

A tag is a key and a value on a server, a repository, a task or a
playbook of the project, for grouping, finding and seeing things at a
glance. Tags are kept in mangest. They are never written to a repository,
a server from an inventory file keeps its tags when the file is read again,
and a task's tags are not part of its versions.

Tag object: `{"key": "team", "value": "web"}`. Rules, each a
`validation_error` naming the field (`tags.<n>.key`, `tags.<n>.value`, or
`tags`):

- a key is 1 to 64 characters of `a-z`, `0-9`, `.`, `_`, `/` and `-`,
  starting with a letter or digit; keys starting with `mangest` are kept
  for mangest;
- a value is 0 to 128 characters, one line, with no space at either end;
- a key appears once on a thing; a thing has up to 20 tags.

Lists are answered sorted by key.

### Calls

| Call | Needs | Answer |
|---|---|---|
| `GET …/tags` | any role | 200 `{"tags": [entry, …]}`, every tag of the project ordered by kind, id, playbook and key. `?kind=` narrows to `server`, `repository`, `task` or `playbook` |
| `PUT …/servers/{id}/tags` | `admin` | 200 `{"tags": […]}`. The body is `{"tags": […]}`, the whole new list; `[]` takes them all off |
| `PUT …/repositories/{id}/tags` | `admin` | the same |
| `PUT …/tasks/{id}/tags` | `admin` | the same, for any task: a file task or an archived one too |

An entry is `{"kind": "server", "id": 3, "playbook": "", "key": "team",
"value": "web"}`. For a playbook, `id` is its repository's id and
`playbook` its path.

These calls are under `/api/projects/{project_id}` only. A thing of another
project answers its own `…_not_found`.

### Filtering a list

`GET …/servers`, `GET …/repositories` and `GET …/tasks` take `?tag=`, on
the slice-1 paths too: `tag=team` keeps things with the key `team`, any
value; `tag=team:web` keeps those whose value is `web`; `tag=canary:` keeps
those whose value is empty. A key that breaks the rules is a
`validation_error` on `tag`. It narrows the list after the call's other
filters.

## Playbook notes

What people write about a playbook in mangest: a description and tags.
The playbook file is never changed.

| Call | Needs | Answer |
|---|---|---|
| `GET …/repositories/{id}/playbook-notes` | any role | 200 `{"playbook_notes": [note, …]}`, every playbook of the repository with a description or tags, ordered by path. A note stays when its playbook leaves the repository, so it is there if the file comes back |
| `PUT …/repositories/{id}/playbook-notes` | `admin` | 200 the note. Body `{"playbook", "description", "tags"}`, all three required. `playbook` must be in the scan of the repository's checkout as it is, or `playbook_not_found`. An empty description and no tags removes the note |

Note object:

```json
{"repository_id": 1, "playbook": "playbooks/reboot.yml", "description": "Ask Lucia first.",
 "tags": [{"key": "risk", "value": "high"}], "updated_by_user_id": 1, "updated_by": "admin",
 "updated_at": "2026-12-08T03:10:00Z"}
```

A description is up to 2000 characters of text and line breaks.
`updated_by` and `updated_at` are those of the description; a note with
tags only has `null`, `""` and `null`.

## Changes

Added to the slice-2 table of `GET …/events`. Changes made by a read of a
task file have `actor` `"mangest"`.

| `subject_type` | `action` |
|---|---|
| `task` | `task.created`, `task.updated`, `task.restored`, `task.archived`, `task.unarchived`, `task.access_changed`, `task.unreadable` |
| `repository` | `repository.updated` (carries `task_files` or `auto_tasks`) |
| `server`, `repository`, `task` | `tags.changed` |
| `file` | `tags.changed`, `playbook_note.changed`: `subject_id` is the repository, `subject_name` the playbook's path |

- `task.created` carries `version` (`[null, 1]`). `task.updated` carries
  the definition fields that changed and `version`. `task.restored`
  carries the same and `restored_from`.
- `task.access_changed` carries `run_access` and `groups`, a list of group
  ids, before and after.
- `task.unreadable` carries `source_error` before and after.
- `repository.updated` carries `task_files`.
- `tags.changed` carries `tags` before and after, as text such as
  `"team: web, tier: 1"`. A list that changes nothing records nothing.
- `playbook_note.changed` carries `description` and `tags`, each when it
  changed.
