# mangest API, emergency stop

This file adds to `docs/api.md` through `docs/api-slice-8.md`, and to
`docs/api-workspace.md`. Everything there still holds. This file
covers the guard and the calls.

A project's **emergency stop** is one switch. While it is on, no run of the
project starts, by any path. It is kept in the database (migration 0041),
so it stays on across a restart, and it reads no policy and no repository.

## What this release does not do

Engaging refuses **new** starts, then non-blockingly asks active local runs
of that project to cancel after the stop commits. `runs_asked_to_stop` lists
only requests accepted by active local run handles; finished, stuck, unknown or
unowned runs are omitted. Accepted emergency-stop cancellations add the exact
run note `Stopped by the project's emergency stop.`; ordinary cancellation,
timeout and shutdown do not. The response does not wait for cancellation, and a
run may remain running if its process cannot be stopped. A nil run service is
safe and reports `[]`.

Connection tests, facts and inventory reads are not refused (ES-e, not
built). There is no command line way to engage (ES-f, not built). Health is
unchanged.

## Paths

Under `/api/projects/{project_id}`:

| Call | Needs | Section |
|---|---|---|
| `POST /emergency-stop` | `operator` or higher **(recommended, not ruled)** | Engage |
| `POST /emergency-stop/release` | `admin` | Release |

The role check comes before the body is read, as for every call. A role
given through a group counts. A viewer who has been handed a task, and so
may start it, still cannot engage: `403 forbidden`, `details.needs`
`operator` **(recommended, not ruled)**. There is no slice-1 path.

## Engage: `POST /emergency-stop`

Body:

```json
{"reason": "Disk filling on web-1, stop everything."}
```

`reason` is optional: the person's own words, trimmed, up to 500
characters, with no control character other than a line break. The body is
a JSON object; `{}` engages with no reason.

```json
{
  "emergency_stop": {
    "engaged_at": "2026-12-19T01:02:03Z",
    "engaged_by": 4,
    "engaged_by_name": "Ana",
    "reason": "Disk filling on web-1, stop everything.",
    "revision": 1
  },
  "runs_asked_to_stop": []
}
```

| Status | Code | When |
|---|---|---|
| 200 | | The stop is on: the reply above |
| 403 | `forbidden` | The caller is a viewer |
| 404 | `project_not_found` | The caller has no role in the project |
| 422 | `validation_error` | `reason` is not text, is longer than 500 characters or holds a control character, or a field the call does not take was sent. `details.field` names it |

From the commit on, no start in the project passes. Engaging when the stop
is already on also answers 200: the first engager, time and reason are
kept, `revision` goes up by one, and the event is recorded again.

## Release: `POST /emergency-stop/release`

Body:

```json
{"reason": "Disk cleaned, web-1 checked.", "revision": 1}
```

- `reason` is required: trimmed, 1 to 500 characters, the same rule as
  engage's. It is kept in the trail.
- `revision` is required: the `revision` the caller last read. A release
  never undoes an engage its sender did not see.

The person who engaged may release alone, when they are an admin.

| Status | Code | When |
|---|---|---|
| 200 | | `{"emergency_stop": null}`. Runs may start again |
| 403 | `forbidden` | The caller is a viewer or an operator; `details.needs` is `admin` |
| 404 | `project_not_found` | The caller has no role in the project |
| 409 | `project_not_stopped` | The stop is already off |
| 409 | `stop_changed` | `revision` is not the stop's revision now: someone engaged again since it was read. The stop stays on. Read the project again |
| 422 | `validation_error` | `reason` missing, empty or too long, `revision` missing or not a whole number, or a field the call does not take. `details.field` names it |

The checks run in that order: the body, then whether the stop is on, then
the revision. Release starts nothing: there is no queue to drain.

## The project object

The project object (`GET /api/projects/{id}`, `GET /api/projects`, and the
replies of `POST /api/projects` and `PATCH /api/projects/{id}`) gains two
fields:

| Field | Type | Meaning |
|---|---|---|
| `emergency_stop` | object or null | `null` while the stop is off. While on: `engaged_at`, `engaged_by` (a user id, `null` when that account no longer exists, and then `engaged_by_name` is `""`), `engaged_by_name`, `reason`, `revision` |
| `emergency_stop_revision` | integer | The stop's revision now, on or off. `0` for a project whose stop was never engaged. A release names it **(builder's choice, not ruled)** |

`GET /api/me` is unchanged.

## Refusals while stopped

Every start path answers `409 project_stopped`, with details
`{engaged_at, engaged_by_name}` and the message: "This project's emergency
stop is on, so nothing was started. Ask an admin of the project to release
it once it is safe."

| Path | Answer and record |
|---|---|
| `POST /runs` (and `/api/runs`) | 409 as above. No run is recorded, and the repository is not synced |
| `POST /tasks/{id}/runs` | 409 as above. No run is recorded, and the repository is not synced |
| `POST /approvals/{id}/approve`, kind `run` | 409 as above, after the checks of who may approve. The request stays `pending`, and the approver's review token stays good: once the stop is released, the same approve succeeds without a new review |
| A schedule's start | No HTTP. A skip is recorded (`task.schedule_skipped`) with `last_skip_reason` "This start was skipped because the project's emergency stop was on." The schedule stays enabled, is not held, asks for no review, and its next start is the next cron time |
| A start caught at the last guard (the stop was engaged while the run was being prepared) | The run is recorded and ends `cancelled`, with no Ansible, message "The project's emergency stop was turned on while this run was being prepared, so nothing ran. Start it again once an admin has released the stop." The answer is 409 `project_stopped` with that message and `details.run_id` |

Still allowed while stopped: a task run that needs approval makes its
request as before (nothing starts; approving it is refused until release);
approving a schedule's request (nothing starts); rejecting and withdrawing
requests; reads, syncs, and editing tasks, servers and schedules.

## Trail

Both events are in `GET /api/projects/{id}/events`, subject the project,
with the acting person as actor. `changes` holds:

| Action | `changes` |
|---|---|
| `project.emergency_stop_engaged` | `reason`: `[null, the reason sent]`; `revision`: `[before, after]` |
| `project.emergency_stop_released` | `reason`: `[null, the reason sent]`; `revision`: `[before, after]` |

Each skipped schedule start also records `task.schedule_skipped`.

## What it is not

- Not a pause of a schedule. Schedules keep their settings.
- Not maintenance mode. Reads, syncs and edits keep working.
- Not a rollback. Nothing that already ran is undone.
- Not a guarantee that a remote host stops mid-task, even once ES-c stops
  running runs: mangest kills only processes on its own machine.
- Not stored in a backup taken before the engage: restoring one loses it.
