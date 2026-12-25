# mangest API, workspace: favorites, run results, run presets

This file adds to `docs/api.md` through `docs/api-slice-8.md`. Everything
there still holds, except where "Run results" below says **Replaces**.

## Task last run

`GET /api/projects/{project_id}/tasks` includes `last_run` on every task.
It is `null` when the task has never run in this project. Otherwise it contains
only the status and start time of the run with the highest id for that task
in this project, including a run still in progress.

```json
{"last_run":{"status":"failed","started_at":"2026-12-19T02:20:00Z"}}
```

`status` and `started_at` use the run history API's values and timestamp format.
Project viewers, including those with access through a group, see the same
summary. It grants no permission to run the task or read output. Archive,
repository and tag filters are unchanged. Other task replies omit `last_run`.

## Favorites

A **favorite** is a person's own, ordered reference to one task of a
project. It stores no values, servers, credentials or confirmations, never
starts a run and gives no right. Opening one leads to the task's own page
and run form, with every check they already make. A person's favorites are
seen by nobody else, owners included.

The list is kept in `task_favorites` (migration 0039).

### Paths

Under `/api/projects/{project_id}`:

| Call | Needs | Section |
|---|---|---|
| `GET /favorites` | any role in the project | Read |
| `PUT /favorites` | any role in the project | Replace |
| `PUT /favorites/order` | any role in the project | Reorder |

The role check comes before the body is read, as for every call. A role
given through a group counts, as everywhere. There is no slice-1 path
(`/api/favorites`).

### Read: `GET /favorites`

```json
{
  "favorites": [
    {"task_id": 4, "name": "Security updates", "changes_servers": true, "position": 0},
    {"task_id": 7, "name": "Show disk use", "changes_servers": false, "position": 1}
  ]
}
```

- `favorites`: the acting person's favorites in the project, ordered by
  `position`. `task_id`, `name` and `changes_servers` are the task object's
  `id`, `name` and `changes_servers` (`docs/api-slice-3.md`).
- Only tasks the person can see now are listed. An archived task is left
  out, not removed: it is listed again, in its place, once unarchived. A
  person who loses the project gets `project_not_found`, as for any call,
  and finds their favorites again when the role comes back.
- The order is the one the person last saved. mangest never reorders it.
  `position` may skip numbers while a favorite is hidden.

### Replace: `PUT /favorites`

Body:

```json
{"task_ids": [7, 4]}
```

`task_ids` is required: the ids of the tasks the person wants, in order, or
`[]` to clear them. It replaces the person's whole visible list in one
transaction. Favorites hidden because their task is archived are kept,
after the ones sent, in their old order **(builder's choice, not ruled)**.

| Status | Code | When |
|---|---|---|
| 200 | | The list, as `GET /favorites` answers it |
| 404 | `project_not_found` | The caller has no role in the project |
| 404 | `task_not_found` | An id is not a task of this project the caller can see now (none, another project's, or archived). Nothing is saved |
| 422 | `validation_error` | `task_ids` missing, the same id twice, more than 50 ids, or a field the call does not take. `details.field` names it |

Saving records nothing in the trail: it is the person's own view and
changes nothing in the project **(builder's choice, not ruled)**.

A new favorite goes at the end: the page sends the list it has with the new
id last.

### Reorder: `PUT /favorites/order` (ORDER)

Body, the same shape as Replace:

```json
{"task_ids": [4, 7]}
```

`task_ids` must be exactly the person's favorites that `GET /favorites`
lists now, each once, in the new order. Unlike Replace, this call can never
add or drop a favorite, so a page that read the list before another tab
changed it cannot lose one. A favorite hidden because its task is archived
is not named and keeps its slot among the others, so it comes back where it
was. The order is the person's own: it gives no right and touches nobody
else's list. Nothing is recorded in the trail, as for Replace.

| Status | Code | When |
|---|---|---|
| 200 | | The list, as `GET /favorites` answers it |
| 404 | `project_not_found` | The caller has no role in the project |
| 409 | `favorites_changed` | `task_ids` is not exactly the caller's visible favorites: one missing, one extra, or one that is not a favorite. Nothing is saved; read the list again |
| 422 | `validation_error` | `task_ids` missing, the same id twice, more than 50 ids, or a field the call does not take. `details.field` names it |

No migration: `task_favorites.position` (0039) already holds the order.

### Not in this file

Suggested tasks, choosing a start page, telemetry, and drag and drop.

## Run results

**Replaces** "any role" for the three calls below in the role tables of
`docs/api-slice-2.md` and `docs/api-slice-3.md`. Owner's decision of
2026-12-18: a viewer sees a run's status, not what it produced.

A run's **results** are its output and its files:

- `GET /runs/{id}/output`, with `?format=text` and the live stream alike
- `GET /runs/{id}/artifacts` (the files' names)
- `GET /runs/{id}/artifacts/{path}` (a file's bytes)

on the project path and on the slice-1 path (`/api/runs/...`) alike.

A person may see a run's results when any of these holds:

- they are an owner, or their role in the project is `operator` or higher;
- they started the run (`started_by_user_id`);
- the run is of a task they may run now (`docs/api-slice-3.md`, "Who may
  run a task": the same check that gives a task's `may_run`).

| Caller | Output | Artifact list | Download |
|---|---|---|---|
| viewer | 403 | 403 | 403 |
| viewer in a group the run's task is handed to | 200 | 200 | 200 |
| viewer who started the run | 200 | 200 | 200 |
| operator, admin | 200 | 200 | 200 |
| owner | 200 | 200 | 200 |
| no role in the project | 404 `project_not_found` | same | same |
| a run of another project | 404 `run_not_found` | same | same |

The refusal is `403 forbidden` with `details.needs` `operator`, like every
role refusal, and the message says the caller can see the run's status and
whom to ask. It is not a 404: the caller already sees that the run exists.

Still open to any role: the run list, the run object and
`GET /runs/{id}/evidence` (which holds nothing secret).

The run object of `GET /runs` and `GET /runs/{id}` gains one field:

| Field | Type | Meaning |
|---|---|---|
| `may_see_results` | boolean | Whether the caller may make the three calls above for this run, so a page hides them instead of showing an error |

Other answers that hold a run object (start, cancel, approve) do not carry
it **(builder's choice, not ruled)**: their caller started the run, or is an
operator.

## Run presets

A **preset** is a person's own, named filling of one task's run form:
explicit servers, explicit values, and the options `dry_run` and
`show_diff`. It is the stored sibling of "Fill the dialog from a past run"
(`docs/api-slice-3.md`). It never starts a run and gives no right: a page
fills the run form from it, and the run then makes every check it already
makes, against the task as it is then. A person's presets are seen by
nobody else, owners included.

Presets are kept in `task_presets` (migration 0040).

### Paths

Under `/api/projects/{project_id}/tasks/{id}`:

| Call | Needs | Section |
|---|---|---|
| `GET /presets` | any role in the project | Read |
| `POST /presets` | any role in the project | Create |
| `PUT /presets/{preset_id}` | any role in the project | Replace |
| `DELETE /presets/{preset_id}` | any role in the project | Delete |

The role check comes before the body is read, as for every call. A role
given through a group counts. There is no slice-1 path.

A task the person cannot see now (none, another project's, or archived) is
`task_not_found` on every call. An archived task's presets are kept and come
back when it is unarchived **(builder's choice, not ruled)**. A preset that
is not the acting person's, or not this task's, is `preset_not_found`: the
answer never says that it is someone else's.

### Preset object

```json
{"id": 3, "name": "Web tier, last 500 lines", "server_ids": [1], "values": {"lines": 500},
 "dry_run": false, "show_diff": false,
 "dropped_servers": [{"id": 7, "name": "web-7"}], "dropped_values": ["old_field"],
 "updated_at": "2026-12-19T02:20:00Z"}
```

- `server_ids`, `values`, `dropped_servers` and `dropped_values` mean what
  they mean in recent-runs: `server_ids` are the saved servers still in the
  project with `in_inventory` `true`, in the saved order. The others are in
  `dropped_servers`: a deleted server with the name saved with the preset,
  a server that left its inventory file with its name now, as recent-runs
  answers it **(builder's choice, not ruled)**.
- `values` are the saved values whose variable is still a field of the
  task's form, of a kind other than `credential`. The others are named in
  `dropped_values`, sorted.
- Nothing is removed from the stored preset when a server or field goes
  away: it is answered again once the server or field is back.
- `updated_at`: when the preset was created or last replaced.

### Read: `GET /presets`

200 `{"presets": [...]}`: the acting person's presets of this task, ordered
by `name` without regard to case, then `id`.

### Create: `POST /presets`, Replace: `PUT /presets/{preset_id}`

Body:

```json
{"name": "Web tier, last 500 lines", "server_ids": [1, 2],
 "values": {"remote_path": "/var/log/syslog", "lines": 500},
 "dry_run": false, "show_diff": false}
```

| Field | Rule |
|---|---|
| `name` | Required. Trimmed, then 1 to 60 characters, with no control character (so one line). Unique among the person's presets of this task, compared without regard to case. The comparison is SQLite's `NOCASE`, which folds only A to Z **(builder's choice, not ruled)** |
| `server_ids` | Required, may be `[]`. At most 200 ids, none twice, each a whole number above 0. Each must be a server of this project now; a server that left its inventory file is still one, and is answered in `dropped_servers` **(builder's choice, not ruled)** |
| `values` | Required object, may be `{}`. Every key must be a variable of the task's form now whose kind is not `credential`. Each value is a string, a number, `true`, `false` or `null`. The values, written as JSON, are at most 16 KiB. Required fields and the values' types are not checked here: the run checks them when it starts |
| `dry_run`, `show_diff` | Optional booleans, default `false` |

Any other field, `confirm_protected` and `use_last_commit` included, is
`validation_error`: a preset never stores a confirmation, and a credential
is never stored in one. `PUT` replaces the name, servers, values and options
together; a field left out of a `PUT` takes its default, as on `POST`.

A person keeps at most 20 presets per task.

| Status | Code | When |
|---|---|---|
| 201 | | `POST`: the preset, with `Location` set to its path **(builder's choice, not ruled)** |
| 200 | | `PUT`: the preset |
| 404 | `project_not_found` | The caller has no role in the project |
| 404 | `task_not_found` | See "Paths" |
| 404 | `preset_not_found` | `PUT`: see "Paths" |
| 404 | `server_not_found` | An id in `server_ids` is not a server of this project. The same code and status a run answers for an unknown server. Nothing is saved |
| 409 | `preset_name_taken` | The person has another preset of this task by that name |
| 422 | `validation_error` | A field missing or invalid, or a field the call does not take: `details.field` names it. A 21st preset: `details.field` is `presets` **(builder's choice, not ruled)** |

The checks run in that order: role, task, body, servers, then the preset
itself, its name and the limit **(builder's choice, not ruled)**. An id
below 1 in `server_ids` is `validation_error`, as a run answers it.

### Delete: `DELETE /presets/{preset_id}`

204, or the errors of "Paths". No body.

Saving, replacing or deleting a preset records nothing in the trail: it is
the person's own view and changes nothing in the project, as for favorites.
