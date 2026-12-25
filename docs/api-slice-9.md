# mangest API, slice 9: structured control evidence

This file adds to `docs/api.md` through `docs/api-slice-8.md`. Everything
there still holds. Nothing here replaces an earlier section: `GET /standards`
gains one field (`evidence`) per cell and loses none, and the other five
calls below are new.

This contract follows thirteen design decisions, D1 to D13, approved by the
owner on 2026-12-21; a D number in this file marks the rule that carries one
out. Where they leave a detail open, the smaller choice is taken and marked
**(builder's choice, not ruled)**.

## What evidence is and is not

- **Advisory only (D1).** Evidence, exceptions and framework references
  never start, block, schedule or approve a run, never change a run's status
  or a grid cell's `state`, never feed `canBring` and never change a server.
- **One source of truth (D2).** A control's outcome comes only from the
  findings file written by the check playbook. mangest never parses run
  output, `debug` text or a failure message to decide a control's outcome.
- **No claims or scores (D12).** mangest never says a server meets a
  benchmark as a whole, and never shows a score, percentage or badge. It
  shows counts per outcome on one server only. A framework reference is
  `unverified` until a project admin marks it `reviewed`, and the page says
  so in words.

## The task file

A task file (`docs/api-slice-3.md`) may carry an optional `evidence` block
that declares the controls the check reports (D3):

```yaml
evidence:
  format: mangest.control-evidence/1
  check: cis-check-sign-in
  revision: 1
  controls:
    - {id: ssh-maxauthtries, title: SSH allows 4 tries or fewer}
    - {id: ssh-file-rights-config, title: sshd_config is 0600 root:root or tighter}
```

| Field | Type | Rule |
|---|---|---|
| `format` | string | Required. Must be `mangest.control-evidence/1` |
| `check` | string | Required. Stable check identifier, 1 to 63 bytes, matching `^[a-z0-9][a-z0-9-]{0,62}$` **(builder's choice, not ruled)** |
| `revision` | integer | Required. Whole number greater than or equal to 1 |
| `controls` | list | Required. At least 1 and at most 5,000 entries |
| `controls[].id` | string | Required. Matches `^[a-z0-9][a-z0-9-]{0,62}$`. Unique within `controls` |
| `controls[].title` | string | Required. Plain text, 1 to 120 bytes |

The `evidence` block is part of the task's versioned content, so changing
it makes a new task version. A bad `evidence` block is a task file error,
shown where task file errors are shown today; the task still runs, without
evidence. A task with no `evidence` block behaves as before.

## The findings file

During a run, a check playbook writes one JSON file per server into the
run's artifacts folder:

```text
mangest-evidence/<server name>.json
```

Inside Ansible that path is
`{{ mangest_artifacts_dir }}/mangest-evidence/{{ inventory_hostname }}.json`.

```json
{
  "format": "mangest.control-evidence/1",
  "check": "cis-check-sign-in",
  "revision": 1,
  "host": "web-1",
  "platform": {"distribution": "Ubuntu", "version": "24.04"},
  "controls": [
    {"id": "ssh-maxauthtries", "outcome": "not_met", "observed": "MaxAuthTries is 6", "expected": "4 or fewer"}
  ]
}
```

| Field | Type | Rule |
|---|---|---|
| `format` | string | Must equal `mangest.control-evidence/1` |
| `check` | string | Must equal the task version's `evidence.check` |
| `revision` | integer | Must equal the task version's `evidence.revision` |
| `host` | string | Must equal the server's name in the run |
| `platform` | object | Optional object with `distribution` and `version` strings; encoded JSON at most 300 bytes. Used only to pick which references to show |
| `controls` | list | Each reported control. A catalog control may be omitted; it is shown as `not_reported` |
| `controls[].id` | string | Must exist in the task version's catalog; no duplicates |
| `controls[].outcome` | string | One of `met`, `not_met`, `not_applicable`, `unknown`, `check_failed` |
| `controls[].observed` | string | Plain text, at most 300 bytes, no control characters. Never holds a password, hash, key, token or file content |
| `controls[].expected` | string | Plain text, at most 200 bytes, no control characters |

Unknown keys anywhere in the object or its nested objects are refused. The
playbook is trusted only for what it saw on the server: server id, project,
task, version, commit, time (`observed_at` is the run's `finished_at`),
exceptions and framework references come from mangest.

## When mangest reads it

mangest reads findings files in the run finish path, after the run stops
and its status is saved, while the run's hide list is still in memory. It
runs only for runs of a task whose run version has a catalog, dry or real
(`dry_run` is kept). Custom runs are skipped. Reading evidence never
changes the run's status, server results or grid cell `state` (D9).

For each server of the run, in server id order:

1. Server result is `not_targeted` or `unreachable`: no report is stored;
   any file is ignored.
2. Run was cancelled, timed out, stopped by a restart or ended with
   `ansible_error`: store `status` `rejected`, `reason` `run_incomplete`;
   nothing is read.
3. Open `mangest-evidence/<server name>.json` without following links. If
   absent, store `status` `missing`, `reason` `""`. If it is a symbolic
   link, pipe, folder or other non-regular file, store `status` `rejected`,
   `reason` `not_a_file`.
4. Read up to the evidence size limit plus 1 byte. If over the limit,
   store `status` `rejected`, `reason` `too_large`.
5. Parse as UTF-8, one JSON object, refusing unknown fields and trailing
   data. On failure, store `status` `rejected`, `reason` `not_valid_json`.
6. Check that `format`, `check` and `revision` match the task version's
   catalog, and that `host` equals the server's name in the run. On
   mismatch, store `status` `rejected`, `reason` `does_not_match_task` or
   `wrong_server`.
7. Check every entry in `controls`: `id` is in the catalog, not duplicated,
   `outcome` is one of the five values, `observed` and `expected` are
   within their byte caps and contain no control characters. On failure,
   store `status` `rejected`, `reason` `control_invalid`, with the first
   offending `id` in `detail`.
8. Check every text field against the run's hide list (`docs/api-slice-2.md`,
   "What mangest hides in output"). On any match, store `status` `rejected`,
   `reason` `contains_secret`; nothing from the file is stored, not even
   masked.
9. Otherwise store `status` `accepted`, with one observation per reported
   control in a single transaction, recording the file's SHA-256 and size.

A `failed` server result is still read, because a check fails on purpose
when a setting is not met.

### Report messages

When `report.status` is `accepted`, `report.message` is `""`. Otherwise
`report.message` is the plain sentence below:

| Status / `reason` | `report.message` |
|---|---|
| `none` (no run yet) | This check has not run on this server yet. Run the check to see its findings. |
| `missing` | The check did not write a findings file for this server. Open the run to see whether this check reports single settings on this system. |
| `run_incomplete` | The check did not finish, so its findings were not read. Run the check again, or open the run to see why it stopped. |
| `not_a_file` | The check's findings path was not a regular file, so it was not read. Open the run's artifacts to see what the check wrote. |
| `too_large` | The check's findings file is larger than this mangest accepts (`<limit>` KiB), so its findings are not shown. Ask whoever runs mangest to raise the limit, or open the run's artifacts. |
| `not_valid_json` | The check wrote its findings in a form mangest does not read, so they are not shown. Open the run's artifacts to see what it wrote. |
| `does_not_match_task` | The check's findings did not match this task's control list, so they are not shown. Update the task file or check playbook so they match. |
| `wrong_server` | The check's findings named a different server, so they are not shown. Check the playbook so each server writes its own name. |
| `control_invalid` | The check reported a control mangest could not accept, so its findings are not shown. Open the run's artifacts and check the control list. |
| `contains_secret` | The check's findings held a hidden value, so they were discarded. Change the check so it does not write secrets into findings. |

In `too_large`, `<limit>` is the active `--evidence-max-kib` value, for
example `1024`.

## The size limit

`--evidence-max-kib` sets the largest findings file mangest reads, in KiB
(D13):

- Default: `1024` (1 MiB).
- Lowest: `64`. Highest: `8192`. Must be a whole number.
- Any value outside `64` to `8192`, or not a whole number, stops mangest at
  start (exit code 2) with:
  `mangest: --evidence-max-kib must be a whole number between 64 and 8192.`
- One value applies to the whole mangest; projects cannot raise it.
- Changing it applies to runs that finish after the restart. Reports
  already accepted or rejected stay as they are.

## Paths

Under `/api/projects/{project_id}`:

| Call | Needs | Section |
|---|---|---|
| `GET /standards` | any role in the project | Grid with evidence |
| `GET /standards/{task_id}/servers/{server_id}/controls` | any role in the project | Read controls |
| `POST /tasks/{id}/control-exceptions` | `admin` | Create exception |
| `POST /tasks/{id}/control-exceptions/{exception_id}/revoke` | `admin` | Revoke exception |
| `GET /tasks/{id}/control-exceptions` | any role in the project | List exceptions |
| `PUT /tasks/{id}/control-references/{control_id}` | `admin` | Set references |

The role check runs before the request body is read. A caller with no role
in the project gets `404` (`project_not_found`).

## Grid with evidence: `GET /standards`

Adds one field, `evidence`, to each entry of `cells` in `GET /standards`
(`docs/api-slice-8.md`). `state` and `totals` do not change.

| Field | Type | Meaning |
|---|---|---|
| `evidence` | object or `null` | `null` when the task's current version has no `evidence` catalog; otherwise the object below |
| `evidence.status` | string | `accepted`, `missing`, `rejected` or `none` |
| `evidence.current` | boolean | `true` when the report is current (see "Freshness") |
| `evidence.counts` | object | Seven non-negative integers (all `0` when `status` is not `accepted`): `not_met` (shown `not_met`, excluding `accepted`), `accepted` (`not_met` with an active exception, shown `accepted_exception`), `check_failed` (shown `check_failed`), `unknown` (shown `not_judged`), `not_reported` (catalog controls absent from the report), `not_applicable` (shown `not_applicable`), `met` (shown `meets`) |

Example cell with a catalog:

```json
{
  "task_id": 4, "server_id": 1, "state": "failed", "changes": 0, "untested_steps": 0,
  "run_id": 17, "checked_at": "2026-12-21T06:00:41Z", "dry_run": true, "stale": false,
  "evidence": {"status": "accepted", "current": true,
    "counts": {"not_met": 2, "accepted": 1, "check_failed": 0, "unknown": 1, "not_reported": 0, "not_applicable": 0, "met": 28}}
}
```

## Read controls: `GET /standards/{task_id}/servers/{server_id}/controls`

Returns the report and every control in the task's current catalog, in
catalog order, for one server.

### Reply

| Field | Type | Meaning |
|---|---|---|
| `report` | object | Summary of the report shown |
| `report.status` | string | `accepted`, `missing`, `rejected` or `none` |
| `report.message` | string | Plain sentence from "Report messages", or `""` when `accepted` |
| `report.run_id` | integer or `null` | Run that produced the report, or `null` when `none` |
| `report.task_version` | integer or `null` | Task version the run used, or `null` when `none` |
| `report.commit_hash` | string | Commit hash of the run, or `""` when `none` |
| `report.observed_at` | string or `null` | Run's `finished_at` (RFC 3339 UTC), or `null` when `none` |
| `report.current` | boolean | `true` when the report is current (see "Freshness") |
| `report.earlier` | boolean | `true` when the latest run left no valid report and this reply shows the previous `accepted` report instead |
| `controls` | list | One entry per control in the task's current catalog, in catalog order |

Each entry of `controls`:

| Field | Type | Meaning |
|---|---|---|
| `id` | string | Control id from the catalog |
| `title` | string | Control title from the catalog |
| `outcome` | string or `null` | Stored outcome (`met`, `not_met`, `not_applicable`, `unknown`, `check_failed`), or `null` when not reported |
| `shown` | string | Derived display state (table below) |
| `observed` | string | Observed text from the report, or `""` |
| `expected` | string | Expected text from the report, or `""` |
| `exception` | object or `null` | Active exception for this task, control and server, or `null` |
| `references` | list | Framework references for this control whose `platform` is empty or matches the report's `platform` |

Each entry of `controls[].references`:

| Field | Type | Meaning |
|---|---|---|
| `source` | string | Benchmark name as printed |
| `edition` | string | Benchmark edition or version as printed |
| `profile` | string | Profile name, for example `Level 1 - Server` |
| `reference` | string | Recommendation identifier |
| `status` | string | `unverified` or `reviewed` |
| `limitations` | string | Notes on scope or limits, or `""` |

### Shown outcome mapping

| In file | Stored `outcome` | Active exception | `shown` |
|---|---|---|---|
| Yes | `met` | Yes or no | `meets` |
| Yes | `not_met` | No | `not_met` |
| Yes | `not_met` | Yes | `accepted_exception` |
| Yes | `not_applicable` | Yes or no | `not_applicable` |
| Yes | `unknown` | Yes or no | `not_judged` |
| Yes | `check_failed` | Yes or no | `check_failed` |
| No | `null` | Yes or no | `not_reported` |

An active exception changes only `not_met` to `accepted_exception`. It
never changes `unknown` or `check_failed`.

### Earlier report fallback

When the latest run for the server left a `missing` or `rejected` report,
the reply may carry the previous `accepted` report for that task and server
with `report.earlier: true` and `report.current: false`. The reply never
blends observations from two runs. If there is no previous `accepted`
report, `report` carries the latest run's `missing` or `rejected` status
and `message`, with `report.earlier: false`, and every control has
`outcome: null` and `shown: "not_reported"`.

### Example

```json
{
  "report": {"status": "accepted", "message": "", "run_id": 17, "task_version": 3, "commit_hash": "a1b2c3d4", "observed_at": "2026-12-21T06:00:41Z", "current": true, "earlier": false},
  "controls": [
    {
      "id": "ssh-maxauthtries", "title": "SSH allows 4 tries or fewer",
      "outcome": "not_met", "shown": "not_met",
      "observed": "MaxAuthTries is 6", "expected": "4 or fewer", "exception": null,
      "references": [{"source": "CIS Ubuntu Linux 24.04 LTS Benchmark", "edition": "v1.0.0", "profile": "Level 1 - Server", "reference": "5.1.16", "status": "unverified", "limitations": ""}]
    }
  ]
}
```

### Statuses

| Status | Code | When |
|---|---|---|
| 200 | | Report and controls |
| 404 | `project_not_found` | Caller has no role in the project |
| 404 | `task_not_found` | No such task in this project |
| 404 | `server_not_found` | No such server in this project |
| 409 | `task_has_no_catalog` | Task's current version has no `evidence` block |

## Exception object

Returned by `POST /tasks/{id}/control-exceptions`,
`POST /tasks/{id}/control-exceptions/{exception_id}/revoke`,
`GET /tasks/{id}/control-exceptions`, and in `controls[].exception`.

| Field | Type | Meaning |
|---|---|---|
| `id` | integer | Exception id |
| `control_id` | string | Control id |
| `server_id` | integer | Server id |
| `reason` | string | Why this control is accepted on this server |
| `owner` | object | `{"id": integer, "name": string}` of the responsible member |
| `expires_at` | string | Expiry time (RFC 3339 UTC) |
| `created_at` | string | Creation time (RFC 3339 UTC) |
| `created_by` | object | `{"id": integer, "name": string}` of the admin who created it |
| `state` | string | `active`, `expired` or `revoked` |
| `revoked_at` | string or `null` | Revocation time (RFC 3339 UTC), or `null` |
| `revoked_by` | object or `null` | `{"id": integer, "name": string}` of the admin who revoked it, or `null` |

`revoked_at` and `revoked_by` are additions for the exceptions list page;
the controls panel tolerates them **(builder's choice, not ruled)**.
`state` is `revoked` when `revoked_at` is set, `expired` when `revoked_at`
is `null` and `expires_at` is at or before now, and `active` otherwise.

## Create exception: `POST /tasks/{id}/control-exceptions`

Creates an exception for one control on one server (D4, D6, D7).

### Request body

| Field | Type | Rule |
|---|---|---|
| `control_id` | string | Required. Must be in the task's current catalog |
| `server_id` | integer | Required. Must be a server of this project selected by the task's pins now |
| `reason` | string | Required. 1 to 500 bytes after trimming whitespace |
| `owner_user_id` | integer | Required. Must be a member of this project |
| `expires_at` | string | Required. RFC 3339 timestamp, in the future, at most 365 days ahead |

If an expired exception is still open (unrevoked) for the same task,
control and server, creating the new exception revokes the expired one in
the same transaction. If an active exception already exists for the same
task, control and server, the call fails with `409 exception_already_active`.

### Reply (`201`)

```json
{
  "id": 9, "control_id": "sudo-password", "server_id": 1,
  "reason": "mangest signs in this way.", "owner": {"id": 2, "name": "Dana"},
  "expires_at": "2027-03-01T00:00:00Z", "created_at": "2026-12-21T07:12:00Z",
  "created_by": {"id": 1, "name": "Alex"}, "state": "active",
  "revoked_at": null, "revoked_by": null
}
```

### Statuses

| Status | Code | When |
|---|---|---|
| 201 | | Created exception object |
| 400 | `invalid_json` | Body is not valid JSON |
| 403 | `forbidden` | Caller is not an admin. `details.needs` is `admin` |
| 404 | `project_not_found` | Caller has no role in the project |
| 404 | `task_not_found` | No such task in this project |
| 404 | `server_not_found` | `server_id` is not a server of this project |
| 409 | `task_has_no_catalog` | Task's current version has no `evidence` block |
| 409 | `exception_already_active` | An active exception already exists for this task, control and server |
| 422 | `control_not_in_catalog` | `control_id` is not in the task's current catalog |
| 422 | `server_not_selected` | `server_id` is not selected by the task's pins now |
| 422 | `exception_owner_not_member` | `owner_user_id` is not a member of this project |
| 422 | `exception_expiry_invalid` | `expires_at` is not RFC 3339, not in the future, or more than 365 days ahead |
| 422 | `validation_error` | Missing field, wrong type, unknown field or `reason` outside 1 to 500 bytes |

## Revoke exception: `POST /tasks/{id}/control-exceptions/{exception_id}/revoke`

Revokes an exception. Takes no body (empty or `{}`). Revoking an already
revoked exception returns `200` with the exception object and records
nothing in the trail.

### Reply (`200`)

The exception object, with `state: "revoked"`, `revoked_at` and
`revoked_by` populated.

### Statuses

| Status | Code | When |
|---|---|---|
| 200 | | Revoked exception object |
| 403 | `forbidden` | Caller is not an admin. `details.needs` is `admin` |
| 404 | `project_not_found` | Caller has no role in the project |
| 404 | `task_not_found` | No such task in this project |
| 404 | `control_exception_not_found` | No such exception on this task in this project |
| 422 | `validation_error` | Non-empty body other than `{}` |

## List exceptions: `GET /tasks/{id}/control-exceptions`

Lists all exceptions for the task (`active`, `expired` and `revoked`),
ordered newest first (`created_at` descending, then `id` descending).

### Reply (`200`)

```json
{"exceptions": [{"id": 9, "control_id": "sudo-password", "server_id": 1, "reason": "mangest signs in this way.", "owner": {"id": 2, "name": "Dana"}, "expires_at": "2027-03-01T00:00:00Z", "created_at": "2026-12-21T07:12:00Z", "created_by": {"id": 1, "name": "Alex"}, "state": "active", "revoked_at": null, "revoked_by": null}]}
```

### Statuses

| Status | Code | When |
|---|---|---|
| 200 | | `{"exceptions": [...]}` |
| 404 | `project_not_found` | Caller has no role in the project |
| 404 | `task_not_found` | No such task in this project |

## Set references: `PUT /tasks/{id}/control-references/{control_id}`

Replaces the framework references stored for one control of a task (D10).
Sending `{"references": []}` clears them.

### Request body

| Field | Type | Rule |
|---|---|---|
| `references` | list | Required. May be `[]` |
| `references[].source` | string | Required. 1 to 120 bytes |
| `references[].edition` | string | Required. 1 to 40 bytes |
| `references[].profile` | string | Required. 1 to 60 bytes |
| `references[].reference` | string | Required. 1 to 40 bytes |
| `references[].platform` | string | Optional, default `""`. At most 60 bytes |
| `references[].limitations` | string | Optional, default `""`. At most 500 bytes |
| `references[].status` | string | Optional, default `unverified`. One of `unverified` or `reviewed` |
| `references[].review_note` | string | Optional, default `""`. At most 500 bytes. Required and non-empty when `status` is `reviewed` |

`(source, edition, profile)` must be unique within `references`. When
`status` is `reviewed`, mangest records the caller as `reviewed_by` and
the current UTC time as `reviewed_at`. When `status` is `unverified`,
`reviewed_by` and `reviewed_at` are `null`.

### Reply (`200`)

Returns `{"references": [...]}` with the stored list, each entry carrying
`source`, `edition`, `profile`, `reference`, `platform`, `limitations`,
`status`, `review_note`, `reviewed_by` (`{"id", "name"}` or `null`) and
`reviewed_at` (RFC 3339 UTC or `null`).

```json
{"references": [{"source": "CIS Ubuntu Linux 24.04 LTS Benchmark", "edition": "v1.0.0", "profile": "Level 1 - Server", "reference": "5.1.16", "platform": "Ubuntu 24.04", "limitations": "", "status": "reviewed", "review_note": "Checked against CIS Ubuntu 24.04 LTS v1.0.0 PDF.", "reviewed_by": {"id": 1, "name": "Alex"}, "reviewed_at": "2026-12-21T08:00:00Z"}]}
```

### Statuses

| Status | Code | When |
|---|---|---|
| 200 | | Stored references list |
| 400 | `invalid_json` | Body is not valid JSON |
| 403 | `forbidden` | Caller is not an admin. `details.needs` is `admin` |
| 404 | `project_not_found` | Caller has no role in the project |
| 404 | `task_not_found` | No such task in this project |
| 409 | `task_has_no_catalog` | Task's current version has no `evidence` block |
| 422 | `control_not_in_catalog` | `control_id` is not in the task's current catalog |
| 422 | `validation_error` | Missing field, length limit, duplicate `(source, edition, profile)` or `reviewed` without `review_note` |

## Errors

New error codes added to the earlier tables (`{"error": {"code", "message", "details"}}`):

| Status | Code | Exact `message` |
|---|---|---|
| 404 | `control_exception_not_found` | That exception does not exist on this task. Refresh the page and try again. |
| 409 | `task_has_no_catalog` | This task does not declare a control list, so it has no structured findings. Add an evidence block to its task file first. |
| 409 | `exception_already_active` | This control already has an active exception on this server. Revoke the current exception before creating a new one. |
| 422 | `control_not_in_catalog` | That control is not in this task's current control list. Check the task file and try again. |
| 422 | `exception_expiry_invalid` | The expiry date must be in the future and at most 365 days from now. Pick a valid date and try again. |
| 422 | `server_not_selected` | This task does not apply to that server. Pin the task to a group that includes the server first. |
| 422 | `exception_owner_not_member` | The chosen owner is not a member of this project. Pick a member of this project as the owner. |

Existing error codes that also apply to these calls: `400 invalid_json`,
`403 forbidden` (`details.needs` is `admin`), `404 project_not_found`,
`404 task_not_found`, `404 server_not_found`, `413 body_too_large` and
`422 validation_error` (`details.field` names the field). The role check
runs before the request body is read. A caller with no role in the project
always gets `404 project_not_found`.

## Freshness

A report is `current` (`true`) when all three hold (D8):

1. It comes from the run the grid cell reads (`docs/api-slice-8.md`,
   "Which run a cell reads").
2. That run used the task's current `version`.
3. That run finished at most `stale_after_days` (7) days ago.

Otherwise `current` is `false`.

## The trail

Every write records one event in the same transaction:

| `subject_type` | `action` | Records in `changes` |
|---|---|---|
| `task` | `control_exception.created` | `exception_id`, `control_id`, `server_id`, `owner_user_id`, `expires_at` (as `[null, value]`) |
| `task` | `control_exception.revoked` | `exception_id`, `control_id`, `server_id`, `revoked_at` (as `[null, value]`) |
| `task` | `control_reference.updated` | `control_id`, `count` (`[old, new]`) |

The subject is the task (`subject_id` is the task's id): the trail's table
allows a fixed list of subject types, and a new type would need that
table rebuilt. Replacing an expired exception records two events, the
revoke of the old one and the create of the new one.

No reason text is put in the trail; the exception row holds it.

## Notice: `standard.changed`

**(built for the owner's ruling, not ruled)**

After a finished check run, mangest compares each accepted report with the
newest earlier accepted report for the same project, task and server. When
`not_met`, `check_failed` or `unknown` differs, enabled project webhooks get
one notice for the run. First reports send only when one of those counts is
above zero. Refused or missing reports send nothing and never become the
previous report. Dry runs use the same rule.

The generic body contains exactly the counts summed across changed servers:

```json
{"event":"standard.changed","counts":{"not_met":3,"check_failed":0,"unknown":1},"servers_changed":2,"link":"<public url>/projects/{project_id}/standards/{task_id}"}
```

The `not_met` count includes stored `not_met` outcomes covered by an
exception. An exception does not alter the count. Slack and Teams receive a
single `text` field containing only these numbers and the link. For both
kinds, the headers are `Content-Type: application/json`, `User-Agent`,
`X-Mangest-Event: standard.changed`, `X-Mangest-Delivery`, and the optional
`X-Mangest-Signature-256`, as described in slice 7.

The notice never contains a server name, control id, observed or expected
text, person, secret or framework reference. It never blocks, fails or changes
a run. Exceptions changing without a run send no notice in this slice.

## Not in this slice

- Enforcement: run blocks, approval gates, automatic fixes, continuous
  correction or feeding evidence into `canBring`.
- Framework views and exports for NIST CSF, SP 800-53, ISO/IEC 27001 or
  PCI DSS.
- Group applicability and group-scoped exceptions.
- Other CIS checks, AlmaLinux support, turning old runs' output into
  observations, trends or charts, webhooks on findings, and mapping files
  in a repository.

## Open points

- `evidence.check` pattern `^[a-z0-9][a-z0-9-]{0,62}$` matches
  `controls[].id` **(builder's choice, not ruled)**.
- `revoked_at` and `revoked_by` are included on the exception object for
  the list page; the controls panel ignores extra fields
  **(builder's choice, not ruled)**.
- `control_exception_not_found` is the `404` code for revoking an unknown
  exception id **(builder's choice, not ruled)**.
- `PUT /tasks/{id}/control-references/{control_id}` returns `{"references": [...]}`
  with the full stored fields including `reviewed_by` and `reviewed_at`
  **(builder's choice, not ruled)**.
- `report.message` carries a plain sentence when `report.status` is `none`
  as well as `missing` and `rejected` **(builder's choice, not ruled)**.
