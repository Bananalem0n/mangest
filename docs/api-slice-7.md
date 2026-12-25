# mangest API, slice 7: schedules, two-person approval, webhooks

This file adds to `docs/api.md` through `docs/api-slice-6.md`. Everything
there still holds, except where a section below says **Replaces**.

It is the contract for three features that were built before they had one:
schedules, two-person approval and outgoing webhooks, plus the
`require_approval` switch on environments. It says how they behave after the
owner's rulings. What the rulings changed in the first build is listed at
the end, in "What this contract changed". An F number marks a finding of
the reviews of that build.

## Rulings this contract follows

| # | Ruling | Date |
|---|---|---|
| Q3 | A schedule runs as the person who made it. Their rights are checked again at every start; if they lost them, the schedule pauses and says why. Nobody runs as "mangest" | slice 6 |
| Q4 | A start missed while mangest was down runs once at the next start if it is less than one period late; otherwise it is skipped and the skip is recorded | slice 6 |
| Q5 | A run that changes servers in a protected environment needs a second person when the setting asks for it. The approver must be another admin, or an operator with `may_run_protected` | slice 6 |
| Q6 | The only network send is an outgoing webhook to a URL the admin sets (`http://` or `https://`, no embedded credentials). It carries no output, only the run's link and result | slice 6 |
| D1 | A custom run (`POST …/runs`) that is not a dry run and touches a server in a `require_approval` environment is refused with `approval_required`, the same as a task run | 2026-12-12 |
| D2 | A schedule whose servers are in a `require_approval` environment needs a second person's approval once, covering its servers and values. Any later edit needs approval again. Its starts then run without a per-start approval | 2026-12-12 |
| D3 | A pending approval expires 24 hours after it was requested | 2026-12-12 |
| D4 | A webhook carries only the run's link (from `--public-url`) and its result: no message, no servers, no output | 2026-12-12 |
| D6 | When mangest holds a schedule because its task changed, the request is asked by the person who saved the task's current version; by the person the schedule runs as only when that person is unknown or nothing was edited. ~~The person who edited a task can never approve their own edit~~: **who may approve is replaced by D12** | 2026-12-12 |
| D7 | In a `require_approval` environment `changes_servers` `false` exempts nothing: every run there ~~that is not a dry run~~ needs approval, however the flag was set (dry runs included since D11) | 2026-12-12 |
| D8 | **Replaced by D11.** ~~A dry run into a `require_approval` environment needs approval when the repository copy can turn dry-run mode off. Other dry runs stay free. A best effort~~ | 2026-12-12 |
| D9 | Playbook content is governed by the git host (protected branch, review), not by mangest. The approval carries the commit mangest had when the request was made and the page shows it; no commit is pinned | 2026-12-12 |
| D10 | The rule guards against operators and mistakes, not against an admin. A notice goes out when `require_approval` is switched off or a server leaves such an environment | 2026-12-12 |
| D11 | **Replaces D8.** Every dry run into a `require_approval` environment needs approval, like a real run. No scan of the repository decides anything. A custom dry run there is refused (`409 approval_required`, no request); a task dry run makes a request; a dry-run schedule is approved when saved and again on any edit (D2) | 2026-12-12 (evening) |
| D12 | **Replaces D6's rule on who may approve.** A request is refused (`409 self_approval_forbidden`) to an approver who asked for it, or who saved the task version it is for (`task_versions.saved_by`), for a run's request and a schedule's alike. No third person is ever needed: when two people edited, the later saver owns the version and the earlier editor may approve it | 2026-12-12 (evening) |
| D13 | Host keys (section "Host keys"). (1) Strict everywhere, for every environment: no key is accepted on first sight, by a run, a test, a sync or a scan. (2) A scan only looks; confirming is a second call that names the fingerprint. (3) A confirmed key belongs to one server at one address and port; if either changes, by hand or through the repository, the confirmation is gone. (4) A changed key is refused until an admin confirms the new one, having been shown the old and the new. (5) Servers used before this change are not confirmed by the upgrade: they are shown as "seen before" with the key mangest had, and an admin confirms each | 2026-12-13 |
| D14 | **Changes D13 in one place.** A server, or a git host, whose confirmed key changed is marked `changed` and nothing runs on it until a person decides. The person no longer types a fingerprint to decide: the page shows the key the server sends now, with the old one and who confirmed it when, and the person accepts the new one or keeps the old. The call still names the fingerprint the page showed. The rest of D13 stands: nothing is accepted without a person, strict everywhere (section "Host keys", "A changed key") | 2026-12-13 |

Where no ruling covers a point, this file gives its recommendation and
marks it **(recommended, not ruled)**. The owner may overrule any of them;
until then they are the contract.

## Not in this slice

- Notices in the page (the bell). Webhooks are the only notice.
- A webhook when an approval is waiting. Today the second person has to
  look at `GET …/approvals`.
- Starting a run from outside mangest. A webhook only goes out.
- Email or chat beyond what a Slack or Teams incoming webhook takes.
- The web page is not described here. It uses these calls and adds none.

## Paths

Every call in this file is under `/api/projects/{project_id}`. A schedule,
webhook or approval asked for under the wrong project answers its own
`…_not_found`, the same as one that does not exist.

These 18 calls, plus the environment fields below:

| Call | Section |
|---|---|
| `GET /schedules` | Schedules |
| `GET /tasks/{id}/schedules` | Schedules |
| `POST /tasks/{id}/schedules` | Schedules |
| `PATCH /schedules/{id}` | Schedules |
| `DELETE /schedules/{id}` | Schedules |
| `GET /webhooks` | Webhooks |
| `POST /webhooks` | Webhooks |
| `PATCH /webhooks/{id}` | Webhooks |
| `DELETE /webhooks/{id}` | Webhooks |
| `GET /approvals` | Approvals |
| `POST /approvals/{id}/approve` | Approvals |
| `POST /approvals/{id}/reject` | Approvals |
| `POST /servers/{id}/host-key-probe` | Host keys |
| `POST /servers/{id}/trust-host-key` | Host keys |
| `POST /repositories/{id}/host-key-probe` | Host keys, "The repository's git host" |
| `POST /repositories/{id}/trust-host-key` | Host keys, "The repository's git host" |
| `POST /repositories/host-key-probe` | Host keys, "The repository's git host" |
| `POST /repositories/trust-host-key` | Host keys, "The repository's git host" |

## Errors

Added to the earlier tables:

| Status | Code | When |
|---|---|---|
| 403 | `forbidden` | Also: a viewer approves or rejects a request that is not their own. `details.needs` is `operator` |
| 404 | `schedule_not_found`, `webhook_not_found`, `approval_not_found` | No such record in this project |
| 409 | `approval_required` | The run needs a second person's approval. `details.approval_id` is the request made for it, or `null` when none was made (a custom run). `details.environments` lists the environments' names. For a dry run (D11), `details.dry_run` is `true`. There is no `details.detail` any more: no scan decides (D11 replaces D8) |
| 409 | `approval_not_pending` | Approve or reject on a request that is no longer `pending`. `details.status` is its status now, `expired` included |
| 409 | `self_approval_forbidden` | The approver asked for the request, or saved the task version it is for (D12; "Who may approve"). The message says, in plain words, that someone else has to approve it, and that when the asker and the saver are the only two people who could, the person who saved the version should start the run themselves so the other can approve it |
| 409 | `task_changed` | Also: approving a request whose task has a newer version than the one asked for. `details.version` is the task's version now. Nothing starts |
| 409 | `requester_forbidden` | Approving a request whose asker may no longer run the task on those servers. Nothing starts and the request stays `pending` **(recommended, not ruled)** |
| 409 | `host_key_untrusted` | A run, or a connection test, names a server whose host key is not confirmed for its present address and port. `details.servers` is `[{"id", "name"}]`, every such server, in the order chosen. The message says to confirm the key on the Servers page. Nothing starts and no run is recorded (section "Host keys"). Also: a connect, a sync, or the sync a run does, of a repository whose git host's key is not confirmed; then `details.servers` is `[]` and `details.git_host` and `details.repository` say which ("The repository's git host") |
| 409 | `host_key_changed` | A run, or a connection test, names a server whose confirmed key changed and nobody has decided yet (D14). `details.servers` is `[{"id", "name"}]`, the servers whose key changed. The message says the key changed and to look at it on the Servers page. Nothing starts and no run is recorded. When a run names servers whose key changed and others that are not confirmed, this code wins and names only the first kind. Also for a repository whose git host's key changed, with `details.servers` `[]`, `details.git_host` and `details.repository`, as for `host_key_untrusted` (section "Host keys", "A changed key") |
| 409 | `host_key_mismatch` | Confirming a fingerprint the server did not send when mangest scanned it again. `details.expected` is the fingerprint sent; `details.actual` lists the fingerprints the server sent. Nothing is written |
| 422 | `validation_error` | Also for the fields in this file. `details.field` names it |

A refused call changes nothing, unless its row says otherwise.

## Who may call what

| Needs | Calls |
|---|---|
| Any role in the project | `GET /schedules`, `GET /tasks/{id}/schedules`, `GET /webhooks`, `GET /approvals` |
| `admin` | `POST /tasks/{id}/schedules`, `PATCH /schedules/{id}`, `DELETE /schedules/{id}`, `POST /webhooks`, `PATCH /webhooks/{id}`, `DELETE /webhooks/{id}`, `POST /webhooks/{id}/test`, `POST /servers/{id}/host-key-probe`, `POST /servers/{id}/trust-host-key`, the four git host calls (`POST /repositories/{id}/host-key-probe`, `POST /repositories/{id}/trust-host-key`, `POST /repositories/host-key-probe`, `POST /repositories/trust-host-key`), and `require_approval` on an environment |
| `operator` or `admin`, not the asker nor the saver of the version, as in "Who may approve" | `POST /approvals/{id}/approve` |
| The asker, whatever their role; otherwise as for approve, and an admin always | `POST /approvals/{id}/reject` |

The role check comes before the body is read, so a viewer who sends a bad
body to an admin call gets `forbidden`, not `validation_error`.

## Environments: `require_approval`

**Replaces** the slice-2 environment object by adding one field:

```json
{"id": 4, "name": "Production", "protected": true, "require_approval": true, "position": 0}
```

| Field | Rule |
|---|---|
| `require_approval` | Boolean, always present, default `false`. When `true`, a run that changes servers in this environment needs a second person (section "Which runs need approval") |

- `POST …/environments` takes it as an optional field.
- `PATCH …/environments/{id}` takes it with any of `name`, `protected`,
  `position`.
- Only a protected environment can require approval: `require_approval`
  `true` with `protected` `false` (sent or stored) is a `validation_error`
  on `require_approval`.
- `protected` `false` turns `require_approval` off in the same call.
- The change is recorded in `environment.updated` as
  `"require_approval": [false, true]`.
- Turning it off does not touch requests already made: they can still be
  approved, rejected or left to expire **(recommended, not ruled)**.
- Turning it on applies to the next start of every schedule on those
  servers (section "Each start").
- Turning it off, or a server leaving such an environment, sends a notice
  to the project's webhooks (D10; section "Limits of the rule").

## Which runs need approval

A run needs a second person's approval when at least one chosen server is,
when the run is asked for, in an environment with `require_approval`
`true`. A dry run needs it too (D11, below).

`changes_servers` plays no part in it (D7, 2026-12-12). A task with
`changes_servers` `false` needs approval there like any other, whether the
flag was set by `PATCH …/tasks/{id}` or by a task file. Outside a
`require_approval` environment the flag still decides whether a run needs
`confirm_protected` (slice 3).

### A dry run

D11, 2026-12-12 (evening), **replaces** D8. A dry run asks Ansible to
change nothing, but a playbook can overrule that (a step marked to run for
real, a lookup that runs a command on the mangest machine, a module that
ignores dry-run mode), and no scan of the repository can tell for sure. So
every dry run into a `require_approval` environment needs approval, as a
real run does. mangest no longer reads the repository to decide; nothing
of the old D8 scan decides anything.

How each way of starting a run meets it:

| Started by | What happens |
|---|---|
| `POST …/tasks/{id}/runs` | Request made, `409 approval_required`, for a dry run as for a real one (section "A task run") |
| `POST …/runs`, the custom run | Refused, `409 approval_required`, no request made, for a dry run as for a real one (D1, D11; section "A custom run") |
| A schedule | The schedule is approved once, when saved, and again on any edit; its starts need none (D2; section "Schedules"). A dry-run schedule is treated as a real one (D11) |
| Approving a request | Starts the run that was asked for. It is not checked for approval again |

There is no other way to start a run that changes servers (slice-6 Global
constraint 2: one path to Ansible).

### A task run

**Replaces** step 5 of slice 3's "Run a task" by adding one check at the
end of it. After every check of the run has passed, `confirmation_needed`
included (a run needing approval that is not a dry run also needs
`confirm_protected` `true`, whatever `changes_servers` says, D7):

- mangest records an approval request holding the task, its version, the
  servers, the values, `dry_run`, `show_diff` and `use_last_commit`, and
  the repository's commit (D9);
- answers `409 approval_required` with `details.approval_id` and
  `details.environments`, and starts nothing.

A dry run makes its request the same way and at the same step, before
anything is synced (D11): the request has `dry_run` `true`, and the answer
adds `details.dry_run` `true`. It does not need `confirm_protected`
**(not ruled; the smaller change, kept from D8: the request is the stop,
and a dry run never needed the tick)**.

When the same person already has a `pending` request for the same task
version, servers, values, `show_diff` and `use_last_commit`, no second
request is made: the answer names the one that exists **(recommended, not
ruled)**. A retry or a double click then never makes two requests.

### A custom run

**Replaces** slice 2's "Start a run" order for `POST …/runs` by adding,
after step 5 (`confirmation_needed`):

5a. If the run needs approval, it is refused with `409 approval_required`
    (D1). `details.approval_id` is `null`: no request is made, because a
    custom run has no task version for the approval to pin (F8). The
    message says to save the playbook as a task and run the task
    **(recommended, not ruled: whether a request is made)**.

A dry run of the same playbook on the same servers is refused the same way
(D11, 2026-12-12, evening): `409 approval_required` with
`details.approval_id` `null` and `details.dry_run` `true`, and no request
is made. The message says, in plain words, that a dry run there needs a
second person too, and to save the playbook as a task and run the task.
Nothing is recorded and nothing is written to a server.

## Limits of the rule

### What the approver approves (D9)

D9, 2026-12-12. Two-person approval covers what mangest holds: the task's
version, the servers, the values and the switches. What a playbook does is
governed by the git host the repository lives on (a protected branch,
review of each change), not by mangest. A run reads the playbook at the
commit synced when it starts, so a push between the request and the run,
or between two starts of an approved schedule, changes what runs, with no
new request.

The approval object carries `commit`, the commit mangest had for the
repository when the request was made, and the page shows it to the
approver. No commit is pinned: the run may use a later one.

### Against whom the rule holds (D10)

D10, 2026-12-12. The rule guards against operators and against mistakes,
not against an admin. An admin may switch `require_approval` off, move a
server to another environment (`PATCH …/servers/{id}`, or the environment
of a followed inventory file) or delete it, and then run without a second
person. Settings → General says so in plain words.

Each of these leaves its event in the trail (`environment.updated` with
`"require_approval": [true, false]`, `server.updated` with
`environment_id`, `server.removed`, `inventory_source.updated` or
`inventory_source.unfollowed`), and sends
a notice to every enabled webhook of the project, whatever its result
switches and `protected_only` say (section "Notices"). The notice goes out
for:

- `approval.switched_off`: an environment's `require_approval` went from
  `true` to `false` (sent `false`, or `protected` `false`);
- `approval.server_left`: a server that was in an environment with
  `require_approval` `true` is now in another environment, or is gone, or
  is no longer in its followed inventory file (`in_inventory` went from
  `true` to `false`). The last one is found after every read of an
  inventory file: a person's `POST …/repositories/{id}/sync`, reading a
  file again, and the sync a run or a schedule's start makes itself
  (finding F6 of the second review, 2026-12-12). A push
  that drops a host from a followed file is D9 territory (the git host
  governs it), so the notice is how it is seen.

## Approvals

### Approval object

```json
{
  "id": 7,
  "project_id": 1,
  "kind": "run",
  "task_id": 3,
  "task_name": "Restart the web tier",
  "task_version": 4,
  "current_task_version": 4,
  "schedule_id": null,
  "schedule_name": "",
  "server_ids": [1, 2],
  "server_names": ["web-1", "web-2"],
  "values": {"service": "nginx"},
  "dry_run": false,
  "show_diff": false,
  "use_last_commit": false,
  "commit": "9f2c4e1a7b3d5f60812c4e6a8b0d2f4a6c8e0b2d",
  "status": "pending",
  "requested_by": 2,
  "requester_name": "Sari Dewi",
  "created_at": "2026-12-12T02:00:00Z",
  "expires_at": "2026-12-13T02:00:00Z",
  "decided_by": null,
  "decider_name": "",
  "decided_at": null,
  "note": "",
  "run_id": null,
  "may_decide": true
}
```

| Field | Rule |
|---|---|
| `kind` | `run` for a task run, `schedule` for a schedule (D2) |
| `task_version` | The version the person asked to run. The approver approves this version and no other (F8) |
| `current_task_version` | The task's version now, so the page can say the task changed since |
| `schedule_id`, `schedule_name` | The schedule for `kind` `schedule`; `null` and `""` for `run` |
| `server_ids`, `values`, `dry_run`, `show_diff`, `use_last_commit` | What was asked, as it was asked. For a schedule, as the schedule held them when the request was made. `values` holds credential ids, never a secret |
| `server_names` | Names now; `#<id>` for a server that is gone |
| `commit` | The commit mangest had for the task's repository when the request was made: the last one synced, for a dry run as for a real one (D11). `""` for a request made before mangest kept it (migration 0026). Shown to the approver; the run is not pinned to it and may use a later commit (D9, 2026-12-12) |
| `status` | `pending`, `approved`, `rejected`, `cancelled` (the asker withdrew it) or `expired` |
| `requested_by`, `requester_name` | The person who asked. For a schedule, the admin who saved it; when mangest made the request at a start, the person who saved the task's current version, or the person the schedule runs as (D6; "Each start", step 3) |
| `expires_at` | `created_at` plus 24 hours (D3) |
| `decided_by`, `decider_name`, `decided_at` | Who approved, rejected or withdrew it, and when. `null`, `""`, `null` while pending and for `expired` |
| `note` | The decider's note, at most 500 characters **(recommended, not ruled: the limit)** |
| `run_id` | For `kind` `run`, the run the approval started; otherwise `null` |
| `may_decide` | Worked out for the caller: `true` only when they could approve it now: it is `pending` and not past `expires_at`, they are an operator or admin, not the asker, did not save the task version it is for (D12), and pass steps 3 and 4 of "Who may approve". It says nothing of the task's version: a request for an older version still shows `true`, and approving it answers `task_changed`. Added on 2026-12-12 |

A request whose `expires_at` has passed while `pending` is `expired` in
every answer, whether or not anything has looked at it since (D3).

### Who may approve

From Q5 and D12. The approver:

1. has the role `operator` or `admin` in the project (a viewer gets
   `forbidden`, `needs` `operator`);
2. is not the asker, and is not the person who saved the task version the
   request is for, `task_versions.saved_by` of its `task_version`
   (`self_approval_forbidden`; D12);
3. may run the task (slice 3's "Who may run a task"; `task_forbidden`);
4. may run on every chosen server's protected environment: an admin
   always, an operator only with `may_run_protected` (slice 5;
   `environment_forbidden`).

#### Who saved the version (D12)

D12, 2026-12-12 (evening), **replaces** D6's rule on who may approve.
Step 2 holds for both kinds of request, a task run's and a schedule's, so
the person who changed what a task does never approves that change,
whoever is recorded as the asker.

- **No third person is ever needed**: the rule must work in a startup or
  a lean team. Only the saver of the one version asked for is refused,
  not everyone who edited the task before. When two people edited, the
  later saver owns the version, and the earlier editor may approve it.
  This is on purpose: **whoever saves a task takes over responsibility
  for the whole version, the earlier edits included**, so they should read
  what they save.
- In a team of two who may approve (say one admin and one operator with
  `may_run_protected`), the person who saved the version starts the run,
  or saves the schedule, themselves, and the other approves. When the
  other person asked instead, nobody may approve: the refusal's message
  says so in plain words.
- A version read from a task file is saved by the person whose
  `POST …/repositories/{id}/sync`, or switching task files on
  (`PATCH …/repositories/{id}`), brought it in: they are its `saved_by`
  and the task's `updated_by`. The trail still names `mangest` as the
  actor of the file's events, as before. When mangest itself read the
  file (a run's or a schedule's own sync), and for a task mangest made on
  its own (`auto_tasks`), `saved_by` stays `null` and the rule cannot
  bind. This is a best effort that rests on D9: who may push to the
  repository is trusted, and the git host governs what they push.
- Who is recorded as the asker does not change (D6, "Each start" step 3).

### Calls

| Call | Result |
|---|---|
| `GET /approvals` | 200 `{"approvals": [...]}`, newest first. Optional query: `status`, one of the five statuses; anything else is a `validation_error` on `status` |
| `POST /approvals/{id}/approve` | Below |
| `POST /approvals/{id}/reject` | Below |

Both `POST` calls take an empty body, `{}`, or `{"note": "…"}`.

### Approve

The checks, in order. The first failure is the error returned:

1. The request is in this project (`approval_not_found`).
2. The approver's role is `operator` or `admin` (`forbidden`).
3. It is `pending` and not past `expires_at` (`approval_not_pending`, with
   `details.status`).
4. The approver is not the asker, nor the person who saved the task
   version the request is for (`self_approval_forbidden`; D12).
5. Steps 3 and 4 of "Who may approve" (`task_forbidden`,
   `environment_forbidden`).
6. The task's version is still `task_version` (`task_changed`, with
   `details.version`). The request stays `pending`; the approver can reject
   it, and the asker can ask again.
7. For `kind` `run`: the asker may still run the task on those servers
   (`requester_forbidden`) **(recommended, not ruled)**.

Then, for `kind` `run`: the run is started **as the asker** (F7), through
the same function a person's run goes through, with the checks of slice
3's "Run a task" from its step 2, `confirm_protected` taken as `true`, and
no approval check. → 202 with a `Location` header naming the run, and

```json
{"approval": {"status": "approved", "run_id": 41, "…": "…"}, "run": {"id": 41, "started_by_user_id": 2, "…": "…"}}
```

- The run's `started_by_user_id` is `requested_by`. The approver is
  `decided_by` on the approval and the actor of `task.run_approved`.
- If the run cannot start (for example `server_busy` or `sync_failed`), that
  error is the answer and the request stays `pending`, undecided.

For `kind` `schedule`: nothing starts. The schedule becomes approved and
gets its `next_run_at`. → 200 `{"approval": {...}, "schedule": {...}}`.

### Reject

1. The request is in this project (`approval_not_found`).
2. The caller is the asker, or has the rights of "Who may approve" steps 1,
   3 and 4. An admin always may. Otherwise `forbidden`, `task_forbidden` or
   `environment_forbidden`.
3. It is `pending` and not past `expires_at` (`approval_not_pending`).

→ 200 and the approval. It is `cancelled` when the asker withdraws it and
`rejected` when anyone else refuses it. A rejected or withdrawn schedule
request leaves the schedule waiting (section "Schedules").

## Schedules

A schedule starts a task's run again and again, on servers and with values
it keeps, as the person it runs as (Q3).

### Schedule object

```json
{
  "id": 4,
  "project_id": 1,
  "task_id": 3,
  "task_name": "Restart the web tier",
  "name": "Nightly restart",
  "cron_expr": "0 2 * * *",
  "time_zone": "Asia/Jakarta",
  "server_ids": [1, 2],
  "values": {"service": "nginx"},
  "dry_run": false,
  "show_diff": false,
  "use_last_commit": false,
  "enabled": true,
  "paused_reason": "",
  "run_as_user_id": 1,
  "run_as_name": "Rina Halim",
  "approval": {
    "status": "approved", "approval_id": 9, "task_version": 4,
    "decided_by": 2, "decider_name": "Sari Dewi", "decided_at": "2026-12-12T03:00:00Z"
  },
  "next_run_at": "2026-12-12T19:00:00Z",
  "next_runs": ["2026-12-12T19:00:00Z", "2026-12-13T19:00:00Z", "2026-12-14T19:00:00Z"],
  "last_run_at": null,
  "last_run_id": null,
  "last_error": "",
  "last_skip_at": null,
  "last_skip_reason": "",
  "created_by": 1,
  "created_at": "2026-12-12T02:50:00Z",
  "updated_at": "2026-12-12T03:00:00Z"
}
```

| Field | Rule |
|---|---|
| `name` | Required, 1 to 120 characters after spaces at both ends are removed, no control characters |
| `cron_expr` | Required. Five fields (minute, hour, day of month, month, day of week; `7` is Sunday too), or `@hourly`, `@daily`, `@midnight`, `@weekly`, `@monthly`. An expression that matches no time in the next 5 years is a `validation_error` |
| `time_zone` | IANA name, default `"UTC"`. `cron_expr` is read in it, across daylight-saving changes. An unknown name is a `validation_error` on `time_zone` (F14) **(recommended, not ruled)** |
| `server_ids` | Required, at least one, no repeats. Each is a server of this project with `in_inventory` `true`, else a `validation_error` on `server_ids`. The other server checks of a run (`mixed_servers` and the rest) are made at each start |
| `values` | Optional object, default `{}`, checked as a task run's values are (`validation_error` on `values.<variable>`) |
| `dry_run`, `show_diff`, `use_last_commit` | Optional, default `false`, as for a task run |
| `enabled` | Optional, default `true`. `false` means paused |
| `paused_reason` | `""`, or one plain sentence when mangest paused it (Q3). Cleared when it is turned on again |
| `run_as_user_id`, `run_as_name` | The person the schedule runs as: always the person who made it, `created_by` (Q3). An edit by another admin does not change it. `null` and `""` when that person's account no longer exists (F6). The schedule's rights are theirs, so a schedule whose maker lost the right stays paused even when another admin turns it on again (section "Each start"); to run it as someone else, that person makes a new schedule. **(recommended, not ruled: the two fields; whom they name is Q3)** |
| `approval` | See "Approval of a schedule" |
| `next_run_at` | The next start, or `null` when paused or not approved |
| `next_runs` | The next three starts, `[]` when `next_run_at` is `null` (F14) **(recommended, not ruled)** |
| `last_run_at`, `last_run_id`, `last_error` | The last start that was tried; `last_error` is its refusal as one plain sentence, `""` when it started |
| `last_skip_at`, `last_skip_reason` | The last start that was skipped and why (Q4), or `null` and `""` |
| `created_by` | The person who made it. It does not change |

Times are UTC, as everywhere in the API, whatever `time_zone` says.

### Approval of a schedule

D2. A schedule **needs approval** when a server is in a `require_approval`
environment, whatever the task's `changes_servers` says (D7) and whether
or not it is `dry_run` (D11, 2026-12-12, evening, which replaces D8): a
dry-run schedule is treated as a real one, approved when saved and again
on any edit.

`approval.status`:

| Status | Meaning |
|---|---|
| `not_needed` | It needs no approval. `approval_id` and the rest are `null` |
| `pending` | A request is waiting. The schedule does not start; `next_run_at` is `null` |
| `approved` | A second person approved it for `task_version`. It starts without asking again while the task stays at that version. The pin to the task version was recommended here; ruling D6 (2026-12-12) takes it as given, by ruling who asks when a task edit holds a schedule. Any new version of the task, even one that changes only its summary, stops an approved schedule until a second person approves it again (step 3 of "Each start"). The commit is not pinned (D9) |
| `rejected` | The request was refused or withdrawn. It does not start |
| `expired` | The request was not decided within 24 hours (D3). It does not start |

- Saving a schedule that needs approval (`POST`, or a `PATCH` below) makes
  a request of `kind` `schedule`, asked by the admin who saved it. The
  answer is still 201 or 200: the schedule is saved and waits. The asker is
  the person who saved, not `run_as_user_id`, so that the person who chose
  the servers and values can never approve them: when admin B edits admin
  A's schedule, B asks and A (or a third person) may approve
  **(recommended, not ruled: who asks)**.
- Any `PATCH` that changes something other than `name`, or `enabled` to
  `false`, needs approval again: the old request, if pending, becomes
  `cancelled`, and a new one is made (D2). Renaming or pausing needs none
  **(recommended, not ruled: the two exceptions)**.
- `PATCH` with `enabled` `true` on a schedule whose approval is `rejected`
  or `expired` makes a new request. This is how an admin asks again
  **(recommended, not ruled)**.
- Approving the request (section "Approve") makes it `approved` and gives it
  a `next_run_at` counted from the approval.

### Each start

mangest looks for due starts every 15 seconds. For each one, in order:

1. **Late** (Q4). Lateness is measured from the **latest** missed start,
   not the oldest (finding F5 of the second review, 2026-12-12): mangest
   finds the latest start at or before now. When now is before the start
   after it, that start runs, once, however many starts were missed. Only
   when that latest start is itself one period late or more (the period is
   the time from that start to the one after it) is it skipped:
   `last_skip_at` and `last_skip_reason` are set, the reason names that
   start, and `task.schedule_skipped` is recorded. The older missed starts
   are dropped and not recorded. So an hourly schedule down from 09:59 to
   11:10 runs the 11:00 start at 11:10, and a 02:00 daily schedule down for
   25 hours runs the day's 02:00 start an hour late. Note: as the latest
   start at or before now is always followed by one after now, a start
   found this way is always less than one period late; the skip is kept
   for a next start that cannot be worked out.
2. **Who it runs as** (Q3). When `run_as_user_id` is `null`, or that person
   is disabled, has no role in the project, may not run the task, or may
   not run on a chosen server's protected environment, the schedule is
   paused: `enabled` `false`, `paused_reason` set, `task.schedule_paused`
   recorded with actor `mangest`. Nothing starts. It never runs as user 1
   or as "mangest" (F5, F6).
3. **Approval** (D2, D6). When it needs approval now and `approval` is not
   `approved`, or was approved for another task version than the task's
   current one, nothing starts and the skip is recorded. A new request is
   made (D6, 2026-12-12), so an approved schedule whose task changed, or
   whose environment now requires approval, waits for a second person
   again. Who asks it:
   - when the task was edited since the schedule's latest request (or,
     with no request, since the schedule was made): the person who saved
     the task's current version (`updated_by` of the task), so the person
     who edited the task can never approve their own edit;
   - otherwise, or when that person is unknown (a version mangest saved
     from a task file on its own, or an account that no longer exists):
     `run_as_user_id`.

   A schedule whose request is still `pending` has no next start, so no
   start would ever come to make that new request. So when the task gets a
   new version (an edit, a version restored, or a task file read again),
   each of its schedules whose pending request is for an older version is
   not left stuck: that request is `cancelled` by mangest and a new one is
   made at once, asked as above (finding F7 of the second review,
   2026-12-12). The person who saved the new version then cannot approve
   it (D12).
4. **Run.** The run starts through the same function a person's run uses,
   as `run_as_user_id`, with every check of slice 3's "Run a task" from its
   step 2. Saving the schedule stands for `confirm_protected`. The approval
   check is not made again for an approved schedule, a dry-run one
   included (D11). A refusal (for example `server_busy`) is put in
   `last_error` as one plain sentence and the next start tries again.

Starts of a paused schedule, or one waiting for approval, are not skips and
are not recorded. That includes a start that finds its schedule paused
between the look that found it due and the start itself (finding F10 of
the second review): it records nothing.

When a look for due starts fails, the error is written to mangest's log
(F9); the next look, 15 seconds later, tries again.

### Calls

| Call | Result |
|---|---|
| `GET /schedules` | 200 `{"schedules": [...]}`: every schedule of the project, ordered by `id` |
| `GET /tasks/{id}/schedules` | 200 `{"schedules": [...]}`: the task's, ordered by `id`. `task_not_found` for a task not in the project |
| `POST /tasks/{id}/schedules` | 201 and the schedule. Body: the fields of the table above that a request may send (`name`, `cron_expr`, `time_zone`, `server_ids`, `values`, `dry_run`, `show_diff`, `use_last_commit`, `enabled`). `task_not_found`; `task_archived` (409) for an archived task |
| `PATCH /schedules/{id}` | 200 and the schedule. Body: any of the same fields; `values` replaces the whole object. `schedule_not_found` |
| `DELETE /schedules/{id}` | 204. Its pending request becomes `cancelled`. Its past runs stay. `schedule_not_found` |

An archived task's schedules do not start: each start is refused with
`task_archived` in `last_error`. A deleted task takes its schedules with it.

## Webhooks

A webhook tells another system that a run ended (Q6). It is the only thing
mangest sends over the network on its own.

### Webhook object

```json
{
  "id": 2,
  "project_id": 1,
  "name": "Ops channel",
  "kind": "slack",
  "url_credential_id": 5,
  "url_credential_name": "ops-slack-url",
  "signing_credential_id": null,
  "signing_credential_name": "",
  "on_succeeded": false,
  "on_failed": true,
  "on_cancelled": true,
  "protected_only": false,
  "enabled": true,
  "last_sent_at": "2026-12-12T03:10:00Z",
  "last_status_code": 200,
  "last_error": "",
  "attempts": [
    {"at": "2026-12-12T03:10:00Z", "run_id": 41, "delivery_id": "d7c1f0a2-5b8e-4c43-9f1e-2a6b7c8d9e0f", "attempt": 1, "status_code": 200, "error": ""}
  ],
  "created_by": 1,
  "created_at": "2026-12-12T03:00:00Z",
  "updated_at": "2026-12-12T03:00:00Z"
}
```

| Field | Rule |
|---|---|
| `name` | Required, 1 to 120 characters after trimming, no control characters |
| `kind` | `generic` (default), `slack` or `teams`. It decides the body (section "What is sent") |
| `url_credential_id` | Required. A credential of this project of kind `secret` whose value is the address (section "The address"). The address is never returned, logged or put in an event: a Slack or Teams address is itself a key |
| `signing_credential_id` | Optional, `null` to clear. A `secret` credential; when set, every request is signed with it |
| `on_succeeded`, `on_failed`, `on_cancelled` | Which results send. Defaults `false`, `true`, `true`. At least one must be `true`, else a `validation_error` on `events`. `timed_out` counts as failed |
| `protected_only` | Default `false`. When `true`, only runs that touched a server in a protected environment send |
| `enabled` | Default `true` |
| `last_sent_at`, `last_status_code`, `last_error` | The last attempt. `last_error` is one plain sentence and never holds the address |
| `attempts` | The last 20 attempts, newest first (F9) **(recommended, not ruled: the field)**. `status_code` is `null` when nothing answered. `error` follows `last_error`'s rule |

A credential named by a webhook cannot be deleted (`409 in_use`, slice 5).

### The address

From Q6 and F3:

- `http://` or `https://`, with a host, and no `user:password@`.
- When saved (`POST`, or `PATCH` of `url_credential_id`), an address whose
  host is written as `localhost`, a name ending in `.localhost` or
  `.internal`, or a loopback, link-local, unspecified or multicast address
  (IPv4, IPv6, or IPv4 written as IPv6) is a `validation_error` on
  `url_credential_id`.
- When sent, the same rule is checked again against every address the host
  name resolves to, at the moment of connecting. A name that resolves to
  `127.0.0.1` or `169.254.169.254` is not sent to, and the attempt fails.
  The attempt's `error` names only what is checked: a loopback,
  link-local, unspecified or multicast address (finding F8 of the second
  review, 2026-12-12).
- Private ranges (`10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`,
  `100.64.0.0/10`, `fc00::/7`) are allowed on purpose: internal chat
  servers live there. An admin can therefore point a webhook at an
  internal service; the body is still only the event, the result and the
  link (D4).
- Redirects are not followed. A `3xx` answer is a failed attempt.
- `mangest --allow-loopback-webhooks` lets loopback addresses through both
  checks, for tests and demos on one machine (slice-6 Global constraint 3).
  mangest refuses to start with it and `--allow-remote` together (exit 2)
  **(recommended, not ruled)**.

### What is sent

When a run ends, each enabled webhook of its project whose result switch
and `protected_only` match gets one delivery:

`POST` to the address, with:

| Header | Value |
|---|---|
| `Content-Type` | `application/json` |
| `User-Agent` | `mangest/<version>` |
| `X-Mangest-Event` | `run.finished` |
| `X-Mangest-Delivery` | One id per delivery, the same on every attempt of it, so the receiver can drop repeats **(recommended, not ruled)** |
| `X-Mangest-Signature-256` | Only with a signing credential: `sha256=` and the lower-case hex HMAC-SHA256 of the exact body, keyed with the credential's value |

Body, by `kind` (D4: the link and the result, nothing else):

```json
{"event": "run.finished", "result": "failed", "link": "https://mangest.example.com/projects/1/runs/41"}
```

```json
{"text": "mangest: a run failed. https://mangest.example.com/projects/1/runs/41"}
```

The first is `generic`; the second is `slack` and `teams`.

- `result` is the run's `status`: `succeeded`, `failed`, `timed_out` or
  `cancelled`.
- `link` is `--public-url` followed by `/projects/{project_id}/runs/{run_id}`,
  the run's page. Without `--public-url` it starts with `http://` and the
  address mangest listens on **(recommended, not ruled)**.
- Not the run's message, nor any server, address, value, output, task name
  or person (D4). The `text` of a Slack or Teams body is the fixed sentence
  above with the result and the link in it, nothing more.

### Notices

D10, 2026-12-12. Besides a run's end, a webhook carries two notices about
the rule itself (section "Limits of the rule"): `approval.switched_off` and
`approval.server_left`. Each goes to every enabled webhook of the project,
whatever its result switches and `protected_only` say, with the headers
above and `X-Mangest-Event` set to the notice's name. The body is the
event's name and a link to the project's History page, nothing else (D4's
shape):

```json
{"event": "approval.switched_off", "link": "https://mangest.example.com/projects/1/history"}
```

For `slack` and `teams`, one fixed sentence and the link:
`{"text": "mangest: two-person approval was switched off for an environment. <link>"}`
or `{"text": "mangest: a server left an environment that needs two-person approval. <link>"}`.

One call sends one notice of each kind at most, however many environments
or servers it touched. Its attempts are kept in `attempts` with `run_id`
`null` and retried as a run's delivery is. A notice is not itself an event
in the trail: the change that caused it is.

### Tries

F9. **(recommended, not ruled: the numbers)**

- Each delivery is sent on its own: a slow or dead address does not delay
  another webhook's delivery.
- One attempt waits at most 10 seconds for an answer.
- A `2xx` answer is a success. Anything else (no answer, a refused address,
  `3xx`, `4xx`, `5xx`) is a failed attempt, retried 10 seconds, 1 minute and
  5 minutes later: at most 4 attempts.
- Retries waiting when mangest stops are dropped, not resumed after a
  restart. A webhook disabled or deleted gets no further attempts.
- Every attempt is added to `attempts` and sets the `last_…` fields.
  Attempts are not events in the trail. When an attempt cannot be stored,
  mangest writes that to its log, with the webhook's id and never its
  address or a secret (F9).

### Calls

| Call | Result |
|---|---|
| `GET /webhooks` | 200 `{"webhooks": [...]}`, ordered by `id` |
| `POST /webhooks` | 201 and the webhook. Body: `name`, `kind`, `url_credential_id`, `signing_credential_id`, `on_succeeded`, `on_failed`, `on_cancelled`, `protected_only`, `enabled` |
| `PATCH /webhooks/{id}` | 200 and the webhook. Body: any of the same fields. `webhook_not_found` |
| `DELETE /webhooks/{id}` | 204. `webhook_not_found` |
| `POST /webhooks/{id}/test` | 200 and the attempt. Body `{}` or empty. `webhook_not_found`. Below |

A credential id that is not a `secret` credential of this project is a
`validation_error` on that field.

### Send a test

Added on 2026-12-12. Admin only. One attempt and
no retry, through the same checks as a run's delivery ("The address"),
whether the webhook is on or off. The body, by D4:

```json
{"event": "test", "result": "succeeded", "link": "https://mangest.example.com/projects/1/settings/webhooks"}
```

`X-Mangest-Event` is `test`. For `slack` and `teams`:
`{"text": "mangest: a test message. <link>"}`. The link is the project's
webhooks page, `/projects/{id}/settings/webhooks`.

The answer is the attempt, as in `attempts`, with `run_id` `null`; it is
200 whether the address answered 2xx or not, and `status_code` and `error`
say how it went. The attempt is kept in `attempts`, and
`project.webhook_tested` is added to the trail.

## Host keys

**Replaces** `docs/api-slice-5.md`, "Host key verification
(`known_hosts`)", in full. Ruling D13 (2026-12-13). The repository's git
host is in "The repository's git host", at the end of this section.

mangest connects by SSH only to a server whose host key an admin
confirmed for that server's present address and port. Nothing confirms a
key by itself: not a run, a connection test, a sync or a scan. ssh always
runs with `StrictHostKeyChecking=yes` and never adds a key to a file.

### Where a key is kept

- Each SSH server has a file of its own,
  `<data>/projects/<project_id>/known_hosts.d/<server_id>`, mode 0600, in a
  folder of mode 0700. It holds one line, the confirmed key:
  `<host> <type> <base64>`, where `<host>` is the address for port 22 and
  `[address]:port` for any other port. mangest writes `<host>` itself from
  the server's address and port; it never copies a host name from what the
  scan printed.
- The file is written to a temporary name in the same folder, then renamed
  over the old one. The row and the event are written after it, in one
  transaction; when that transaction fails, the previous file is put back
  (or the new one removed when there was none). Two confirmations of one
  server never interleave.
- The project-wide `<data>/projects/<project_id>/known_hosts` is no longer
  read or written for servers. The upgrade reads it once (below) and leaves
  it in place.

### The server object

Adds two fields to the server object of every slice, and fixes the meaning
of two slice-5 fields:

| Field | Type | Meaning |
|---|---|---|
| `host_key_state` | text | `confirmed`: an admin confirmed the key for the server's present address and port. `changed`: a key was confirmed, and mangest has since seen the server send a different one; nobody has decided yet (D14, "A changed key"). `seen`: mangest had a key for it from before D13 that nobody confirmed (the upgrade). `none`: none of these. A `local` server is always `none`: it needs no key |
| `host_key_type` | text | The key's type, such as `ssh-ed25519`, for `confirmed`, `changed` (the confirmed key's) and `seen`; otherwise `""` |
| `host_key_fingerprint` | text | `SHA256:…` of the confirmed key (also while `changed`), or of the key seen before; otherwise `""` |
| `host_key_trusted` | boolean | `true` exactly when `host_key_state` is `confirmed` |
| `host_key_confirmed_at` | time or `null` | When the confirmed key was confirmed, for `confirmed` and `changed`. `null` otherwise, and for a key the upgrade kept, whose time mangest does not know (D14) |
| `host_key_confirmed_by` | text | The display name of the person who confirmed it, for `confirmed` and `changed`; `""` otherwise, and when mangest does not know (the upgrade, or a deleted person) |
| `host_key_changed_fingerprint` | text | For `changed`: `SHA256:…` of the key the server sent instead. `""` otherwise |
| `host_key_changed_type` | text | For `changed`: that key's type. `""` otherwise |
| `host_key_changed_at` | time or `null` | For `changed`: when mangest first saw that key. `null` otherwise |

The row also keeps the address and port the key was confirmed for. These
are compared with the server's present ones whenever a run or a test reads
the key: a difference is treated as `none`, whatever the row says.

### Scan: `POST /servers/{id}/host-key-probe`

Admin. No body, or `{}`. mangest runs `ssh-keyscan -p <port> -T 10 --
<address>` (15 seconds in all; `--` so no address is read as an option)
and answers 200:

```json
{
  "server_id": 3,
  "host": "192.0.2.10",
  "port": 22,
  "keys": [
    {"type": "ssh-ed25519", "fingerprint": "SHA256:Jm9vYmFyYmF6cXV4cXV1eHF1dXhxdXV4cXV1eHF1dXg", "same_as_confirmed": false},
    {"type": "rsa-sha2-512", "fingerprint": "SHA256:c2Vjb25ka2V5c2Vjb25ka2V5c2Vjb25ka2V5c2Vjb24", "same_as_confirmed": false}
  ],
  "confirmed_fingerprint": "",
  "seen_fingerprint": "SHA256:b2xka2V5b2xka2V5b2xka2V5b2xka2V5b2xka2V5b2w"
}
```

- `keys`: each key the server sent, once per fingerprint, in the order
  `ssh-keyscan` printed them. The type is the key line's own.
  `same_as_confirmed` is `true` for the key whose fingerprint is the
  confirmed one, `false` for every other, and `false` for all when no key
  is confirmed (D14).
- `confirmed_fingerprint`: the server's `host_key_fingerprint` when its
  state is `confirmed` or `changed`, else `""`. `seen_fingerprint`: the same
  when the state is `seen`, else `""`. The page shows the old one beside the
  new.
- A scan writes no file. It writes no row and no event either, except
  when it is how mangest sees a confirmed key change ("A changed key"): then
  it records the change, and the answer is the same.
- An address that is not a host name or an IP address (see "Which
  addresses are taken") is never scanned: `422 validation_error`
  (`details.field` `address`).
- Errors: `server_not_found`; `validation_error` (`details.field`
  `server`) for a `local` server; `validation_error` (`details.field`
  `host_key`) when the server sent no key or could not be reached, with
  `ssh-keyscan`'s text; `503 tool_missing` (`details.tool` `ssh-keyscan`).

### Confirm: `POST /servers/{id}/trust-host-key`

Admin. Body `{"fingerprint": "SHA256:…"}`, required. `expected_fingerprint`
is taken as the old name of the same field; sending both is a
`validation_error`.

1. A missing or empty fingerprint is `422 validation_error`
   (`details.field` `fingerprint`), and so is one that is not `SHA256:`
   followed by 43 characters of unpadded base64. (Every
   other `validation_error` of the API is 422, so this one is too.)
2. mangest scans the server again, as above.
3. When the fingerprint is not among the keys the server sent: `409
   host_key_mismatch`, `details.expected` and `details.actual`. Nothing is
   written.
4. Otherwise mangest writes **only the line of that key** to the server's
   file (above), then in one transaction checks that the server still has
   the address and port it scanned (otherwise `409 host_key_mismatch` with
   `details.actual` `[]`, and the file is put back), sets
   `host_key_state` `confirmed`, the fingerprint, the type, and the address
   and port it was confirmed for, and records `server.host_key_trusted`.
5. Answer 200:
   `{"server_id", "host", "port", "fingerprints": [every fingerprint
   scanned], "host_key_trusted": true, "fingerprint", "key_type",
   "host_key_state": "confirmed"}`. The row also records when and by whom
   (`host_key_confirmed_at`, `host_key_confirmed_by`), and clears any
   `changed` mark.

Confirming a server whose key is already confirmed, naming the same key or
another one, is the same call: the new line replaces the old. The event
carries the old and the new fingerprint, so a changed key is always
confirmed by an admin who was shown both (D13 (4)).

For a server whose state is `changed`, the same call is how a person
decides (D14). Naming the confirmed fingerprint again is "keep the old
key"; anything else is confirming as above. See "A changed key".

### What ssh reads

- **A run.** mangest writes a file `known_hosts` in the run's own folder,
  holding the lines of the files of the run's servers, and nothing else.
  ssh reads that file only.
- **A connection test** reads the one server's own file.
- No ssh mangest starts for a server reads the project-wide file.
- The options mangest gives ssh (Ansible's `ssh_args`) begin with
  `-o GlobalKnownHostsFile=/dev/null -o KnownHostsCommand=none -o
  UpdateHostKeys=no`, then `StrictHostKeyChecking=yes` and
  `UserKnownHostsFile`. ssh keeps the first value it is given for an
  option, and Ansible puts `ssh_args` before a playbook's or an inventory's
  `ssh_common_args` and `ssh_extra_args`, so those cannot add a second
  source of keys or make ssh write one (found in a review of the host keys). Git's
  ssh begins with the same three (see "What git reads").

### Refused before anything starts

Every way a run starts checks, where `server_busy` is checked (before the
run is recorded), that every chosen SSH server's `host_key_state` is
`confirmed` for its present address and port:

- a task run, `POST /tasks/{id}/runs`;
- a custom run, `POST /runs`;
- a schedule's start (the refusal's message goes into `last_error`, as
  other refusals do, and the next start tries again);
- the run an approval launches;
- a connection test, `POST /servers/{id}/test`, and the tests mangest runs
  by itself after an inventory file is read. Those background tests skip
  such a server, which stays `not_tested`.

A refusal is `409 host_key_untrusted`, `details.servers` `[{"id",
"name"}]`, with a message such as "The host key of web-1 is not
confirmed, so nothing ran. Confirm the key on the Servers page, then start
the run again." No run is recorded. The check is made once more just before
Ansible starts, as the last guard.

A server whose state is `changed` is refused in all these places too,
with `409 host_key_changed` instead ("A changed key").

A run approved before its server lost its confirmation is refused when the
approval launches it. A task run into a `require_approval` environment
still makes its request first; the host key is checked when it launches.

**Replaces** the slice-1 rule that adding a server tests it: `POST
/servers` records an SSH server `not_tested`, without connecting, because
no key can be confirmed before the server exists. A `local` server is
tested as before.

### What loses a confirmation

A change of the server's address, port or connection, on **every** path
that writes them: `PATCH /servers/{id}`, and a sync or settings change of
a followed inventory file. In the same transaction mangest clears the
row's key fields (state `none`, fingerprint, type, address and port it was
confirmed for), and records `server.host_key_invalidated` when there was a
key to lose (`confirmed` or `seen`); after the transaction it deletes the
server's file. A change of user, key file or credentials keeps the
confirmation: the host key belongs to the address and port, not to the
login. Changing the address back does not bring the confirmation back.

Deleting a server deletes its file. When a followed file is no longer
followed, the files of the servers deleted with it go too.

A change of address, port or connection also clears a `changed` mark and
its fields, with the rest of the key.

### A changed key

Ruling D14. A server is `changed` when it has a confirmed key and mangest
saw it send a different one. "A different one" means: of the keys the
server sent, none has the confirmed fingerprint. The new key recorded is
the one of the confirmed key's type, or the first the server sent when
none has that type.

**Where mangest sees it.** Only in these three places; mangest never scans
before a run:

- a scan, `POST /servers/{id}/host-key-probe`;
- a connection test in which ssh refused the server over its host key;
- a run in which ssh refused a server over its host key (Ansible reports it
  unreachable with ssh's "Host key verification failed").

After such a test or run, mangest scans that server once, as a scan does,
and compares. A server whose confirmed key it sees again is left as it is.

**What it records.** On the row, in one transaction: the new key's type and
fingerprint and when it was first seen (`host_key_changed_type`,
`host_key_changed_fingerprint`, `host_key_changed_at`), and the event
`server.host_key_changed` with the old and the new fingerprint. Seeing the
same new key again records nothing more. Seeing yet another key replaces
the new key's fields, records the event again, and forgets an earlier
"keep" (below). The server's file keeps the confirmed key as it is, so
nothing connects with the new key meanwhile.

**Stopped until a person decides.** While a server is `changed`, every way
a run starts (a task run, a custom run, a schedule's start, the run an
approval launches) and the connection test answer `409 host_key_changed`,
`details.servers` `[{"id", "name"}]`, in the same places and in the same
way as `host_key_untrusted` ("Refused before anything starts"). The message
says, for a run, "The host key of web-1 changed, so nothing ran. Look at the
new key on the Servers page, then start the run again."; for a connection
test, "The host key of web-1 changed, so mangest did not test it. Look at
the new key on the Servers page." Reading facts is refused the same way.

**Deciding** is `POST /servers/{id}/trust-host-key`, admin, still with
`{"fingerprint"}` in the body: the page sends the fingerprint it showed.

- **Accept the new key:** any fingerprint other than the confirmed one.
  mangest scans again and refuses with `409 host_key_mismatch` when the
  server no longer sends it; otherwise it is "Confirm" above: the new line
  replaces the old, the `changed` mark is cleared, and
  `server.host_key_trusted` carries the old and the new fingerprint.
- **Keep the old key:** the confirmed fingerprint named again. This needs no
  match with what the server sends now, so mangest does not scan. It
  records the decision and `server.host_key_kept`. The server **stays
  `changed` and runs stay refused**; only the connection test is allowed
  again, and ssh checks it against the kept key, from the server's file.
  Answer 200: `{"server_id", "host", "port", "fingerprints": [],
  "host_key_trusted": false, "fingerprint" (the kept one), "key_type",
  "host_key_state": "changed"}`.
- A connection test after a "keep" whose login passes (ssh accepted the
  kept key, so the server sends the old key again) clears the mark, with
  `server.host_key_change_cleared`. A test that fails leaves it.

A scan that sees the confirmed key again does **not** clear the mark by
itself, and nothing clears it before a person has decided.

### Which addresses are taken

A host mangest may scan or reach by ssh must be a host name (dot-separated
labels of letters, digits, `-` and `_`, no label starting or ending with
`-`), an IPv4 address or an IPv6 address. So no leading `-`, and no `,`,
`*`, `?`, `!`, space or control character, which ssh or a known-hosts file
read as options or patterns (found in the same review). The rule
holds wherever a host is taken in:

- a server's address by hand (`POST` and `PATCH /servers`): `422
  validation_error`, `details.field` `address`, "address must be a host name
  or an IP address, such as web-1.example.com or 192.0.2.10.";
- an inventory file, when it is followed (the preview and the first read)
  and at every later read: the host is skipped, with the reason "Its
  address in the file is not a host name or an IP address, so mangest
  cannot use it.";
- a repository's url, at connect and in the git host calls: `422
  validation_error`, `details.field` `url`, "The host in url must be a host
  name or an IP address, such as git.example.com or 192.0.2.10.";
- and, as the last guard, any scan: `422 validation_error`
  (`details.field` `address`).

### Upgrade

At its first start after migration `0027`, mangest looks once at each SSH
server that was there before. For each, in the old project-wide
`known_hosts`, it looks for a line for the server's address and port
(`address` for 22, `[address]:port` otherwise; hashed names are not read):

- the row says trusted and a line there has the row's fingerprint: that
  one line is copied into the server's own file and the server stays
  `confirmed`, for its present address and port;
- otherwise, a line is there: its fingerprint and type are kept, the state
  is `seen`, not confirmed. When several lines are there, the first is
  kept;
- nothing there: `none`.

A server looked at once is not looked at again. mangest logs one line
saying how many servers need their key confirmed. The old file is left in
place and never written again for servers.

One finding of that review (a server kept `confirmed` although the
slice-5 button trusted it with no fingerprint named) is **open**: the
slice-5 event `server.host_key_trusted` recorded only `host_key_fingerprint
[old, new]`, never whether a fingerprint was given, so mangest cannot tell
those servers apart and changes none of them.

### The repository's git host

The same rules hold for git over SSH: git reaches a repository by SSH only
when an admin confirmed the host key of its address and port, and nothing
confirms one by itself.

**Which repositories.** A repository whose `url` is `ssh://`, `git+ssh://`
or `ssh+git://` (host and port from the url, port 22 when it names none),
or git's short form `[user@]host:path` (port 22). The host is compared in
lower case, as ssh does. Any other url (`https://`, `http://`, `git://`, a
folder on this machine) has no host key: the calls below answer `422
validation_error` (`details.field` `url`) for it, and nothing in this
section changes how it connects or syncs.

**One key per address and port, per project.** A project keeps a git host
key for each address and port its repositories reach by SSH; two
repositories on one host share it. A repository's `url` cannot change
(`PATCH /repositories/{id}` takes no `url`), so a repository at another
address simply finds no key confirmed for that address. The confirmed lines
are kept in one file, `<data>/projects/<project_id>/known_hosts.d/git`,
mode 0600 in a folder of mode 0700, one line per address and port, written
like a server's file: mangest writes `<host>` itself (`address` for port
22, `[address]:port` otherwise), to a temporary name renamed over the old
file, then the record and the event in one transaction; when that fails,
the previous file is put back. Confirmations in one project never
interleave.

**What git reads.** Every clone and fetch mangest runs, with a credential
or without, runs ssh as `ssh -o GlobalKnownHostsFile=/dev/null -o
KnownHostsCommand=none -o UpdateHostKeys=no -o BatchMode=yes -o
StrictHostKeyChecking=yes -o UserKnownHostsFile="<that file>"` (plus `-i
<key> -o IdentitiesOnly=yes` with a `git_ssh_key` credential), the three
pinned options first (F4). No other known-hosts file is read, and ssh never
adds a key to it. **Replaces** what earlier slices left to the machine's
own ssh settings for a repository with no credential: the machine's SSH
agent and keys still log in, but its known-hosts files are not read.

**Refused before git runs.** A connect, a sync (`POST
/repositories/{id}/sync`), and the sync a run does itself (a task run, a
custom run, a schedule's start, the run an approval launches) check, before
git starts, that the repository's address and port have a confirmed key and
that its line is in the file. Otherwise:

- a connect answers `409 host_key_untrusted`, with `details.repository`
  `null`. Nothing is cloned or recorded;
- a sync is a failed sync, recorded as any other (`sync_status`
  `sync_failed`, the sentence in `sync_error`, the checkout and commit as
  they were), and answers `409 host_key_untrusted` with
  `details.repository` `{"id", "name"}`;
- a run answers the same `409 host_key_untrusted` and records no run,
  unless it was started with `use_last_commit` `true`: then, as for any
  failed sync, it runs the last commit mangest has (git never ran);
- a schedule's start puts the sentence in `last_error`, as its other
  refusals do, and the next start tries again.

`details` is `{"servers": [], "git_host": {"host", "port"}, "repository"}`.
The message is "The host key of the git host github.com is not confirmed,
so mangest did not reach the repository. Confirm the key in the
repository's settings, then try again." (for a connect, "… then connect the
repository again.").

**The repository object** gains, for every call that answers one:

| Field | Type | Meaning |
|---|---|---|
| `ssh_host` | text | The host git reaches by SSH, in lower case; `""` when the url is not SSH |
| `ssh_port` | integer | Its port; `0` when the url is not SSH |
| `host_key_state` | text | `confirmed`, `changed`, `seen` or `none`, as for a server, for that address and port. Always `none` when the url is not SSH |
| `host_key_type` | text | The key's type for `confirmed`, `changed` (the confirmed key's) and `seen`; otherwise `""` |
| `host_key_fingerprint` | text | `SHA256:…` of the confirmed key (also while `changed`), or of the key seen before; otherwise `""` |
| `host_key_confirmed_at`, `host_key_confirmed_by` | time or `null`; text | As for a server |
| `host_key_changed_fingerprint`, `host_key_changed_type`, `host_key_changed_at` | text; text; time or `null` | As for a server |

**Scan: `POST /repositories/{id}/host-key-probe`.** Admin. No body, or
`{}`. As a server's scan, of the repository's address and port; it writes
nothing. Answer 200: `{"repository_id", "host", "port", "keys": [{"type",
"fingerprint"}], "confirmed_fingerprint", "seen_fingerprint"}`. Errors:
`repository_not_found`; `validation_error` (`url`) for a url that is not
SSH; `validation_error` (`host_key`) when nothing answered with a key; `503
tool_missing` (`ssh-keyscan`).

**Confirm: `POST /repositories/{id}/trust-host-key`.** Admin. Body
`{"fingerprint": "SHA256:…"}`, required, `expected_fingerprint` taken as
its old name, exactly as a server's confirm: `422 validation_error`
(`fingerprint`) when missing or malformed; mangest scans again; `409
host_key_mismatch` with `details.expected` and `details.actual` when the
fingerprint is not among the keys, and nothing is written; otherwise only
that key's line is written, replacing the line of that address and port,
and the key is recorded as confirmed with `project.git_host_key_trusted`.
Answer 200: `{"repository_id", "host", "port", "fingerprints",
"host_key_trusted": true, "fingerprint", "key_type"}`. Confirming again, the
same key or a new one, is the same call; the event carries the old and the
new.

**Before a repository is connected:** `POST /repositories/host-key-probe`
with `{"url": "…"}`, and `POST /repositories/trust-host-key` with `{"url":
"…", "fingerprint": "SHA256:…"}`, do the same for the address and port of
that url, which must pass the rules of `url` in `POST /repositories`. Their
answers have `"repository_id": null`. A connect can only succeed once the
url's host is confirmed this way, since no repository exists to confirm it
on.

**What loses a confirmation.** A key belongs to its address and port, so
no change of a repository can move it to another address. When the last
repository of the project at an address and port is deleted, its key goes
with it, in the same transaction as the delete: the record is removed,
`project.git_host_key_invalidated` is recorded (reason
`repository_deleted`) when there was a key (`confirmed` or `seen`), and
after the transaction its line leaves the file. Connecting that url again
needs a new confirmation.

**A changed git host key (D14).** As "A changed key" for a server, for
the record of an address and port:

- mangest sees it in a git host scan (either form), and after a connect or
  a sync (by hand, or the one a run does) in which ssh refused the host over
  its host key, after which it scans that address and port once. It never
  scans before git runs;
- it records the new key's type, fingerprint and first sighting on the
  record, and `project.git_host_key_changed` (`address`, `port`, and the old
  and new fingerprint and type). The git file keeps the confirmed line;
- while `changed`, a connect, a sync, and the sync a run or a schedule does
  are refused before git starts, in the ways "Refused before git runs" says
  but with `409 host_key_changed` and the message "The host key of the git
  host github.com changed, so mangest did not reach the repository. Look at
  the new key in the repository's settings, then try again.";
- deciding is the same confirm call (either form). Accepting the new key
  replaces the line and clears the mark. Naming the confirmed fingerprint
  again keeps the old key, with `project.git_host_key_kept`: the record
  stays `changed`, connects and the syncs of runs and schedules stay
  refused, and only a sync by hand (`POST /repositories/{id}/sync`, git's
  nearest thing to a connection test) is allowed again, checked against the
  kept key. A sync by hand that then succeeds clears the mark, with
  `project.git_host_key_change_cleared`. Answer of a keep: as a server's,
  with `"repository_id"` in place of `"server_id"`.

Each probe key also has `same_as_confirmed`, and `confirmed_fingerprint`
is filled for `changed` too, as for a server.

**Upgrade.** At the first start after migration `0028`, mangest looks once
at each repository that was there before. For an SSH one, it looks in the
old project-wide `<data>/projects/<project_id>/known_hosts` for a line for
its address and port (hashed names are not read). A line there makes the
key `seen` (its fingerprint and type kept, the first line when several),
never `confirmed`: before D13 no admin ever confirmed a git host's key.
Nothing there: `none`. The old file is left as it is. mangest logs one line
saying how many git hosts need their key confirmed.

**Sign-in folders.** The key or token of a repository's credential is put,
for one clone or fetch, in a folder `<data>/tmp/mangest-git-auth-*`, mode
0700, removed when git ends. `<data>/tmp` is outside every repository copy.
At start mangest removes what is left in `<data>/tmp/mangest-git-auth-*`
only; it never touches the machine's temporary folder, where another
mangest may be at work.

### Events

| `subject_type` | `action` | `changes` |
|---|---|---|
| `server` | `server.host_key_trusted` | `host_key_fingerprint`, `host_key_type`, `address`, `ssh_port`: each `[old, new]`, where old is what was confirmed before (`""` and `0` when nothing was) |
| `server` | `server.host_key_invalidated` | `reason` `[null, r]` with `r` one of `connection_changed`, `address_changed`, `port_changed` (the first that applies, in that order), and `host_key_fingerprint` `[old, ""]`. By the person who changed the server, or `mangest` for a sync |
| `project` | `project.git_host_key_trusted` | `address` and `port` `[null, v]`; `host_key_fingerprint` and `host_key_type` `[old, new]`, where old is what was confirmed before for that address and port (`""` when nothing was); `repository` `[null, name]` when confirmed on a repository, absent before a connect |
| `project` | `project.git_host_key_invalidated` | `reason` `[null, "repository_deleted"]`, `address` and `port` `[v, null]`, `host_key_fingerprint` `[old, ""]`. By the person who deleted the repository |
| `server` | `server.host_key_changed` | `host_key_fingerprint` and `host_key_type` `[confirmed, new]`; `found_by` `[null, w]` with `w` one of `scan`, `connection_test`, `run`. By the person whose scan, test or run saw it (D14) |
| `server` | `server.host_key_kept` | `kept_fingerprint` `[null, confirmed]`, `refused_fingerprint` `[null, new]`. By the admin who decided |
| `server` | `server.host_key_change_cleared` | `host_key_changed_fingerprint` `[new, ""]`, `reason` `[null, "connection_test_passed"]`. By the person whose test passed |
| `project` | `project.git_host_key_changed` | `address` and `port` `[null, v]`; `host_key_fingerprint` and `host_key_type` `[confirmed, new]`; `found_by` `[null, w]` with `w` one of `scan`, `connect`, `sync` |
| `project` | `project.git_host_key_kept` | `address` and `port` `[null, v]`; `kept_fingerprint` `[null, confirmed]`, `refused_fingerprint` `[null, new]` |
| `project` | `project.git_host_key_change_cleared` | `address` and `port` `[null, v]`; `host_key_changed_fingerprint` `[new, ""]`, `reason` `[null, "sync_passed"]` |

## Changes

Added to the trail (`GET …/events`). Schedule and approval events have the
task as subject; webhook events have the project.

| `subject_type` | `action` | `changes` |
|---|---|---|
| `environment` | `environment.updated` | Also `require_approval` |
| `task` | `task.schedule_created`, `task.schedule_updated`, `task.schedule_deleted` | `schedule` (its name), and each field that changed |
| `task` | `task.schedule_paused` | `schedule`, `paused_reason`. Actor `mangest` |
| `task` | `task.schedule_skipped` | `schedule`, `reason`. Actor `mangest` |
| `task` | `task.run_approval_requested` | `approval_id`, `kind`, and `schedule_id` for a schedule |
| `task` | `task.run_approved`, `task.run_rejected`, `task.run_approval_cancelled` | `approval_id`, `kind`, `schedule_id`. The actor is the person who decided |
| `task` | `task.run_approval_expired` | `approval_id`. Actor `mangest` **(recommended, not ruled)** |
| `project` | `project.webhook_created`, `project.webhook_updated`, `project.webhook_deleted` | Each field that changed; credential ids, never their values |
| `project` | `project.webhook_tested` | `status_code`, `null` when nothing answered |

The changes that send a D10 notice are recorded by their own events
(section "Against whom the rule holds"); no event is added for the
notice.

An approved run is recorded by the runs it starts: `started_by_user_id` is
the asker; the approval, with its `decided_by`, holds the `run_id`.

## What this contract changed

What the first build of these features did, before the code was brought to
this contract. `scripts/demo-slice-7.sh` or a test covers each line.

| # | Finding | The contract | The first build |
|---|---|---|---|
| 1 | F1 | A custom run into a `require_approval` environment is refused, `409 approval_required` | `POST …/runs` never checks approval (`internal/api/runs.go`); it answers 202 and the run changes the server |
| 2 | F2 | A schedule that needs approval waits for one; `approval` on the schedule object | Scheduled starts pass `bypassApproval = true` (`internal/api/taskruns.go:275`); a schedule has no approval and runs at once |
| 3 | F7 | An approved run is started by the asker | Started with the approver's scope (`internal/api/approvals.go:137`), so `started_by_user_id` is the approver |
| 4 | F8 | The request pins `task_version`; approving after the task changed is `task_changed` | `run_approvals` has no task version; the approver's click runs the newest version |
| 5 | F8, D3 | Requests expire after 24 hours: `expires_at`, status `expired` | No expiry; `expired` is not a status, and `?status=expired` is a `validation_error` |
| 6 | F15, Q5 | A viewer gets `forbidden` (`needs` `operator`); only an operator or admin may approve | Approve and reject are registered for viewers (`approvals.go:16-18`); a viewer gets `task_forbidden`, and a viewer in a group the task is handed to may approve |
| 7 | F8 | The approval object has `kind`, `task_version`, `current_task_version`, `schedule_id`, `schedule_name`, `dry_run`, `expires_at` | None of these fields exist |
| 8 | (new) | `approval_not_pending` gives `details.status`; a second identical request names the first | No `details`; every retry makes a new request |
| 9 | (new) | `requester_forbidden` when the asker lost their rights | Not checked; the run starts with the approver's rights |
| 10 | F4, Q4 | A start one period late or more is skipped and recorded in `last_skip_at`, `last_skip_reason` and `task.schedule_skipped` | Every start with `next_run_at <= now` runs, however late (`internal/schedules/service.go:403`); no skip fields |
| 11 | F5, Q3 | Lost rights pause the schedule: `enabled` `false`, `paused_reason`, `task.schedule_paused` | The refusal goes into `last_error` and the schedule fails again every period (`service.go:436`) |
| 12 | F6, Q3 | A schedule with no one to run as is paused | `created_by` `NULL` runs as user 1 (`taskruns.go:236`) |
| 13 | (new) | `run_as_user_id`, `run_as_name` name the maker, `created_by` (Q3); a schedule request is asked by the admin who saved it | The schedule already runs as `created_by`, but neither field exists; a schedule has no request at all (row 2) |
| 14 | F14 | `time_zone` and `next_runs` | UTC only (`cron.go:12`); `time_zone` is an unknown field (`validation_error`) |
| 15 | F3 | The address is checked again at connect time, and redirects are not followed | Checked only as text (`internal/webhooks/service.go:650-675`); the client follows redirects (`:124`) |
| 16 | F9 | Each delivery on its own, 10 s per attempt, up to 4 attempts, `attempts` list, `X-Mangest-Delivery` | One 15-second budget for all of a run's webhooks, sent one after another, no retry (`service.go:412`, `:476`); no attempts list or delivery id |
| 17 | F13, D4 | The body holds `event`, `result` and `link` only | The body holds the run's message, servers, starter, playbook and task name, and no link (`service.go:541-569`) |
| 18 | (new) | `--allow-loopback-webhooks` lets a webhook reach a receiver on this machine | No such flag, and nothing sets `AllowLoopback` (`cmd/mangest/main.go:303`), so a loopback receiver is refused when saved |
| 19 | (new) | `User-Agent` is `mangest/<version>` | `mangest-webhook/1.1`, a version that did not exist |
| 20 | (new) | `project.webhook_updated` names every field that changed | Only `name`, `kind` and `enabled` are recorded |
| 21 | (new) | `require_approval` is always in the environment object | Left out when `false` (`json:",omitempty"`, `internal/projects/projects.go:82`) |
| 22 | F10 | This contract exists, with a demo | It did not; `docs/api-slice-6.md` said the features were outside the version |
| 23 | review 2, D6 | A schedule held because its task changed is asked by the person who saved the task's current version | Asked by the person it runs as, so the admin who edited the task could approve the request their edit caused |
| 24 | review 3, D7 | `changes_servers` `false` exempts nothing in a `require_approval` environment | A task run, a schedule and the schedule's approval skipped the check when the flag was `false` |
| 25 | review 4, D8 | A dry run whose repository copy can turn dry-run mode off needs approval | Every dry run skipped approval; a `check_mode: false` task changed the server |
| 26 | review 5, D9 | The approval carries `commit`; the page shows it | No commit on the request |
| 27 | review 6, D10 | Notices `approval.switched_off` and `approval.server_left`; Settings → General says whom the rule binds | Only the trail events |
| 28 | R2 F2, D11 | Every dry run into a `require_approval` environment needs approval; no scan decides | Only a dry run whose repository the D8 scan flagged; a built-in `pipe` lookup in a dry run changed the server |
| 29 | R2 F1, F3, F11, D12 | The saver of the version asked for cannot approve it, for a run's request and a schedule's | Only the asker was refused; routes C, D, E and G let the editor approve their own edit |
| 30 | R2 F4, D12 | A task-file version is saved by the person whose sync read it | `saved_by` and `updated_by` `null` for every task-file version |
| 31 | R2 F5, F12 | Lateness is measured from the latest missed start | From the oldest, so any two missed starts were a skip |
| 32 | R2 F7 | A pending request made stale by a new task version is replaced at once | The schedule stayed stuck on the stale request until it expired |
| 33 | R2 F6 | A server leaving the inventory of a guarded environment through a sync sends `approval.server_left` | No notice: the server row kept its environment with `in_inventory` `false` |
| 34 | R2 F8 | The refused-address message names only what is checked | It said "or other private-use address" |
| 35 | R2 F9 | Failures to store an attempt, and of a look for due starts, are logged | Both were dropped silently |
| 36 | R2 F10 | A start that finds its schedule paused records nothing | It was recorded as a skip |

Rows marked (new) were found while writing this contract and have no
finding number. Rows 23 to 27 come from a security review and the owner's
rulings D6 to D10 of 2026-12-12. Rows 28 to 36 come from a second review of
that day ("R2") and the owner's rulings D11 and D12 of that day.
