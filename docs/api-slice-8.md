# mangest API, slice 8: standards, server facts and the overview

This file adds to `docs/api.md` through `docs/api-slice-7.md`. Everything
there still holds. Nothing here replaces an earlier section: every call and
field below is new, and no existing response field changes.

Each feature is additive. Where a choice was open, the
smaller one was taken and is marked **(builder's choice, not ruled)**.

## Standards

A **standard** is a task an admin has marked "servers should always meet
this". The task's pins (`docs/api-slice-6.md`) say which servers it
applies to. Whether a server meets it is read from the runs mangest
already keeps: a dry run that would change nothing means the server meets
it. Nothing new is stored about results.

### Paths

Under `/api/projects/{project_id}`:

| Call | Needs | Section |
|---|---|---|
| `PUT /tasks/{id}/standard` | `admin` | Mark |
| `GET /standards` | any role in the project | Read |

The role check comes before the body is read, as for every call.

### The task object

**Adds** one field to the task object of `docs/api-slice-3.md`, in every
answer that carries a task:

| Field | Type | Meaning |
|---|---|---|
| `standard` | boolean | `true` when an admin marked the task as a standard |

The mark is kept beside the task, not in its version: marking or
unmarking does not make a new version, does not change `version`, and
does not need a new approval of a run or a schedule (D2, D11). A task file
cannot set it, and a sync leaves it as it is. A copy of a task
(`POST /tasks/{id}/copy`) is not a standard **(builder's choice, not
ruled)**.

### Mark: `PUT /tasks/{id}/standard`

Body:

```json
{"standard": true}
```

`standard` is required and is `true` or `false`.

| Status | Code | When |
|---|---|---|
| 200 | | The task object, with `standard` as sent |
| 403 | `forbidden` | The caller is not an admin of the project. `details.needs` is `admin` |
| 404 | `task_not_found` | No such task in this project |
| 409 | `task_archived` | `standard` `true` on an archived task. Unmarking an archived task is allowed |
| 422 | `standard_needs_pins` | `standard` `true` on a task with no pins. Message: "A standard needs pinned server groups, which say which servers it applies to. Pin the task to a server group first, then mark it." |
| 422 | `validation_error` | `standard` missing or not a boolean. `details.field` is `standard` |

Sending the value the task already has answers 200 and records nothing, so
a retry is harmless. A change is recorded in the trail:

| `subject_type` | `action` | `changes` |
|---|---|---|
| `task` | `task.standard_updated` | `standard`: `[old, new]` |

Clearing a standard's pins later (`PUT /tasks/{id}/pins` with `[]`) is
still allowed, as before: the task stays a standard that selects no
server, and the read below shows it with no cells **(builder's choice, not
ruled)**. Unmarking needs no pins.

### Read: `GET /standards`

```json
{
  "stale_after_days": 7,
  "standards": [
    {
      "task_id": 4,
      "name": "Security updates",
      "summary": "Installs pending security updates.",
      "version": 3,
      "changes_servers": true,
      "may_run": true,
      "pins": [{"environment_id": 1, "environment_name": "Production", "group_name": "web"}],
      "server_ids": [1, 2],
      "totals": {"meets": 1, "differs": 1, "failed": 0, "unreachable": 0, "not_checked": 0, "stale": 0}
    }
  ],
  "servers": [
    {
      "id": 1,
      "name": "web-1",
      "environment": {"id": 1, "name": "Production", "protected": true},
      "totals": {"meets": 0, "differs": 1, "failed": 0, "unreachable": 0, "not_checked": 0, "stale": 0}
    }
  ],
  "cells": [
    {
      "task_id": 4,
      "server_id": 1,
      "state": "differs",
      "changes": 3,
      "untested_steps": 2,
      "run_id": 17,
      "checked_at": "2026-12-13T06:00:41Z",
      "dry_run": true,
      "stale": false
    },
    {
      "task_id": 4,
      "server_id": 2,
      "state": "not_checked",
      "changes": 0,
      "untested_steps": 0,
      "run_id": null,
      "checked_at": null,
      "dry_run": null,
      "stale": false
    }
  ]
}
```

- `standards`: every task of the project marked `standard` and not
  archived, ordered by `name`, then `task_id`. `may_run` is the task
  object's `may_run` for the caller. `server_ids` are the task's
  `pinned_server_ids`: the servers in the inventory that its pins select,
  ordered by id.
- `servers`: every server at least one standard selects, ordered by
  `name`, then `id`. A server that leaves every standard's pins, or leaves
  the inventory, leaves the answer.
- `cells`: one per standard and per server it selects, ordered as
  `standards`, then by the server's place in `servers`. A server a
  standard does not select has no cell for it.
- `totals`: how many of the standard's (or server's) cells are in each
  state, and `stale`: how many are stale, whatever their state.

The grid is read with three queries (the standards, their pins, and every
cell with its server and run), however many servers and standards there
are; `may_run` is then asked once per standard, not per cell. There are no
query parameters: the page filters.

#### Which run a cell reads

A cell reads the **latest finished run of that task that targeted that
server**: the run with the highest `id` among the project's runs with
`task_id` the standard's task, whose `status` is not `running`, that has
the server among its servers, and that targeted it. A run did **not**
target a server when its result for the server is `not_targeted` and the
run ended `succeeded` or with `reason` `no_servers_targeted`: the
playbook's hosts did not include the server, so the run did not check
it. Runs of the playbook that are not runs of the task (a custom run) do
not count. No such run: `not_checked`.

#### State

From the run and its result for the server (`docs/api-slice-2.md`,
"Run object"):

| `state` | When |
|---|---|
| `meets` | The result is `ok` (dry run or not); or the result is `changed` and the run was not a dry run. In both, the run ended `succeeded`, or `failed` with `reason` `server_failed` (another server failed) |
| `differs` | A dry run whose result is `changed`, under the same condition on how the run ended. `changes` is the server's `changed` count |
| `failed` | The result is `failed` or `stopped`; or the run was cancelled, timed out, stopped by a restart or ended with `reason` `ansible_error`, whatever the result. A check that did not finish never reads as `meets` |
| `unreachable` | The result is `unreachable` |
| `not_checked` | No run, as above |

The other fields:

| Field | Meaning |
|---|---|
| `changes` | The server's `changed` count in that run: what a dry run would change, or what a real run changed. `0` when `not_checked` |
| `untested_steps` | For a dry run, the server's `skipped` count: steps the dry run did not try, so it cannot say whether they would change anything. `0` for a run that was not a dry run, and when `not_checked` |
| `run_id`, `checked_at`, `dry_run` | The run's id, its `finished_at`, and whether it was a dry run. `null` when `not_checked` |
| `stale` | `true` when the task has a newer version than the run used, or when the run finished more than `stale_after_days` (7) days ago. `false` when `not_checked`. A stale cell keeps its `state`: the page says both |

A dry run cannot test every step: a step that needs an earlier step's
change is skipped or guessed. So `meets` means "the last check found
nothing to change", not a proof.

### Checking and bringing to standard

There is no new way to start a run. "Check now", "Check all", "Bring to
standard" and "Bring all that differ to standard" on the page are the
existing `POST /tasks/{id}/runs` of `docs/api-slice-3.md`:

```json
{"values": {}, "server_ids": [1, 2], "dry_run": true, "show_diff": false, "confirm_protected": false, "use_last_commit": false}
```

`dry_run` is `true` for a check and `false` to bring to standard.
`values` is `{}`, so each field takes its default. `confirm_protected` is
`true` only when the person ticked the confirmation the run page shows for
a protected environment. Every rule of that call applies unchanged and
answers in its own words: `task_forbidden`, `environment_forbidden`,
`confirmation_needed`, `approval_required` (D11, D12), `host_key_untrusted`
(D13), `server_busy`, `validation_error` for a required field with no
default, and the rest.

Keeping a standard fresh is a schedule (`docs/api-slice-7.md`): the page
links to the schedule form of the task, filled with a daily start at
06:00, dry run on.

### Not in this slice

Scoring, percentages over time, charts, a webhook event, standards across
projects, and any table of results.

## Server facts

What is on each server, read with Ansible's `setup` module and kept as a
short allow-list. Nothing else `setup` returns is kept, logged or
answered: it returns the server's environment variables, which can hold
secrets.

### Paths

Under `/api/projects/{project_id}`:

| Call | Needs | Section |
|---|---|---|
| `POST /servers/{id}/facts` | `operator` | Read now |

The role check comes before anything else, as for every call. There is no
slice-1 path (`/api/servers/{id}/facts`) for it.

### The server object

**Adds** one field to the server object of `docs/api.md` and
`docs/api-slice-2.md`, in every answer that carries a server:

| Field | Type | Meaning |
|---|---|---|
| `facts` | object or `null` | What mangest last read from the server. `null` when it never read them, or lost them (below) |

```json
"facts": {
  "collected_at": "2026-12-13T06:00:41Z",
  "system": "Ubuntu",
  "system_version": "22.04",
  "family": "Debian",
  "kernel": "5.15.0-91-generic",
  "architecture": "x86_64",
  "cpus": 4,
  "memory_mb": 7951,
  "root_disk": {"size_bytes": 52521566208, "used_bytes": 32038170624, "used_percent": 62},
  "up_since": "2026-12-01T03:12:09Z",
  "python_version": "3.10.12",
  "package_manager": "apt",
  "virtualization": "kvm",
  "time_zone": "WIB",
  "utc_offset": "+0700"
}
```

| Field | From `setup` | Meaning |
|---|---|---|
| `collected_at` | | When mangest read them, UTC, whole seconds |
| `system`, `system_version` | `ansible_distribution`, `ansible_distribution_version` | The system's name and version |
| `family` | `ansible_os_family` | `Debian`, `RedHat`, … |
| `kernel` | `ansible_kernel` | The kernel's release |
| `architecture` | `ansible_architecture` | `x86_64`, `aarch64`, … |
| `cpus` | `ansible_processor_vcpus` | How many CPUs the system sees |
| `memory_mb` | `ansible_memtotal_mb` | Memory in total, in MiB |
| `root_disk` | the entry of `ansible_mounts` whose `mount` is `/`: `size_total`, `size_available` | The root file system: `size_bytes`, `used_bytes` (size less available), and `used_percent`, a whole number rounded up, as `df` does. `null` when `setup` reports no `/` (a Mac reports no mounts) |
| `up_since` | `ansible_uptime_seconds` | `collected_at` less the uptime, UTC, whole seconds |
| `python_version` | `ansible_python_version` | The Python Ansible used on the server |
| `package_manager` | `ansible_pkg_mgr` | `apt`, `dnf`, … |
| `virtualization` | `ansible_virtualization_type` | `kvm`, `docker`, …; `""` on a machine that is not virtual or does not say |
| `time_zone`, `utc_offset` | `ansible_date_time.tz`, `ansible_date_time.tz_offset` | The server's time zone as it names it, and its offset |

A text fact `setup` did not give, or gave as something other than text, is
`""`; a number it did not give, or gave as something other than a whole
number or the text of one, is `null`; `up_since` is `null` without an
uptime. Each text is cut to 200 bytes. **(builder's choice, not ruled)**

Facts read more than **7 days** ago are old: a client says so beside them.
A root disk at or over **85 %** used is said in words. Neither is a field.

**Never kept**: the environment (`ansible_env`), users, addresses of this
or other machines, mount options and devices, and anything else not in the
table above. mangest asks `setup` for these facts only
(`gather_subset=!all,!min,hardware,virtual,distribution,pkg_mgr,python,date_time,platform`,
and a `filter` of the keys above), and still reads only those keys of what
comes back, so a `setup` that sends more does not get it kept.

The facts are one JSON column on the server, `facts_json` (migration
0030). There is no history: reading them again replaces them.

### Read now: `POST /servers/{id}/facts`

No body, or `{}`. Reads the facts through the same launcher, environment,
credentials and host key a connection test uses (`POST /servers/{id}/test`;
for a server from a followed file, the file itself, as a test does).
`setup` runs without sudo.

| Status | Code | When |
|---|---|---|
| 200 | | The server object, with the fresh `facts` |
| 403 | `forbidden` | The caller is a viewer. `details.needs` is `operator` |
| 403 | `environment_forbidden` | The server is in a protected environment the caller may not run in, as for a test |
| 404 | `server_not_found` | No such server in this project |
| 409 | `host_key_untrusted` | An ssh server whose host key is not confirmed (D13). Nothing ran. `details.servers` names it. Message: "The host key of web-1 is not confirmed, so mangest did not read its facts. Confirm the key on the Servers page, then try again." |
| 409 | `server_busy` | The server is in a running run. Nothing ran. `details.servers` is `[{"id", "name", "run_id"}]`. Message: "web-1 is in run 12, so mangest did not read its facts now. Try again when the run has finished." |
| 502 | `facts_failed` | Ansible ran but did not bring the facts back: the server could not be reached, refused the login, timed out, or `setup` failed. The message says which in plain words; Ansible's own text is not given, since it can quote the server's environment. The facts kept before stay as they were |
| 503 | `tool_missing` | Ansible is not installed |

A server changed while its facts were read (its address, port, user, key,
credentials or sudo setting) gets nothing written; the answer is the server
as it is now, as for a test. Reading facts records nothing in the trail:
it changes nothing on the server or in mangest's settings
**(builder's choice, not ruled)**.

### After a connection test

When a connection test ends with `status` `ready`, mangest reads the facts
in the same call, once the test is saved: `POST /servers/{id}/test`, the
test of a new local server, and the tests mangest runs itself after reading
an inventory file. The test's answer then carries them. A server in a
running run is not read. A read that fails there changes nothing and does
not fail the test **(builder's choice, not ruled)**.

### Lost with the host key

A server whose address, port or connection changes loses its facts in the
same transaction, at the same place it loses its host key
(`docs/api-slice-7.md`, "Host keys"): a change by hand
(`PATCH /servers/{id}`) or by a sync of its inventory file. `facts` is then
`null` until they are read again. A change of name, groups, environment,
user or key keeps them.

### Not in this slice

Package lists, pending-update counts, a history of facts, charts, search
or filters across facts on the server (the page filters by system itself).

## Overview

Added on 2026-12-13. **No call and no field is added.** The
page at `/projects/{id}` (the Overview, first in the menu) reads seven calls
that already exist, each with the person's own role, so a viewer reads what
a viewer may read:

| Call | For |
|---|---|
| `GET /approvals?status=pending` | Requests with `may_decide` `true` |
| `GET /runs?since=<24 hours ago>&limit=500` | Runs with `status` `failed` or `timed_out` |
| `GET /runs?limit=8` | "Lately" |
| `GET /schedules` | Schedules paused, refused or waiting for approval; "Coming up" from `next_runs` |
| `GET /servers` | `status` `unreachable`; a host key not confirmed; `facts.root_disk.used_percent` at or over 85 |
| `GET /webhooks` | A webhook that is on and whose newest attempt has an `error` |
| `GET /standards` | Cells with `state` `differs` |

A call that fails leaves the rest of the page as it is. The runs list was
already documented with `task_name` (`docs/api-slice-3.md`, "Run object").

### Standards page: review is not enforcement

Marking a task does not schedule a run, block other work or authorize a fix.
“Needs review” includes any server with a non-`meets` cell, an old check,
untested steps or a successful real change awaiting another check. A missing
cell is outside the task's scope. This filter does not evaluate individual
controls inside a task report.

Bring to standard previews the target list for a real run of the same task.
The page offers it only for a runnable task declared to change servers and
pinned servers with a non-stale `differs` dry run. Untested steps are disclosed
before confirmation. The API's existing permissions and approvals still apply.
A successful run is not proof of framework compliance.
