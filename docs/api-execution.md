# mangest API: bound execution of approved runs (proposed)

Date: 2026-12-17. Status: **proposed, not ruled.** This is the shared API
delta for bound execution. It adds to `docs/api-slice-7.md` and `docs/api-slice-8.md`
and wins only where it says **Replaces**. Until the owner rules and the
integrity gate (section 14) passes, D9 stays the contract in force, and no
page, README or release note may say that approvals bind code.

**Reading this file.** Sections 18–23 are build notes in the order they were written.
Later corrections supersede earlier implementation notes, not the published
contract. For the offline upgrade preview see 22.1; for who may approve a
target change see 23. A successful preview does not migrate the database,
restore executable snapshots or authorize a held schedule.

B1–B3, H4–H6, M7–M10 and the Low items are findings of an earlier review of
the design. Section 16 maps each one to a rule.

Labels: **[Owner …]** ruled by the owner; **[Assumption]** a conservative
working assumption, recorded and open for the owner; **(proposed)** this contract's own choice. A rule with no label is a
consequence of the ones above it.

Nothing in this file changes runs or schedules outside a `require_approval`
environment, or custom runs (still refused there, D1, D11).

---

## 1. Ruling D15 (proposed, replaces D9)

> **D15. Replaces D9 (`api-slice-7.md:28`, `:215-227`).** An approval covers
> one **revision**:
>
> - the task version;
> - the repository's files at the commit of mangest's last **complete**
>   sync before the request (mangest keeps a copy of those files);
> - a followed inventory file in another repository, at its commit then;
> - the **binding**: each chosen server with its environment, connection,
>   address, port, login user, key file setting, become setting, groups,
>   credential references with their value versions, and confirmed host
>   key;
> - the values (with the value versions of credentials they name) and the
>   switches.
>
> A run started under the approval runs exactly that revision, or nothing.
> An approved schedule keeps running its revision while newer content waits
> for review, unless its environment says `suspend`. A change of target,
> identity or trust holds it. Newer code never runs in a `require_approval`
> environment until someone approves it who is neither the asker nor the
> saver of the task version. **mangest cannot tell who pushed a commit**,
> so the person who pushed it may be the approver. The Git host still
> governs what is pushed, and mangest never writes to it.

That last part resolves M10. The review shows the commit's author as Git
reports it, labelled "from Git, not checked by mangest" (stage S3, built:
section 20.1).

## 2. Terms

| Term | Meaning |
|---|---|
| Revision | What one approval covers (D15) |
| Snapshot | mangest's copy of a repository's files at one commit, with no `.git`, under `<data>/revisions/<token>/files`. Shared by every request for the same repository and commit |
| Binding | The canonical record of the launch inputs mangest controls (section 5). Stored on the request. Holds no secret value |
| Complete sync | A sync whose follow-up reads (followed inventory files, task files) all ran at the synced commit under the locks of section 4.1. Recorded as `repositories.inputs_commit` |
| In force | The approved revision a schedule runs (`task_schedules.in_force_approval_id`) |
| Candidate | A pending request of `role` `candidate` for newer content on a schedule that has a revision in force |
| Fallback | The previous **verified** revision, kept only while the revision in force is a promoted, not yet verified candidate |
| Verified | A revision that had at least one `succeeded` run on that schedule while in force |
| Hold | The schedule does not start until a person acts. `enabled` is untouched and `next_run_at` is `null`. A hold is not a pause |
| Handed | A bound run that passed the last guard (section 6.4). Its Ansible process may have started. Recorded as `runs.handed_at` |

## 3. Defaults (conservative)

| Question | Default | Label |
|---|---|---|
| While newer content waits for review | `continue` (run the revision in force) | [Owner 4C] |
| Can it be changed | Per environment: `continue` or `suspend` | [Owner 4C] |
| Newer code without approval in a `require_approval` environment | Never | [Owner 4C] |
| Does a bound start fetch from Git | No. A bound start never syncs | [Assumption] |
| What a request binds | The last complete sync (no fetch of its own) | [Assumption] |
| One-off request, task edited before approval | `409 task_changed`, as today | [Assumption] |
| Credential value replaced, host key confirmed again or changed, environment policy changed | Binding drift: a hold, never `continue` | [Assumption] |
| Clean failure (fallback allowed) | Only a run that was never handed | (proposed, resolves H4) |
| After one fallback occurrence | If it succeeds, the fallback is in force again. Otherwise the schedule holds | [Assumption] |
| Revocation and runs already handed | No implicit cancel. The answer lists them | [Assumption] |
| `approve` with an empty body | Refused (`422`, `review_token`) | [Assumption] |
| Approver leaves or changes role later | The decision stands | [Owner 2B] |
| Self-approval | Never where an environment needs a second person (D12 unchanged, the default `review_by` `second_person`). An environment may opt in to `review_by` `self`: the asker may then approve their own request, recorded as `independent: false`, and it never stands in for a second person's approval (section 19). Self-review is locked off on the host unless mangest is started with `--allow-self-review` (section 22) | [Owner 2B]; section 19 (proposed) |
| Approval by whoever changed the targets | A person who changed (or made mangest change) a server, followed file, credential value or host key that a schedule's request runs with, since the schedule's last independent approval, may not approve it independently (section 23) | [Owner 4C]; section 23 (proposed) |
| Legacy approved and pending schedules at upgrade | All hold with `legacy_approval`, with no catch-up | [Owner 1A] |
| Snapshot retention | Only while referenced (section 7), then deleted promptly | [Owner 3] |
| Machine accounts, CI identities, IAM changes | None | [Assumption] |

## 4. Request time

Applies to `POST /tasks/{id}/runs` into a `require_approval` environment, to
a schedule save that needs approval, to a candidate made at a start or after
a sync, and to `POST /schedules/{id}/request-review`. **Replaces**
`api-slice-7.md:178-182` (what the request holds) and `:190-193` (dedupe).

### 4.1 Locks and coherence (B2)

Lock order, everywhere, to avoid deadlock: the **inventory-file lock**
(`inventory.HoldFiles`) of each repository involved, in ascending repository
id; then the **task-file lock** (`lockRepoTasks`) of the task's repository;
then the **repository pin** (`repos.Pin`). Each repository is pinned in
turn, never two at once.

- **Sync (changed).** `POST /repositories/{id}/sync` and the launch sync of
  an unbound run hold the inventory-file and task-file locks across the
  sync, the re-read of followed files and the task-file read. When all
  three ran at commit C, the same call sets `repositories.inputs_commit = C`.
  If any step returned an error, `inputs_commit` is left unchanged.
- **Request.** It takes the locks in the order above, then requires all of:
  - `inputs_commit = commit_hash` for the task's repository (A);
  - every followed inventory file that supplies a chosen server is
    `status = 'read'` and `read_commit = A` (same repository), or, for a
    file in another repository R2, `read_commit = R2.commit_hash =
    R2.inputs_commit`.

  Otherwise it answers **`409 sync_incomplete`** and writes nothing.

### 4.2 Order (B3: no copying inside a write transaction)

1. All existing checks of "Run a task" up to the approval check, unchanged
   (`taskruns.go:171-206`).
2. **Capture**, outside any caller transaction, under the locks of 4.1:
   1. Build the binding from the live rows (section 5) and its internal key.
   2. Dedupe read: if a pending request has the same asker, task version,
      values, switches, snapshot commits and binding key, return it and stop
      (no copy).
   3. Find a `ready` snapshot for (repository, A). If there is none, export
      A into `<data>/revisions/.new-<token>`, compute its digest, and rename
      it to `<token>`. All of this happens outside any transaction.
   4. In one short transaction, insert the snapshot row (`ready`) if it is
      new, and a `revision_holds` row of kind `capture`. If the insert loses
      the `UNIQUE` race, delete the loser's folder after that transaction
      and hold the winner.
   5. Do the same for another repository's followed file at its commit.
   6. Release the locks.
3. **Record**, in the caller's transaction (schedule save, candidate, or a
   short one for a one-off run): recheck that each snapshot is `ready` and
   that the capture hold exists. Rebuild the binding from the live rows. If
   the key differs, retry the capture once, then answer `409 sync_incomplete`.
   Recheck dedupe. Insert the request with `snapshot_id`,
   `inventory_snapshot_id`, `binding_json`, `binding_key` and `role`, delete
   the capture hold, and record `task.run_approval_requested`.
4. If the copy fails (disk full, export error): **`409 revision_unavailable`**,
   with no request.

A schedule save cannot know whether it needs approval before its
transaction. It captures beforehand whenever any of its servers is in a
`require_approval` environment at that moment. If the transaction then finds
it needs approval and no capture exists (the environment switched on
meanwhile), it answers `409 sync_incomplete` and saves nothing.

## 5. The binding

`binding_json`, canonical: keys sorted, servers ordered by id, no
whitespace. It is internal. The API returns only the parts section 9 allows.

```json
{
  "v": 1,
  "repository": {"id": 3, "commit": "<A>"},
  "task": {"id": 12, "version": 4},
  "other_inventory": null,
  "servers": [{
    "id": 7, "name": "web-2",
    "environment_id": 2, "environment_policy_version": 5,
    "connection": "ssh", "address": "10.0.4.12", "port": 22,
    "ssh_user": "deploy", "ssh_key_path_set": true, "ssh_key_path": "/k/deploy",
    "uses_sudo": true, "groups": ["web"],
    "source": {"kind": "file", "inventory_source_id": 4, "path": "inventory/prod.ini", "read_commit": "<A>"},
    "ssh_credential": {"id": 9, "kind": "ssh_key", "value_version": 2},
    "become_credential": null,
    "host_key": {"fingerprint": "SHA256:…", "address": "10.0.4.12", "port": 22, "state": "confirmed"}
  }],
  "value_credentials": [{"id": 11, "value_version": 1}]
}
```

- `other_inventory`: `{"repository_id", "path", "commit"}` or `null`.
- Credential references come from the server, or from its inventory file
  when the file sets them, as at launch today.
- `environment_policy_version` moves whenever the environment's
  `require_approval` or `while_review_pending` changes. A toggle that goes
  off and back on is therefore drift (H5).
- `binding_key`: SHA-256 over `binding_json`, the values, the switches and
  the snapshot ids. It is internal, used for dedupe and the stale check, and
  **never returned**. It hashes ids and version counters, never a secret.

**Drift** is any difference between the request's binding and one rebuilt
from the live rows. The categories reported (never values) are `address`,
`port`, `user`, `key_file`, `become`, `connection`, `groups`, `environment`,
`policy`, `credential`, `credential_value`, `host_key`, `inventory_file`,
`added` and `removed`.

## 6. Launch

**Replaces** `api-slice-7.md:166` ("not checked for approval again"),
`:301` (`commit` "not pinned"), `:385-397` (the approved run reads the
current commit), and step 4 of "Each start" for approved schedules.

### 6.1 Approved one-off run (`POST /approvals/{id}/approve`, kind `run`)

1. The checks of "Approve" before the claim, unchanged.
2. **Claim** (`ClaimApprove`, one write transaction): expire; `pending`; not
   self-approval; task still at the version (`task_changed` otherwise);
   `review_token` valid (section 8.2; checked **inside** the claim, M8);
   unknown accepted (S3); snapshots `ready`; live binding key equals
   `binding_key`, else `409 approval_inputs_changed` and the request stays
   `pending`. Then mark `approved` and insert a `launch` hold with a random
   claim id.
3. Asker's rights checked live (`askerScope`), unchanged.
4. **No sync.** The run's files are copied from the snapshot into the run
   folder by a `runs.Source` over the snapshot. Another repository's followed
   file comes from its snapshot. The definition is `task_versions` row N.
   The manual servers' Ansible inventory is built from the binding; a
   followed file's hosts come from the file in the copy (same commit, by
   4.1). `use_last_commit` has no effect on a bound start; it is kept as
   asked.
5. Digest the **run's copy** and compare it with the snapshot's digest. A
   mismatch marks the snapshot `damaged`, the run ends `failed` with reason
   `ansible_error` and the note "mangest's copy of the approved files had
   changed, so nothing ran.", and the request is cancelled by mangest with
   the note "Ask again." This is detection of an accidental change, not
   protection against a playbook running as mangest's own user.
6. **Last guard** (6.4).
7. On success, `Finish` as today. On any refusal before the guard, use
   `RevertPending` as today (it does not touch a `revoked` request). The
   `launch` hold is deleted when `runs.Start` returns.

### 6.2 Each start of a schedule that needs approval

**Replaces** step 3 of "Each start" (`api-slice-7.md:535-556`) and the
`approved` row at `:490`.

1. Steps 1 and 2 (late; who it runs as) are unchanged.
2. No revision in force: hold (`legacy_approval` if the upgrade flagged it,
   otherwise `awaiting_approval`), make a request (section 4), and skip.
3. **B1.** The start's servers, values and switches come from the in-force
   approval row, never from the schedule row. If the schedule row differs
   from that approval row, hold with `inputs_changed` and make a fresh
   request. This cannot happen through `PATCH` (6.3); the check catches
   any other path.
4. **Claim** (one write transaction): the schedule is enabled with an empty
   `hold_reason`; `in_force_approval_id` is still the one read; that
   approval is `approved` (not `revoked`); its snapshots are `ready`; the
   live binding key equals its `binding_key`. Insert a `launch` hold. Drift
   → no hold inserted; the schedule holds with `inputs_changed`, and a
   candidate is made from the live state (section 4) if the repository's
   last sync is complete. There is never a `continue` for drift.
5. **Content drift** (observed `inputs_commit` ≠ A, or task version ≠ N, and
   no binding drift):
   - `continue`: run the revision in force, and make sure one candidate
     request exists for the newest complete sync;
   - `suspend` (S2): skip with `newer_content_suspended` and make the
     candidate. A schedule with servers in several environments suspends if
     any of them says `suspend`.
   A change that mangest guesses is documentation only (such as `README.md`)
   is still a candidate. It is labelled, never auto-accepted.
   A schedule has at most one pending candidate. A newer one cancels the
   older one (note `superseded`, `superseded_by` set), in the transaction
   that records the newer one. D3 expiry applies. An expired candidate is
   made again at the next start that observes the same content. Its asker
   follows D6 (`askerAtStart`, unchanged). Candidates are also made after a
   person's sync or task edit, which replaces `ReaskStale` with a check of
   the commit, the task version and the binding.
6. Steps 4 to 7 of 6.1 (copy, digest, guard). The run records `approval_id`
   and `revision_role` (`approved`, `candidate` or `fallback`). When the last
   complete sync is newer than A, the run gets the note: "Git had a newer
   commit B at the last sync (T); this run used the approved commit A."

### 6.3 Schedule edits, pauses and policy changes (B1, H5)

In the same transaction as the change, **clear** `in_force_approval_id`,
`fallback_approval_id` and `in_force_verified`, then release whatever is
no longer referenced (section 7), when any of these happen:

- a `PATCH` that needs approval again (`api-slice-7.md:495-507`, unchanged
  list: anything but `name` and pausing), including turning it on again;
- a pause, by a person or by mangest (Q3);
- the schedule no longer needs approval (its environments switched off, or
  its servers left them);
- an admin revokes the approval in force.

The last case is checked by a sweep that runs after every change that can
loosen the rule, **independently of webhooks** (`watchApproval` only runs
when webhooks are configured). The sweep runs after environment `PATCH`,
server `PATCH` and `DELETE`, a sync, at each start, and at mangest's start.
A toggle that goes off and on is also caught by
`environment_policy_version`. A cleared revision is **never revived**: the
next time approval is needed, it is a fresh request.

### 6.4 The last guard (M9)

`runs.Start` gets an optional `Handoff func(ctx, runID) error`, called after
the files and inventory are prepared and immediately before Ansible's
process starts. For a bound run, the handoff is one write transaction that
requires all of:

- the approval is `approved`, and is not `revoked`;
- for a schedule: still enabled, `hold_reason` empty, and still in force
  (or the fallback, for a fallback run);
- the live binding key equals the bound key;
- the person the run runs as still has an enabled account, a role in the
  project, the task's right and the protected environments' right (Owner
  2B; section 22), read while the guard's write transaction holds the lock;
- the `launch` hold exists.

It then sets `runs.handed_at`, `runs.approval_id` and `revision_role`, and
marks the hold `handed`. If a check fails, the run ends `cancelled` with
the note "Stopped before Ansible started: the approval was revoked, the
schedule was paused or changed, or the person it runs as may no longer run
it, so nothing ran." Nothing runs. A refusal at the guard is a clean,
never-handed run.

## 7. Snapshots and retention [Owner 3]

**Referenced** snapshots are the only ones kept:

- by a `pending` request (`snapshot_id` or `inventory_snapshot_id`);
- by a `kind = 'run'` request that is `approved` with `run_id IS NULL` (the
  claim window);
- by a schedule's `in_force_approval_id` or `fallback_approval_id`;
- by a `revision_holds` row (`capture` or `launch`).

References are **derived by query**, not counted. The draft's
`revision_uses` table is dropped. A path that forgets to release only keeps
files longer, and the next sweep catches it. A path cannot delete files
that are still referenced.

- **Release.** In the write transaction that removes a reference, run the
  release query: each `ready` snapshot with no reference becomes `released`,
  with `released_at`, and `project.revision_released` is recorded with the
  commit and the repository (never a digest). Its folder is deleted after
  the commit. A claim needs `ready`, and both take the write lock, so they
  cannot interleave.
- **Sweep** at mangest's start, after a repository delete, and after any
  release:
  - remove every `.new-*` folder;
  - remove every folder with no row, or whose row is `released`;
  - delete `capture` holds, and `launch` holds that were never handed (a
    handed one belongs to a run that `runs` already ends as `restarted`);
  - mark `ready` rows whose folder is missing as `missing`, and hold their
    schedules with `revision_unavailable`;
  - run the release query.
- **Repository delete.** In the same transaction, mark that repository's
  snapshots `released`, then sweep after the commit.
- **Restore from backup.** Backups hold no snapshots, so the start sweep
  marks the rows `missing` and the schedules hold.
- No archive and no grace period. Git owns history. The request rows keep
  `commit_hash` and `binding_json`, and the trail keeps its events.
- **No disk budget** in this contract. A failed copy fails closed
  (`revision_unavailable`).

## 8. Calls

Paths are under `/api/projects/{p}` as in slice 7. Errors use the slice-1
error shape.

### 8.1 `GET /approvals/{id}/review` (S1 minimal, S3 full)

Who may see it: the asker; an admin; or someone who passes steps 1, 3 and 4
of "Who may approve". Anyone else gets `403 forbidden`, with no addresses.

```json
{
  "review_token": "r_6Yb…",
  "expires_at": "2026-12-17T10:15:00Z",
  "as_of_sync": {"commit": "<A>", "synced_at": "…", "complete": true},
  "baseline": {"approval_id": 40, "commit": "<A0>", "task_version": 3} ,
  "candidate": {"approval_id": 41, "commit": "<A>", "task_version": 4, "author_from_git": "…"},
  "actual": {"commit": "<last complete sync>", "binding_matches_candidate": true},
  "targets": [{"server_id": 7, "name": "web-2", "fields": [{"field": "address", "baseline": "10.0.4.12", "candidate": "10.0.4.31", "actual": "10.0.4.31", "provenance": "inventory/prod.ini at <A>"}], "flags": ["same_name_different_endpoint"]}],
  "identity": [{"server_id": 7, "credential": "deploy-key", "role": "login", "change": "value_replaced", "when": "…", "by": "…"}],
  "sections": [],
  "unknown": [{"what": "group_vars/vault.yml", "why": "encrypted"}],
  "not_bound": "The Ansible version, collections installed on this machine, the process environment and lookups at run time are not part of an approval.",
  "not_evaluated": "mangest compared files and settings. It did not run Ansible, so it cannot say what the playbook will do."
}
```

- **S1** returns `as_of_sync`, `baseline`, `candidate`, `actual`, `targets`
  (bound values, with no baseline comparison), `identity`, `not_bound` and
  `not_evaluated`. In S1, `sections` is empty. When there is a baseline,
  `unknown` holds one item: `{"what": "changes since the approved revision",
  "why": "not compared in this version"}`.
- **S3** fills `sections` (code paths added, removed and modified; variable
  **key names**; config; "variables only"; "Git has newer commits; they do
  not change what this schedule runs, as of the last sync at T"). Labels such
  as "documentation only" are guesses and never change what is required.
- **Never returned:** credential values, vault contents, variable values,
  any file digest, `binding_key`, snapshot `digest`, SSH key material, or
  the key file path (only "set, changed or unchanged").
- `review_token`: a random 128-bit id, base64url, prefix `r_`. It is stored
  server-side in `approval_reviews` with the viewer, the approval, the
  baseline approval id and the live binding key at that moment. It is
  **not** a digest. It lasts 15 minutes **(proposed)**. Each `GET` makes a
  new one.

### 8.2 `POST /approvals/{id}/approve` (changed)

Body: `{"review_token": "r_…", "accept_unknown": false, "note": "…"}`.

- `review_token` is **required**. With `{}` or a missing token, the answer is
  `422 validation_error` on `review_token`, "Open the review first, then
  approve.", and nothing is decided. Unfrozen callers are updated in the
  same change (section 11). **Order (as built):** the token's presence is
  checked last before the claim, after every refusal of "Approve" that does
  not need it (`approval_not_found`, `forbidden`, `approval_not_pending`,
  `self_approval_forbidden`, `changed_target_forbidden` (section 23),
  `environment_forbidden`, `task_changed`,
  `requester_forbidden`, D13/D14). A request that cannot be approved at all
  says why first; nothing is ever decided without a valid token, because the
  claim checks the token itself.
- The token is checked inside the claim transaction. It must exist, belong
  to this approval and this caller, and be unexpired. The baseline (the
  schedule's in-force approval id) and the live binding key must be
  unchanged since it was issued. Otherwise the answer is **`409
  review_stale`** with `details.review_token` (a new one), and nothing is
  decided. A sync that changes nothing bound does not make it stale (M8).
- If `unknown` is non-empty and `accept_unknown` is not `true`: **`409
  review_unknown_not_accepted`**.
- **Kind `schedule`:** approving a first request (or a fresh one after a
  hold) puts it in force: `in_force_approval_id` is set, `in_force_verified`
  is 0, and `hold_reason` is cleared. Approving a candidate is **promotion**
  (S1 replaces the old revision and releases it; S2 keeps it as the
  fallback when it is verified). This happens in the claim transaction, gives
  the schedule its next start counted from now if it is enabled, and records
  `task.schedule_promoted`. A start that claimed the old revision before the
  promotion committed runs the old one. Nothing ever promotes by itself.
  The approval of a schedule's request needs the schedule's live binding to
  match the request's binding (else `409 approval_inputs_changed`, and it
  stays pending).

### 8.3 `POST /approvals/{id}/revoke` (S2, new)

`admin` only. Body `{"note"}`, required, 1 to 500 characters.

- Only an `approved` request may be revoked. A pending one gets `409
  approval_not_pending`; use Reject. Status becomes `revoked`. It stays
  `revoked`, and someone must ask again.
- In the same transaction: any schedule with this approval in force or as
  its fallback clears it and holds with `revoked`, and the release query
  runs. Starts not yet past the guard are refused by it.
- **No implicit kill.** The answer is `200 {"approval": …, "started_runs":
  [{"run_id", "status"}]}`, listing runs with this `approval_id` and
  `handed_at` set that are still `running`. The page links each one to
  Cancel.
- Event `task.run_approval_revoked`.

### 8.4 `GET /review-queue` (S1)

`operator` or `admin`. Body `{"items": [{"kind": "held_schedule" |
"request" | "candidate", "schedule_id", "approval_id", "reason", "since",
"may_see_details", "eligible_approvers"}]}`. Without the rights of 8.1, an
item carries counts only ("2 servers in Production"), not server names.
`eligible_approvers` (S2) is the number of people who could approve it now.
When it is 0, the page says so. mangest never downgrades the rule to
unblock it.

### 8.5 `POST /schedules/{id}/request-review` (S1)

`admin`. It makes a fresh request at the last complete sync (section 4). The
asker is chosen as at a start (D6: the saver of a newer task version, else
`run_as_user_id`). The admin who clicked is not the asker, so a second
admin may approve it, and asking does not make them a changer (23.2). Its
events (the old request cancelled, the fresh request, the new hold reason)
are recorded as mangest's, as before
[`TestChangerConflictOutlivesNewRequestsAndRestarts`]; the trail does not
name the admin who clicked (O12). `409 sync_incomplete` and `409
revision_unavailable` apply. The answer is 200 with the schedule.

Only a schedule that cannot start as it is may ask (repair of the second
review, finding 3): one that needs approval and is held, or has nothing in
force. A schedule that runs its approved revision unheld gets `409
schedule_not_held`, and one that needs no approval `409
approval_not_needed`; nothing changes. The check, the fresh request and
the new reason are one transaction. When no request can be made (`409
sync_incomplete`), nothing is written: a recovery hold (`uncertain_state`,
`run_stopped`) or a legacy hold keeps its reason and its request. Only a
fresh request turns a hold into `awaiting_approval`
[`TestRepairRequestReviewRefusesARunningSchedule`,
`TestRepairRequestReviewKeepsTheHoldWhenNoRequestIsMade`].

Two schedule fixes of the same review: a pause or a new name never makes a
request, even for a schedule that needs approval and was never asked for,
so a pause always saves [`TestRepairPauseAndRenameNeverAsk`]. And
`approval.status` is `approved` only for the approval in force: an approved
request whose revision was cleared (pause, rule off, a hold whose fresh
request could not be made) shows as never asked, `pending` with
`approval_id` null [`TestRepairClearedApprovalIsNotShownApproved`].

### 8.6 `GET /approvals?status=` (changed)

The filter accepts `revoked` (M7).

### 8.7 Environment `PATCH` (S2)

New field `while_review_pending`: `continue` or `suspend`. It is accepted
only with `require_approval` `true` (otherwise `422`). Any change bumps
`policy_version` and is recorded in `environment.updated`. A move from
`suspend` to `continue` revives nothing that was cleared.

### 8.8 CLI `mangest upgrade-impact --data <dir>` (S1)

It opens the database with `mode=ro&immutable=1`. If a non-empty `-wal`
file exists, it refuses with "Stop mangest first." It never migrates and
writes nothing. It prints, by project, the schedules that will hold and the
requests that will be cancelled. It uses the same predicate as the
migration (section 10.2).

## 9. Objects

**Approval** adds:

| Field | Rule |
|---|---|
| `status` | Adds `revoked` |
| `role` | `request` or `candidate` |
| `revision` | `{"commit", "synced_at", "task_version", "files": "kept"\|"released"\|"missing"\|"damaged"\|"none", "other_inventory": {"repository_id", "path", "commit"}\|null}`. `none` for a legacy request |
| `binding_summary` | `[{"server_id", "name", "environment"}]` only |
| `superseded_by` | The candidate id that replaced it, or `null` |
| `revoked_by`, `revoker_name`, `revoked_at`, `revoke_note` | Set when `revoked` |
| `may_decide` | Also requires a `kept` revision |
| `commit` | **Replaces** `:301`. It is the revision's commit, and the run is bound to it |

**Schedule** adds (M7: `approval` keeps its meaning):

| Field | Rule |
|---|---|
| `approval` | Describes the **in-force** approval when there is one. A pending candidate never appears here. With no revision in force, it is the latest request, as today. `approval.status` adds `held`, shown when `hold_reason` is not empty |
| `revision` | `{"in_force": {"approval_id", "commit", "task_version", "verified"}\|null, "candidate": {"approval_id", "status", "commit", "task_version"}\|null, "fallback": {"approval_id", "commit"}\|null}` |
| `hold_reason` | `""`, `legacy_approval`, `awaiting_approval`, `inputs_changed`, `newer_content_suspended` (per start: a skip reason, not a hold), `candidate_failed`, `uncertain_state`, `run_stopped`, `revision_unavailable` or `revoked` |
| `hold_message` | One plain sentence for that reason |
| `newer_content` | `true` when the last complete sync differs from the revision in force in commit or task version |

An approved schedule with a pending candidate shows `approval.status`
`approved` and a non-null `next_run_at`.

**Run** adds `approval_id` (or `null`), `revision_role` (`approved`,
`candidate`, `fallback` or `null`) and `handed_at` (or `null`).

**Environment** adds `while_review_pending` and `policy_version` (S2).

## 10. Data model: migration `0032_bound_execution`

It is mirrored as section `-- 0032` in
`docs/data-model/data-model.sql`. The check script's
section list (`docs/data-model/check.py`, the `assert out_sections == [...]`
line) gains `"0032"`, with assertions for 10.2.

### 10.1 Schema

```sql
CREATE TABLE revision_snapshots (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id    INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
	-- No foreign key: a repository delete releases its snapshots first.
	repository_id INTEGER NOT NULL,
	commit_hash   TEXT    NOT NULL CHECK (length(commit_hash) >= 7),
	token         TEXT    NOT NULL UNIQUE CHECK (token GLOB '[0-9a-f]*' AND length(token) = 32),
	digest        TEXT    NOT NULL,          -- internal, never returned
	state         TEXT    NOT NULL DEFAULT 'ready' CHECK (state IN ('ready', 'released', 'missing', 'damaged')),
	created_at    TEXT    NOT NULL,
	released_at   TEXT,
	CHECK ((state = 'released') = (released_at IS NOT NULL))
);
CREATE UNIQUE INDEX revision_snapshots_one_ready ON revision_snapshots (repository_id, commit_hash) WHERE state = 'ready';

CREATE TABLE revision_holds (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	snapshot_id INTEGER NOT NULL REFERENCES revision_snapshots (id),
	kind        TEXT    NOT NULL CHECK (kind IN ('capture', 'launch')),
	claim       TEXT    NOT NULL,
	run_id      INTEGER,
	handed_at   TEXT,
	created_at  TEXT    NOT NULL,
	UNIQUE (snapshot_id, kind, claim)
);

CREATE TABLE approval_reviews (
	id                   INTEGER PRIMARY KEY AUTOINCREMENT,
	approval_id          INTEGER NOT NULL REFERENCES run_approvals (id) ON DELETE CASCADE,
	token                TEXT    NOT NULL UNIQUE,
	viewer_id            INTEGER NOT NULL REFERENCES users (id),
	baseline_approval_id INTEGER,
	live_binding_key     TEXT    NOT NULL,   -- internal
	created_at           TEXT    NOT NULL,
	expires_at           TEXT    NOT NULL
);

-- run_approvals: table rebuild (the status CHECK gains 'revoked').
-- New columns:
--   snapshot_id           INTEGER REFERENCES revision_snapshots (id)
--   inventory_snapshot_id INTEGER REFERENCES revision_snapshots (id)
--   binding_json          TEXT NOT NULL DEFAULT ''
--   binding_key           TEXT NOT NULL DEFAULT ''
--   role                  TEXT NOT NULL DEFAULT 'request' CHECK (role IN ('request', 'candidate'))
--   superseded_by         INTEGER
--   revoked_by            INTEGER REFERENCES users (id)
--   revoker_name          TEXT NOT NULL DEFAULT ''
--   revoked_at            TEXT
--   revoke_note           TEXT NOT NULL DEFAULT ''
--   CHECK (status <> 'revoked' OR (revoked_at IS NOT NULL AND revoke_note <> ''))
-- Every existing column, constraint and both indexes are kept.

ALTER TABLE repositories   ADD COLUMN inputs_commit TEXT NOT NULL DEFAULT '';
ALTER TABLE credentials    ADD COLUMN value_version INTEGER NOT NULL DEFAULT 1 CHECK (value_version >= 1);
ALTER TABLE environments   ADD COLUMN while_review_pending TEXT NOT NULL DEFAULT 'continue'
	CHECK (while_review_pending IN ('continue', 'suspend'));
ALTER TABLE environments   ADD COLUMN policy_version INTEGER NOT NULL DEFAULT 1;
ALTER TABLE task_schedules ADD COLUMN in_force_approval_id INTEGER REFERENCES run_approvals (id) ON DELETE SET NULL;
ALTER TABLE task_schedules ADD COLUMN fallback_approval_id INTEGER REFERENCES run_approvals (id) ON DELETE SET NULL;
ALTER TABLE task_schedules ADD COLUMN in_force_verified INTEGER NOT NULL DEFAULT 0 CHECK (in_force_verified IN (0, 1));
ALTER TABLE task_schedules ADD COLUMN hold_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE task_schedules ADD COLUMN legacy_hold INTEGER NOT NULL DEFAULT 0 CHECK (legacy_hold IN (0, 1));
ALTER TABLE runs           ADD COLUMN approval_id INTEGER;
ALTER TABLE runs           ADD COLUMN revision_role TEXT CHECK (revision_role IN ('approved', 'candidate', 'fallback'));
ALTER TABLE runs           ADD COLUMN handed_at TEXT;
```

`inputs_commit` starts at `''`. After the upgrade, the first request on each
repository needs a fresh sync (`409 sync_incomplete`). That is fail closed
and intended.

### 10.2 Upgrade, in the migration itself (Owner 1A, H6)

So that nothing can run between the migration and a first-start step, the
holds are written by the migration SQL:

1. Every `pending` request is cancelled, with `decided_at` set to now and
   the note "Approvals now cover the exact code and servers. Ask again." So
   is every `kind = 'run'` request that is `approved` with `run_id IS NULL`.
2. Every schedule that **needs approval now** (a server id in
   `server_ids_json` is in an environment with `require_approval = 1`) gets
   `hold_reason = 'legacy_approval'`, `legacy_hold = 1` and `next_run_at =
   NULL`. That covers approved, pending, rejected and expired schedules,
   and those that were never asked. `enabled` is untouched.
3. Schedules that do not need approval are untouched.

At the first start, Go records `task.run_approval_cancelled` and
`task.schedule_held` (actor `mangest`) for each row flagged in step 1 or 2,
then clears `legacy_hold`. It logs one line with both counts. It never
catches up a missed start.

## 11. Events

| Action | Changes |
|---|---|
| `task.run_approval_revoked` | `approval_id`, `kind`, `schedule`, `note`, `started_runs` (ids) |
| `task.schedule_held` | `schedule`, `hold_reason` `[old, new]` |
| `task.schedule_promoted` | `schedule`, `approval_id` `[old, new]`, `commit` `[old, new]`, `task_version` `[old, new]` |
| `task.schedule_fell_back` | `schedule`, `approval_id` of the fallback, `failed_run_id` |
| `task.schedule_revision_cleared` | `schedule`, `why` (`edited`, `paused`, `not_needed`, `revoked`) |
| `project.revision_released` | `repository`, `commit`. Actor `mangest`. Never a digest |

## 12. Errors

| Status | Code | When |
|---|---|---|
| 409 | `sync_incomplete` | The last sync's follow-up reads did not all finish at its commit, a followed file in use is not `read` at it, the task is read from a file that the last sync could not read (section 22), or the live state moved during capture. "mangest's last sync of this repository did not finish reading its files. Sync it again, then ask again." |
| 409 | `revision_unavailable` | The snapshot could not be made, or is `missing` or `damaged` |
| 409 | `approval_inputs_changed` | Drift at approve, at a start, or at the guard. `details.changes`: `[{"server_id", "what"}]` with the categories of section 5. No values |
| 409 | `review_stale` | The token is unknown, expired, another viewer's, or its baseline or live binding moved. `details.review_token` is a new one |
| 409 | `review_unknown_not_accepted` | `unknown` is non-empty and `accept_unknown` is not `true` |
| 422 | `validation_error` (`review_token`) | `approve` without a token |
| 409 | `approval_not_pending` | Revoke of a request that is not `approved`. Approve of a superseded candidate (`details.status` `cancelled`) |
| 409 | `changed_target_forbidden` | Approve of a schedule's request by someone who changed what it runs on since its last independent approval, where self-review is not allowed (section 23). "You changed a server, login, credential or host key this schedule runs with since it was last approved, so someone else has to approve it: another admin, or an operator who may run in protected environments." |

## 13. Fallback and failure (S2; resolves H4)

This applies only while the revision in force is a promoted, unverified
candidate, or to a fallback run. A first approval, or a fresh one after a
hold, not verified yet has its own rows below (review finding 5,
section 22.5).

| Run ended | Then |
|---|---|
| `succeeded` | Candidate run: verified, and the fallback is released. Fallback run: the fallback is back **in force** (still verified), and the failed candidate is released. A new candidate is made from the newest complete sync, to be reviewed again |
| `handed_at IS NULL` (never handed: prepare error, guard refusal, digest mismatch) | **Clean.** The next eligible cron occurrence (never an immediate retry) runs the fallback, if it is not revoked, has no drift, is intact and the run-as rights hold. If no fallback is eligible, hold with `candidate_failed` |
| `cancelled` by a person | Hold with `run_stopped` ("Someone stopped the run. Check the servers, then approve again or resume."). This is distinct from a failure |
| Anything else handed: `failed` (any reason), `timed_out`, `restarted`, unknown | Hold with `uncertain_state`. No fallback, no retry |
| A fallback run that fails, clean or not | Hold with `candidate_failed` (clean) or `uncertain_state` |
| First or fresh approval, not verified: `succeeded` | Verified. Nothing else changes |
| First or fresh approval, not verified: never handed (prepare error, guard refusal, digest mismatch) | **Clean.** No hold; the next cron occurrence runs it again, as before. It has no fallback |
| First or fresh approval, not verified: `cancelled` by a person, handed or not | Hold with `run_stopped` |
| First or fresh approval, not verified: anything else handed (`failed` for any reason, `timed_out`, `restarted`, unknown) | Hold with `uncertain_state`. No retry, no fallback. A run that recorded no change is no evidence that nothing changed |

Every message about fallback says: "Running the previous revision does not
undo what the failed run changed on the servers." mangest never says a host
was rolled back.

Runs of a **verified** revision that fail behave as today: the schedule
does not hold. This is open question O1 for the owner.

## 14. Stages and the integrity gate

| Stage | Phase | Ships |
|---|---|---|
| **S1 binding** | binding | Migration 0032 (whole), snapshot store, coherent capture (4.1), bound one-off launch, bound schedule start with `continue`, candidate requests, simple promotion (no fallback), clearing (6.3), last guard, minimal review and required token, review queue, `request-review`, `upgrade-impact`, legacy holds. The callers below are updated |
| **S2 policy** | policy | `while_review_pending` and `suspend`, fallback and the outcome table (13), verification, revoke, `eligible_approvers` |
| **S3 impact** | impact | Full review sections, `accept_unknown` for real unknowns, labels, Git author, stale-review UI |
| **S4 evidence** | evidence | Execution audit and manifest. No sandbox claims |

**Integrity gate:** S1 is merged and its tests pass together before anything
says that approvals bind code. Until then D9 stands. S2 and S3 depend on S1's
schema and nothing else. If a stage is late, the stage before it still fails
closed: without S2, drift holds and content continues; without S3, the
review says the changes were not compared, and approval needs
`accept_unknown`.

## 15. Checks

These hold for every stage of section 14:

1. No bound launch path calls `repos.Export`, `Pin.Scan`, `Pin.Sync` or
   `CopyRepository`.
2. Every deletion of a snapshot folder follows a committed `released`, or
   is a sweep of a folder that has no `ready` row.
3. No response carries `digest`, `binding_key` or a key file path.
4. Pause and revoke are checked at the claim and at the guard.
5. No `git` command writes to the checkout or the remote for a snapshot.
6. The lock order of 4.1 holds at every taker of these locks.
7. Verify: `scripts/check-alpha.sh --fast`, plus `-race` on
   `internal/approvals`, `internal/schedules`, `internal/runs`,
   `internal/api` and `internal/revisions`.

## 16. Finding map

| Finding | Resolved by |
|---|---|
| B1 edit or re-enable runs under the old approval | 6.2 step 3, 6.3 |
| B2 mixed revision | 4.1, `inputs_commit`, `read_commit` checks |
| B3 copy inside a write transaction | 4.2 capture before the transaction, capture hold |
| H4 clean failure too broad | 13: clean means never handed |
| H5 an old revision revived | 6.3 clearing, the sweep, `policy_version` |
| H6 legacy pending schedules lost | 10.2 step 2 holds every guarded schedule |
| M7 old clients see a running schedule as waiting | 9 Schedule `approval`, `held`, filter |
| M8 the stale check too broad, in the wrong place | 8.1 a server-side random token, 8.2 checked in the claim |
| M9 revoke and guard order | 6.4 `Handoff`, `handed_at`; 8.3 approved only |
| M10 D15 overclaims | D15 wording, Git author unchecked |
| Low: stale inputs | `as_of_sync`, note on runs |
| Low: tamper | 6.1 step 5, digest of the run's copy, "accidental change" wording |
| Low: race loser, repository delete, `upgrade-impact` read-only | 4.2.4, 7, 8.8 |
| Review finding 4: the changer of a target approves the fresh request | 23: `target_changes`, the review window, `changed_target_forbidden` (tests: `internal/api/changer_test.go`) |

## 17. Open for the owner

These defaults stand until the owner rules:

- **O1.** Failed runs of a verified revision do not hold (13).
- **O2.** After a successful fallback, the fallback stays in force.
- **O3.** A credential value rotation and a host key re-confirmation are
  drift, so every rotation needs a review.
- **O4.** Revocation never cancels a handed run.
- **O5.** The approve body break, with no grace period.
- **O6.** D15's wording on who pushed.
- **O7.** The review token lasts 15 minutes.
- **O8.** D10 still lets an admin switch the rule off. In this contract,
  switching it off clears revisions. A self-review mode is now proposed
  (section 19), with a host-side lock against turning it on, on by default
  (`--allow-self-review` lifts it; section 22). That lock does **not** stop D10: an admin can still
  switch `require_approval` off, move a server out, or unprotect an
  environment. Whether a locked host should also refuse those is for the
  owner. Pipeline identities stay out of this contract.
- **O9.** A recovery hold (`uncertain_state`, `run_stopped`,
  `candidate_failed`, `revoked`, `independent_review_required`) makes no
  request by itself; an admin asks for a fresh review. Whether mangest
  should ask at once instead is for the owner.
- **O10.** Changing `review_by` does not move `policy_version`, so it does
  not hold schedules approved by a second person (section 19).
- **O11.** The changer of a target is left out of a schedule's fresh
  request (section 23), but not out of a one-off run's, nor for a change of
  an environment's rule, nor where no person caused the change (a sync by a
  Git webhook or a schedule; the pusher stays unknown, D15). Whether any of
  those should also leave someone out is for the owner.
- **O12.** `request-review` records its events as mangest's (8.5), so the
  trail does not name the admin who asked. Whether that admin should be
  the actor of the hold-reason event (never the asker of the request) is
  for the owner.

## 18. Implementation status: binding phase (S1, partial)

Date: 2026-12-17. **The integrity gate (14)
has not passed.** The policy phase (section 19) built the review token, the
review endpoint and the queue. Section 22.1 adds `mangest upgrade-impact`.
D9 stays in force until the integrity gate passes.

### Built (tests in brackets)

- Migration `0032` as in 10.1 and 10.2, mirrored in the `.sql` and
  checked by the checker [`docs/data-model/check.py`, section 0032].
- `internal/revisions`: capture outside any transaction with a capture
  hold, release by query, sweep, snapshot source, digest, binding and
  drift categories [`internal/revisions`, `TestBoundCaptureHoldsNoWriteTransaction`].
- Coherence (4.1): a person's sync holds the followed files' lock, then the
  task files' lock, across the sync and its reads, and records
  `inputs_commit`. A request takes the same locks [`TestBoundRequestWaitsForTheSyncsReads`,
  `TestBoundRequestNeedsACompleteSync`, `TestBoundFollowedInventory`].
- Bound one-off launch (6.1): no sync, the snapshot's files, the task
  definition at the approved version, digest of the run's copy, last guard
  [`TestBoundOneOffRunsTheApprovedCommit`, `TestBoundOneOffSurvivesRewrittenHistory`,
  `TestBoundLastGuard`].
- Bound schedule start (6.2) with `continue`, candidates, promotion,
  clearing (6.3), the not-needed sweep without webhooks, legacy holds and
  their first-start events, and `POST /schedules/{id}/request-review`
  [`TestBoundScheduleRunsTheApprovedCommit`, `TestBoundEditAndReenableClear`,
  `TestBoundRuleOffAndOnNeverRevives`, `TestBoundLegacyEventsOnce`].
- Drift on address, groups, become, credential, credential value, host key
  re-confirmation, environment policy, and removal [`TestBoundDriftNeverRuns`,
  `TestApproveRefusesDrift`, `TestApproveRefusesIdentityAndTrustDrift`].
- `policy_version` moves with `protected` or `require_approval`;
  `value_version` moves when a credential's value is replaced.
- The approvals filter accepts `revoked`. The page knows `held`.

### Where the code differs from sections 1 to 17

- `run_approvals.legacy_cancel` (not in 10.1) flags the requests the
  migration cancelled, so the first start records their events once.
- `approval.status` is `held` only for a hold reason other than
  `awaiting_approval`. A schedule waiting for its first approval still says
  `pending`, as existing clients expect.
- Connecting a repository records its first clone as a complete sync: it
  has no followed file and no file task yet. The launch sync of an unbound
  run reads no task files, so it never records `inputs_commit`. A
  request after such a sync needs a person's sync (fail closed).
- A bound launch also refuses when the repository's git host is no longer
  trusted (D13), without reaching it. Approve checks D13 and D14 before
  drift, so those refusals keep their own codes.
- A refusal at the last guard answers `409 approval_inputs_changed` with
  `details.run_id` (the run ends `cancelled`). A damaged snapshot answers
  `409 revision_unavailable` with `details.run_id` (the run ends `failed`);
  the request goes back to pending rather than being cancelled, and can
  never be approved because its snapshot is `damaged`.
- A candidate a person rejected is not asked again for the same content;
  an expired one is (6.2 step 5 named only the expired case).
- Candidates are made at a start that sees newer content, not yet right
  after a person's sync or task edit.
- `runs.approval_id`, `revision_role` and `handed_at` are written, but are
  **not** in the run object: the slice-1 read-back guard pins the run's
  fields. Adding them needs a ruling.
- ~~`approve` still accepts `{}`.~~ Closed by the policy phase: approve
  needs the approver's own review token (section 19).

### Not built in this phase

- ~~S1 still open: `mangest upgrade-impact` (8.8).~~ Built in the repair
  phase (section 22). The rest of the S1 list below was built by the policy
  phase (section 19).
- The lock order of 4.1 is kept by a person's sync, a request and a run's
  launch. Other takers of these locks (follow, unfollow, read again, task
  file switches) were not audited.
- ~~A followed file in another repository is bound and copied from its own
  snapshot, but no test covers that path yet.~~ Tested, and its copy is now
  checked against its snapshot (section 22).
- ~~S2~~: built by the policy phase (section 19).
- S3 and S4 as in section 14.

## 19. Review policy and S2: as built (policy phase, proposed)

Date: 2026-12-17. Migration
`0033_review_policy` (mirrored in the `.sql`, checked by the checker's
section `0033`) adds `environments.review_by`, `run_approvals.independent`
and `task_schedules.running_fallback`. Each rule names its test, in
`internal/api/ex05_policy_test.go` unless said otherwise.

### 19.1 The review and approve (S1, M8)

- `GET /approvals/{id}/review`, S1 shape of 8.1, plus `decision`
  (`may_approve`, `self_review`). Targets show bound and live values;
  the key file is only `set` or `not set`; credentials by name only. No
  key, digest or value [`TestReviewTokenGuardsApprove`].
- Tokens are random (`r_` + 128 bits), stored with the viewer, the
  baseline and the live binding key, 15 minutes, deleted with the decision.
  The check is inside `ClaimApprove`. Another person's, an expired, or a
  token whose baseline or live binding moved is `409 review_stale` with a
  fresh token; a sync that changes nothing bound is not
  [`TestReviewStaleOnlyForBoundChanges`]. A candidate (it has a baseline)
  needs `accept_unknown` [`TestCandidateReviewNeedsAcceptUnknown`].
- `may_decide` also needs the files `kept`. Pending requests carry
  `eligible_approvers` [`TestEligibleApproversAndQueue`].

### 19.2 Environment rules

- `PATCH …/environments/{id}` takes `while_review_pending`
  (`continue` | `suspend`) and `review_by` (`second_person` | `self`), each
  only where `require_approval` is on (else `422`). The environment object
  shows both and `policy_version`. A change of `while_review_pending` moves
  `policy_version`, so schedules in force there hold with `inputs_changed`
  and nothing is revived [`TestSuspendWhileReviewPending`].
- `suspend`: a start that sees newer content asks for a candidate and is
  skipped ("newer content waits for review"); the schedule is not held.

### 19.3 Self-review, apart from a second person's approval

- **[Assumption]** The asker, or the saver of the version, may approve only
  when **every** chosen server in an environment that requires approval is
  in one whose `review_by` is `self`. The approval is recorded with
  `independent: false`, and `task.run_approved` carries `independent`
  `[null, false]`. It still needs the review token and steps 1, 3 and 4 of
  "Who may approve" [`TestSelfReview`, `TestSelfReviewNeedsEveryEnvironment`].
- A self-review never stands in for a second person's approval: the claim,
  each start, the last guard and the sweep after an environment or server
  change refuse it once an environment needs a second person. A schedule
  holds with `independent_review_required`; a one-off start at the guard
  ends `cancelled` [`TestSelfReview`].
- `review_by` does not move `policy_version` (O10): approvals by a second
  person stay valid either way, and self-reviews are checked live.
- **Host-side lock** (changed by section 22: now on by default): unless
  mangest is started with `--allow-self-review`, it refuses every
  `review_by: self` it is sent (`409 policy_locked`), even where the
  environment already says self, and any self-review, whatever an
  environment says.
  No API call changes it [`TestNoSelfReviewLock`]. It does not stop D10
  (O8). No machine accounts or new identities are added.
- `eligible_approvers` counts everyone who passes `may_decide` now (a
  self-reviewer included where allowed). When it is 0, the page and the
  queue say so, and nothing loosens the rule.

### 19.4 Promotion, verification, fallback and the outcome table (H, I)

- A bound run records `approval_id` and `revision_role` when it is
  inserted, not only at the handoff, so a run the guard refused is still
  known as a start of its approval. `handed_at` is set only at the guard.
- Role: `fallback` while `running_fallback`; `candidate` while the
  approval in force is a candidate and not verified; otherwise `approved`.
- Promotion keeps the revision that was in force as the fallback when it
  was verified, otherwise an eligible fallback (approved, files kept)
  [`TestFallbackAfterACleanCandidateFailure`].
- Section 13 is applied when a run's end is recorded (the runs service's
  end callback, chained with webhooks), at each start before the claim,
  and at mangest's start for runs that ended while it was down
  (`ApplyAllOutcomes`). It is idempotent [`TestOutcomeTableAtStart`,
  `TestPromotedCandidateVerifiedReleasesTheFallback`,
  `TestCandidateFailedAfterHandoffHolds` (H4),
  `TestCandidateStoppedByAPersonHolds`].
- A person's stop is any `cancelled` run whose message is not the guard's,
  handed or not: `run_stopped`. Only a guard refusal or a failure before
  the handoff is clean.
- The claim refuses a second start of a candidate or fallback while an
  earlier one has not ended or its end was not taken into account; the
  start is skipped [`TestCandidateNotStartedTwiceWhileItsOutcomeIsUnknown`].
  It refuses one of an approval not verified yet while an earlier start
  of it is running, or ended handed and not succeeded (22.5).
- A successful fallback start leaves the fallback in force, verified (O2).
  A run of a verified revision that fails holds nothing (O1)
  [`TestVerifiedFailureAndFallbackRevocationHoldNothing`]. A first or
  fresh approval not verified yet is not covered by O1: see 13 and 22.5.
- Recovery holds make no request (O9) and withdraw a pending candidate;
  `POST …/schedules/{id}/request-review` ends them. A start while held
  skips without asking.

### 19.5 Revocation (8.3, M9)

- As 8.3. A schedule running the revoked approval holds with `revoked`.
  **Difference:** a schedule keeping it only as its **fallback** drops the
  fallback and is not held; nothing in force was revoked
  [`TestVerifiedFailureAndFallbackRevocationHoldNothing`].
- A revocation that commits before the last guard stops the start
  (`cancelled`, never handed); a handed run is listed in `started_runs` and
  not stopped [`TestRevokeAtTheGuardAndAfter`, `TestRevoke`].

### 19.6 Review queue (8.4)

- Items: `request`, `candidate`, `held_schedule` (a schedule waiting for
  its first approval with a pending request shows only as the request).
  Each has `reason`, `message`, `since`, `summary` (counts by
  environment), `may_see_details` and `servers` (names only with the
  rights of 8.1), and `eligible_approvers` for requests.
  `since` of a held schedule is its `updated_at`.

### 19.7 Callers updated

The page (approve opens the review and sends its token, never `{}`; a
stale review is not sent again; revoke for admins; self-review; the
schedule panel's hold message, candidate line, fallback note and "Ask for
a fresh review"), `scripts/demo-slice-7.sh` (a `reviewed` helper; an
approve without a token is refused), and the Go tests that approved with
`{}` (through `reviewedBody` and `approveAs`; no assertion loosened). The
strict environment decoder of the slice-2 tests gains the three new
fields. The page no longer says the run "uses the commit current when it
starts", which is no longer true; it claims nothing more.

### 19.8 Not built

- ~~`mangest upgrade-impact` (S1, 8.8).~~ Built in the repair phase
  (section 22).
- ~~Environment controls for `while_review_pending` and `review_by` in the
  page (API only).~~ Built by the impact phase (section 20.6).
- The run note "Git had a newer commit B" (6.2 step 6).
- ~~S3 comparison~~ (section 20) and S4 evidence.

## 20. Impact (S3): as built (impact phase, proposed)

Date: 2026-12-17. **The integrity gate (14)
has still not passed**, so D9 stays in force. For `upgrade-impact` see 22.1.
Migration `0034_review_impact` (mirrored in the `.sql`, checked by the
checker's section `0034`) adds `approval_reviews.impact_key` and
`approval_reviews.unknown_count`. Tests are in
`internal/api/ex05_impact_test.go`, `internal/revisions/impact_test.go` and
`internal/revisions/review_test.go` unless said otherwise.

Every comparison only informs a person. **No label, trace or fingerprint
ever promotes, adopts or skips a review** (owner ruling 4C)
[`TestImpactDocumentationOnlyIsNeverAdopted`].

### 20.1 The comparison (8.1, filled)

- **Baseline.** The schedule's revision in force. With none in force (a
  hold cleared it), the schedule's last bound approval, `approved` or
  `revoked`, shown with `baseline.in_force: false`. A one-off run has
  none. The token's stale check still uses the revision in force only
  [`TestImpactTargetsBesideTheLastApproval`].
- **Files.** The two snapshots are compared by internal per-file
  fingerprints (SHA-256 of each file, a link's target), never returned.
  Each changed path has `change` (`added`, `removed`, `modified`), `class`
  (`code`, `variables`, `config`, `inventory`, `task_file`,
  `documentation`, `other`: a guess from its place and name; a file the
  playbook reaches is never `documentation`) and `reach` [`TestCompareClassifiesAndTraces`].
- **Reach (conservative dependency tracing).** `playbook`; `traced` (named
  literally from the playbook: `import_playbook`, `include_tasks`,
  `import_tasks`, `include_vars`, `vars_files`, `roles`, `include_role`,
  `import_role`, a role's `tasks/`, `handlers/` and `meta/`, and a task's
  `src`); `implicit` (read by place: the top `ansible.cfg`, a followed
  inventory file, `group_vars`/`host_vars` at the top or beside a traced
  playbook or the inventory file); `not_traced`. **`not_traced` never
  means unused**: Ansible may still read the file through a variable, a
  lookup or a plugin. A reference through a variable, an absolute path, a
  role or file not found, or a collection role makes `dependencies.complete`
  false with a note [`TestCompareDynamicIncludeIsIncomplete`].
- **Keys, never values.** Variables files: top-level key names added,
  removed, changed. `ansible.cfg`: `section.key` names. Inventory files:
  host names, only those of the review's own servers; other hosts are
  counted in `keys.hidden` [`TestCompareInventoryHosts`]. A followed file in
  another repository is compared the same way between the two inventory
  snapshots.
- **Unknown** (needs `accept_unknown`): a file encrypted with ansible-vault
  as a whole ("changed", never what); a variables file mangest cannot read
  as YAML; a link leaving the repository (also for a first request: its
  target is not part of the revision); the baseline's files no longer
  kept; the baseline's servers when the viewer may not see them; a
  repository over 50,000 entries [`TestCompareUnknowns`,
  `TestImpactUnknownMustBeAccepted`]. A first request with none of these
  needs no acceptance; S1's blanket "not compared" item is gone.
- **Labels** (each shown with "a guess"): `no_file_changes`,
  `documentation_only`, `variables_only`, `playbook_changed`,
  `config_changed`, `targets_changed`. The two "only" labels are dropped
  when the task, the values or a server changed too [`TestCompareLabels`,
  `TestImpactSameFilesOnlyTheTargetMoved`].
- **Sections.** `task` (version and who saved it, playbook, changes
  servers, time limit, field changes; a field's default as the run form
  shows it, a credential field's only as an id; name, summary and guidance
  only as "changed"), `values` (value names and the switches), then one
  per file class. `sections[].files` and `sections[].rows`.
- **Targets.** Each field with `baseline`, `candidate`, `actual` and
  `changed`; flags `same_name_different_endpoint` (baseline to candidate,
  or candidate to live), `added`, `not_in_this_request`, `removed`. Servers
  that differ come first; the key file is only `set` or `not set`
  [`TestCompareTargets`].
- **Identity.** Each credential by role, with `since_baseline`
  (`unchanged`, `added`, `replaced`, `value_replaced`, `removed`) and
  `since_request`. Never a value [`TestCompareIdentity`].
- **`newer_commits`**: when the last sync's commit differs from the
  request's: "As of the last sync at T, Git has newer commits (C); they do
  not change what this request runs." mangest never fetches for it.
- **`candidate.author_from_git`** (M10): `git log -1 --format=%an` in
  mangest's copy, read-only under the repository's lock, labelled "from
  Git, not checked by mangest". Absent when the copy lacks the commit.
- **`dependencies`**: the candidate's files the playbook reaches (first
  200, then a count), `complete` and the notes.
- **`not_undone`**: "Approving this does not undo anything an earlier run
  did on the servers."

### 20.2 The stale guard (8.2, S3)

The token records an internal fingerprint (`impact_key`, SHA-256 of the
comparison shown: baseline, comparison, sections, dependencies, targets,
identity, unknown) and `unknown_count`. Neither is returned. Approve works
the comparison out again **outside** any transaction (B3) and passes the
fingerprint to the claim, which answers `409 review_stale` (fresh token in
`details`) when it differs [`TestImpactStaleWhenTheComparisonMoves`]. The
last sync, `newer_commits`, the author and times are left out of it, so a
sync that changes nothing shown keeps a review good (M8). Approve with
`unknown_count > 0` and no `accept_unknown` is `409
review_unknown_not_accepted`. A token issued before 0034 has no
fingerprint and counts as unknown: it is stale (fail closed).

### 20.3 Where the code differs from sections 1 to 17

- `sections` is a list of `{kind, title, files, rows}`; 8.1's example
  showed an empty list.
- The baseline shown may be the last approval (`in_force: false`), which
  section 8.1 did not name.
- `GET /approvals/{id}/review` now reads the snapshots' files (outside any
  transaction) and runs one read-only `git log`.
- `TestCandidateReviewNeedsAcceptUnknown` (policy phase) asserted S1's
  blanket unknown. It now asserts S3's rule (compared, nothing unknown);
  its stale check of a moved baseline is unchanged. Acceptance of a real
  unknown is `TestImpactUnknownMustBeAccepted`.

### 20.4 Limits

- Tracing reads YAML literally. It does not evaluate Jinja, conditions,
  `ansible.cfg` beyond `roles_path`, collections, plugins or lookups.
- Key names are top-level only; a change deep inside a key shows as that
  key `changed`.
- The fingerprint detects a change of what was shown. It is no protection
  against someone who can write mangest's data folder.

### 20.5 Page

- The approve dialog shows the comparison: the baseline sentence (in force
  or last approval), the summary or why nothing was compared, labels marked
  "a guess" with their note, newer commits, the Git author, a servers table
  (Server, Field, Approved, This request, Live now; only differing fields),
  credentials, each section, "What the playbook reaches", the unknowns with
  the acceptance tick, and the not-evaluated, not-undone and not-bound
  sentences (`web/src/approvals/Review.tsx`).
- Waiting rows mark a candidate "Newer content", and its panel says the
  approved revision keeps running.
- A **Held** tab (shown when the queue has held schedules) lists them with
  why, servers or counts, and since; a notice counts those held at the
  upgrade and says no missed start is caught up. Admins get "Ask for a
  fresh review" (8.5).

### 20.6 Environment controls (19.2, page)

The environment dialog shows, only where a second person is required,
"While newer content waits for review" (keep running the approved revision
by default, or skip each start) and "Who reviews" (a second person by
default, or self-review). They are sent only then. The table's safety
words name a self-review or a waiting schedule.

### 20.7 Not built

- ~~`mangest upgrade-impact` (S1, 8.8)~~: built in the repair phase
  (section 22). The integrity gate still has not passed.
- The run note "Git had a newer commit B" (6.2 step 6): it needs a note
  passed through `runs.Start`, a change to how a run starts.
- ~~S4 evidence.~~ Built by the evidence phase (section 21).

## 21. Evidence (S4): as built (evidence phase, proposed)

Date: 2026-12-17. **The integrity gate (14)
has still not passed.** For `upgrade-impact` see 22.1. D9 stays in force.
Nothing here claims that
approvals bind code, that a run is isolated, or that a run can be
reproduced exactly.

### 21.1 What is recorded

Migration `0035_run_evidence` is mirrored in the `.sql`. The checker's
section `0035` covers it, and so does `TestMigrationsMatchTheSchema`. It adds
`run_evidence`: one row per run, with `run_id`, `trigger`, `schedule_id`,
`manifest_json`, `execution_json` and `created_at`. A row is deleted with its
run.

- **The manifest** is written in the same transaction as the run, so no run
  recorded from this version on lacks it. It holds:
  - **`trigger`**: `{kind, by, schedule}`. `kind` is `person`, `approval` or
    `schedule`. `by` is the starter or the approver; it is `null` for a
    schedule's start, which mangest makes.
  - **`runs_as`**: the person the run ran as.
  - **`approval`**, for a bound run: `{id, kind, role, requested_by,
    requested_at, approved_by, approved_at, independent, fallback}`.
    - People are `{user_id, name}`. The names are kept as they were then
      (Owner 2B).
    - `fallback` is `{instead_of_approval_id, after_run_id, note}`, read from
      the schedule's last candidate start that failed. The note is the
      no-rollback sentence of section 13.
  - **`revision`**: `{bound, source, repository_id, commit, playbook, task,
    revision_role, inventory}`.
    - `source` is `approved_snapshot`, `synced_checkout` or `last_commit`.
    - `bound` is true only for an approved snapshot under an approval.
  - **`inputs`**: `{values: [{name, credential}], dry_run, show_diff, tags,
    skip_tags, timeout_seconds, confirmed_protected}`. Values are named, never
    given; their values are the run's own `arguments`. A credential is
    `{id, name, kind, value_version}`.
  - **`servers`**: `[{id, name, environment, protected, connection, address,
    port, user, key_file, become, groups, from_file, ssh_credential,
    become_credential, host_key}]`.
    - `key_file` is `set` or `not set`, never a path.
    - `host_key` is `{state, fingerprint}`, with the fingerprint only when
      the key is confirmed.
    - The credentials are those the run used: the followed file's when the
      servers come from one, as at launch.
  - **`mangest_version`**, which fixes the values of the settings mangest
    gives Ansible.
- **The execution** is written by `runs` immediately before Ansible's
  process starts, after a bound run's last guard. It holds:
  - `versions`: `{ansible_core, python, jinja}`, version numbers only;
  - `config` (`repository` or `none`) and `inventory` (`mangest` or
    `followed_file`);
  - `environment_passed` and `settings_by_mangest`, names only;
  - `isolation`: `{sandbox: "none", os_user: "mangest", network:
    "not_restricted", note, detail}`.

  It is `''` when the run ended before that point. Nothing of such a run
  reached Ansible: a refusal at the guard, a damaged snapshot, or a failure
  to prepare. **(proposed)** If the execution cannot be written, the run
  does not start: nothing reaches Ansible unrecorded. After a bound run's
  handoff, that is a handed failure, which section 13 treats as uncertain
  (a hold, never a rerun).
- **What is never recorded:** no secret value, vault content, key file
  path, file digest, `binding_key`, environment value, or path of mangest's
  data folder [`TestEvidenceOfAPersonsRun`, `TestEvidenceOfAPersonsRuns`
  (`noLeak`)].

### 21.2 `GET …/runs/{id}/evidence` (new; also under `/api/runs/{id}`)

The role is `viewer`, like the run itself. `run_not_found` for a run of
another project, or one that does not exist.

```json
{
  "run_id": 7,
  "recorded": true,
  "manifest": {"v": 1, "trigger": {"kind": "approval", "by": {"user_id": 3, "name": "Sari"}, "schedule": null}, "runs_as": {"user_id": 1, "name": "Owner"}, "approval": {"id": 12, "kind": "run", "role": "request", "requested_by": {"user_id": 1, "name": "Owner"}, "requested_at": "…", "approved_by": {"user_id": 3, "name": "Sari"}, "approved_at": "…", "independent": true, "fallback": null}, "revision": {"bound": true, "source": "approved_snapshot", "commit": "<A>", "revision_role": "approved", "…": "…"}, "inputs": {"…": "…"}, "servers": ["…"]},
  "execution": {"v": 1, "at": "…", "versions": {"ansible_core": "2.18.1", "python": "3.13.1", "jinja": "3.1.5"}, "config": "none", "inventory": "mangest", "environment_passed": ["HOME", "PATH"], "settings_by_mangest": ["ANSIBLE_HOST_KEY_CHECKING", "…"], "isolation": {"sandbox": "none", "os_user": "mangest", "network": "not_restricted", "note": "No sandbox: …", "detail": "…"}},
  "handed_at": "…",
  "limits": {"not_recorded": ["…"], "reproducible": "partial", "reproduction": "Not an exact replay. …", "isolation": "No sandbox: …", "note": ""}
}
```

- `recorded: false`, with `manifest` and `execution` both `null`, for a run
  recorded before 0035. `limits.note` then says so, and nothing is made up.
- `reproducible` is always `partial`. **mangest never claims full
  reproduction.**
- `handed_at` is the bound run's handoff (6.4), or `null`.
- **Who may see it.** Everything in it is already visible to a viewer of
  the project: the servers, their environments and host keys, and the
  credentials' names. Unlike the review (8.1), it compares nothing and shows
  no other revision.
- **The run object is unchanged.** The slice-1 read-back guard pins its
  fields. The evidence is a call of its own.

### 21.3 Where the code differs from sections 1 to 17

- Section 14 named S4 "execution audit and manifest". The manifest is per
  run, in `run_evidence`, not in the trail (`audit_events`). The trail still
  records the approval and schedule events.
- **(proposed)** `ansible.PlaybookVersions` (the run's recorded
  `ansible_version`) is probed with the run's own allow-listed environment,
  where before it had mangest's whole environment. A run's
  `ansible_version` now describes the environment Ansible actually had
  [`TestPlaybookVersionsSeeTheRunsEnvironment`]. `GET /api/health` is not
  changed.
- The Connect repository page states the trust boundary (`#cr-trust`). There
  is no API change for it.

### 21.4 Page

- **The run page's Evidence card** (`web/src/run/Evidence.tsx`) shows:
  - who started the run, whom it ran as, who asked, and who approved (a
    second person, or "a self-review, not a second person");
  - the files and where they came from;
  - for a fallback start: instead of which request, after which run (with
    a link), and the no-rollback sentence;
  - the value names, with credentials by name and value version;
  - the servers;
  - the Ansible, Python and Jinja versions, or "Nothing of this run reached
    Ansible.";
  - the isolation sentence, then what is not recorded and the reproduction
    sentence.

  A run from before says so. If the evidence cannot be read, the card says
  so and the rest of the page is unchanged.
- **The run form:**
  - A remembered value whose type no longer fits its field's kind is left
    to the current default and named: "… no longer fits the field". This
    covers text, number and yes or no, not only an old choice, so it is
    never sent.
  - A link with a repeated or unreadable `server_id` is refused like a
    repeated `from_run`: no server, the current defaults, and a sentence
    saying why.

### 21.5 Not built

- ~~`mangest upgrade-impact` (S1, 8.8)~~: built in the repair phase
  (section 22). The integrity gate still has not passed.
- **Isolation.** This phase added no sandbox or second OS user. Runner
  isolation came later, with its own contract (`docs/api-isolation.md`).
- **Not recorded:**
  - collections, roles and Python packages on this machine;
  - the user's `~/.ssh/config` and `~/.ansible`;
  - what lookups read at run time;
  - the servers' state.
- **A schedule's run history.** `run_evidence.schedule_id` names the
  schedule of each start. There is no call yet that lists a schedule's runs.
- **Tamper.** The evidence lives in `mangest.db`, which a playbook can
  write. It records what happened, so it can catch an accidental change,
  but it is not proof against a deliberate one.
- The run note of 6.2 step 6 (20.7).

## 22. Repair phase: as built (proposed)

Date: 2026-12-17. **The integrity gate (14)
has still not passed.** `upgrade-impact` now exists, but S1's
tests had not been run together by the full gate, nor S1 reviewed
independently, when this was written. So D9 stays the contract in force, and nothing here says
that approvals bind code. Tests are in `internal/api/repair_test.go` unless
named otherwise.

### 22.1 Changes to the contract

- **`mangest upgrade-impact [--data ./data]` (8.8).** It needs mangest
  stopped: it takes the data folder's lock (a `flock` on the folder, no
  file added) and refuses a non-empty `-wal` with "Stop mangest first." It
  opens `mangest.db` with `mode=ro&immutable=1`, never migrates, and writes
  nothing. It prints, by project, the schedules migration 0032 holds
  (with their state and their latest request's status) and the requests it
  cancels, by name and id only. Its predicates are migration 0032's own,
  word for word. A database already upgraded says so. One at migration 22
  to 30 is refused ("Start the release before this one once"), so the list
  is never a guess; one older than 22 has no approvals and nothing changes
  [`internal/store/impact_test.go`: `TestUpgradeImpactMatchesTheMigration`,
  `TestUpgradeImpactRefuses`; `cmd/mangest/upgrade_cli_test.go`].
- **Self-review is locked off by default (finding 3).** The owner has not
  ruled on self-review, and no default may widen trust. `--no-self-review`
  is replaced by the opt-in `mangest --allow-self-review`. Without it, any
  `PATCH` that sends `review_by: self` gets `409 policy_locked` and saves
  nothing, even where the environment already says self (an
  earlier draft let a save that kept self through). A save
  that does not send `review_by`, or sends `second_person`, goes through;
  the settings page sends `review_by` only when a person changes it. An
  environment that says self allows no self-approval: `may_decide`,
  the review's `decision` and `eligible_approvers` leave out the asker and
  the saver of the task version. `POST /environments` takes no `review_by`.
  **New notice `approval.self_review_on`**
  (D10's shape: `{"event", "link"}`; Slack and Teams: "mangest: an
  environment that needs approval now lets people approve their own runs.
  <link>"). It is sent to every enabled webhook of the project when an
  environment that requires approval comes to allow self-review: its
  `review_by` becomes `self`, or its rule comes back on while it says self.
  It is sent only where the host allows self-review. `review_by` still does
  not move `policy_version` (O10) [`TestRepairSelfReviewLockedByDefault`,
  `TestRepairSelfReviewOnSendsANotice`, `TestNoSelfReviewLock`].
- **`409 sync_incomplete` also when a file task's file could not be read
  at the last sync (finding 4).** The task keeps an older definition with
  a `source_error`, so binding it to the newer commit's files would make a
  revision Git never had. Fixing the file and syncing lifts it
  [`TestRepairUnreadableTaskFileIsNotBound`].
- **The last guard rechecks the run-as person (finding 5, Owner 2B).** See
  6.4. A one-off run refused there answers `409 approval_inputs_changed`
  with the run `cancelled`, never handed, and the request still pending. A
  schedule's start ends the same way, and the next start pauses the
  schedule as before [`TestRepairRunAsRightsRecheckedAtTheGuard`,
  `TestRepairScheduleRunAsRightsRecheckedAtTheGuard`].
- **The outcome table reads only the schedule's latest bound start
  (finding 6, section 13).** An outcome counts only when that start was of
  the revision in force, in its present role (`candidate`, `fallback`).
  A fallback start of an earlier episode no longer marks a second
  episode's fallback verified, so that start runs and is recorded as
  `fallback` [`TestRepairSecondFallbackEpisodeRunsAsAFallback`;
  `TestOutcomeTableAtStart` now records the schedule's latest start].
- **Snapshots (section 7; finding 7 and Low).** The start sweep drops
  every hold, handed launch holds included: none survives a restart. A
  repository delete releases its snapshots except those held now. Those go
  as soon as the hold goes, their repository being gone. The other
  repository's inventory copy is checked against its snapshot's digest,
  like the main one. A mismatch marks it `damaged` and answers `409
  revision_unavailable`, before any run row
  [`internal/revisions`: `TestSweepAtStartDropsHandedLaunchHolds`,
  `TestReleaseRepositoryWaitsForALaunch`;
  `TestRepairDamagedOtherInventorySnapshotRunsNothing`].

### 22.2 Fixed without a contract change

- **Finding 1 (deadlock).** A person's sync, and `PATCH` of `task_files`,
  ask again for the schedules a changed task file made stale only after
  they let go of the followed files' and task files' locks. Asking again
  captures a revision, which takes those locks. The re-ask still happens
  before the answer is written [`TestRepairSyncReasksWithoutDeadlock`
  (it hung before the fix), `TestRepairTaskFilesSwitchReasksWithoutDeadlock`].
- The page says "The next one ran as usual." after a skipped start only
  when a start ran after it; otherwise "The next start tries again."
  (`web/src/tasks/schedules.test.tsx`).

### 22.3 Tests added for S1 (guards, written after the code)

Two approvers at once (`-race`) [`TestRepairTwoApproversAtOnce`].
Unprotected runs and schedules make no request, snapshot or hold
[`TestRepairUnprotectedRunsAndSchedulesAreUnbound`]. The approver leaving
keeps the approval and its event [`TestRepairApproverLeavingKeepsTheApproval`].
Every answer of a bound run and schedule with a secret credential is free
of the secret, the data folder, binding internals and 64-character hex
[`TestRepairNoResponseHoldsSecretsOrDigests`]. A followed file in another
repository [`TestRepairBoundInventoryFromAnotherRepository`]. A schedule
save during a person's sync held between its sync and its reads, and a
sync during a capture's copy (`-race`)
[`TestRepairScheduleSaveDuringASlowSync`].

### 22.4 Still open

- **Owner decision on self-review (finding 3).** The lock is a holding
  position, not a ruling. Whether `--allow-self-review` should exist at
  all, and whether a locked host should also refuse D10, is for the owner.
- `use_last_commit` does nothing on a bound start, and the run form still
  offers it for runs that need approval. Hiding it, or refusing it with
  `422`, changes a contract and is left for a ruling.
- Evidence and execution records are written for every run, and a failure
  to write them stops even an unprotected run (`runs/service.go`). That
  fails safe, but it changes unprotected behaviour and needs the owner's
  sign-off or a narrower rule.
- The lock order of 4.1 is still not audited for follow, unfollow and
  reading a file again.

### 22.5 Second repair: a first approval that fails after the handoff (review finding 5)

The working assumption "partial, uncertain,
post-launch failure holds; no automatic rerun" now covers a schedule's
first approval, and a fresh one after any hold, until a start of it
succeeds. Before this repair, `ApplyOutcomes` took nothing into account
for an unverified `approved` role, so the next cron occurrence ran it
again.

- **Outcome (section 13, new rows).** The schedule's latest bound start
  still decides, and only when it was of the approval in force, in role
  `approved` (the stale-result guard of 22.1 is unchanged). Handed and not
  `succeeded` (`failed` for any reason, `timed_out`, `mangest restarted`):
  hold `uncertain_state`. A person's stop, handed or not: hold
  `run_stopped`. Both are recovery holds: they clear the revision in force
  and any fallback, make no request, and record `task.schedule_held` by
  mangest with the reason. Later starts skip with the hold message, and so
  does mangest's own start (`ApplyAllOutcomes`). No fallback runs: a first
  or fresh approval never has one, and the hold clears any. Only
  `POST …/schedules/{id}/request-review` ends it. Turning the schedule off
  and on again is still how an admin asks again (6.3): it makes a fresh
  request and never puts the failed approval back. The approval itself
  stays `approved` in the audit, though no longer in force. A run that
  recorded no change is no evidence; the handoff alone decides.
- **Unchanged.** `succeeded` verifies, as before. A failure before the
  handoff (prepare error, guard refusal, damaged copy) holds nothing, and
  the next occurrence runs the approval again. A verified revision's
  failure holds nothing (O1). The candidate, fallback and revocation rows
  are unchanged.
- **Claim (19.4).** A start of an approval not verified yet is skipped
  with the existing "still running" reason while an earlier start of it is
  `running`, or ended handed and not `succeeded`. Otherwise a second start
  would become the schedule's latest and hide the first one's failure
  from the outcome table.
- **Who triggers it.** The run-end callback (`ApplyRunOutcome`), each
  start before the claim, and mangest's start after `Recover` ends the
  runs left behind as `mangest restarted`.

Tests (`internal/api/first_approval_outcome_test.go`, written first and
seen failing): `TestFirstApprovalFailedAfterHandoffHolds` (a real playbook
that reports no change, then fails, under a first approval and again under
the fresh approval after `request-review`; no rerun at the next start or a
restart; the audit event; no fallback; a resume asks again),
`TestFirstApprovalOutcomeTable` (every way the latest start can end, taken
into account at start and idempotent, then the next start),
`TestFirstApprovalNotStartedTwiceWhileItsOutcomeIsUnknown`.

Review finding 4 (the person who changed a target approving the fresh
request it causes) is not addressed here; see section 23.

## 23. Whoever changed the targets does not approve (review finding 4, proposed)

**Before:** when a server, credential or
host key change held a schedule, the fresh request was asked by the person
it runs as or the task's editor (D6, `askerAtStart`), so the admin who
changed the target was neither and could approve their own retargeting.
That fell short of "no self approval" and Owner 4C. Migrations
`0036_target_changes` and `0037_request_change_mark` (mirrored in the
`.sql`, checked by the checker's sections `0036` and `0037`). Tests:
`internal/api/changer_test.go` (written first and seen failing: on all five
writer paths, the changer approved with `200` and was counted in
`eligible_approvers`), `internal/audit/cause_test.go` and
`internal/store/target_changes_test.go` (guards, written after the code).
The review of this section found two gaps, each fixed test first and seen
failing: the window was the schedule's, not each subject's
(`TestChangerSubjectJoinsBindingLater`: the changer of a server that joined
later approved with `200`), and an unreadable binding left nobody out
(`internal/approvals/changed_target_test.go`).

### 23.1 The record

- **`target_changes`**: one row per change that retargets a schedule,
  written by `audit.Record` in the transaction of the change and its audit
  event, so every writer is covered, none silently. The changes are
  `server.added`, `.updated`, `.removed`, `.left_inventory`,
  `.host_key_trusted` and `.host_key_invalidated`;
  `inventory_source.followed`, `.updated` and `.unfollowed`;
  `credential.updated` when the value was replaced (`rotated`); and
  `credential.deleted`. Not included: a credential renamed (binds nothing),
  a host key **seen** to differ (`server.host_key_changed`: the server did
  it, and whoever then confirms the new key is recorded), a key kept
  (`host_key_kept`, binds nothing), and an environment's rule (23.4).
- **`changed_by`** is the person who **caused** the change: the one who made
  it (`via` `person`), or the one whose call made mangest write it (`via`
  `mangest`): a followed file read again after their sync, or its settings
  given to its servers after their save. The audit event keeps its own
  actor: mangest's writes stay mangest's in the trail
  [`TestChangerAuditAttributionIsKept`]. `NULL` only when no person caused
  it. Ids, names and actions only; never a value, a hash of one, or a key
  path's contents.
- **Marks.** Each request records `target_change_mark`, the last
  `target_changes.id` its binding already includes, when it is made; an
  approval overwrites it with the last id when it is approved, in the
  claim's write transaction. `request_change_mark` (0037) records the same
  id when the request is made and is never overwritten. Ids, not times, so
  nothing is lost in the same second.

### 23.2 The rule

A person may not approve a schedule's request (kind `schedule`, any role)
**independently** when they caused a `target_changes` row after the
**review window's start** whose subject is in the request's binding: one
of its servers, the followed files they come from, or any credential it
names (the servers', the files' and the values').

- **Window start, per subject:** for each server, followed file and
  credential of the binding, the `target_change_mark` of the schedule's last
  **independent** approval (`approved`, or approved and since `revoked`)
  whose binding named that subject: it reviewed every change to it before.
  A self-review starts no window, so it never clears its own approver's
  change. For a subject no independent approval named (none yet, or it
  joined the schedule since), the `request_change_mark` of the schedule's
  first request: a change before the schedule needed approval did not
  retarget it. So a server added to a schedule brings along its changes
  since the schedule's first request, though the last approval came after
  them [`TestChangerSubjectJoinsBindingLater`]. An approval whose binding
  cannot be read named nothing. No window starts later than under a single
  schedule-wide window, so nobody left out before is let in.
- **An unreadable binding** on a bound request leaves everyone out: who
  changed what it runs on cannot be told (fail closed), so `may_decide`,
  `eligible_approvers` and the claim all refuse. An unbound request is
  refused by the claim as unbound, as before
  [`TestChangedTargetFailsClosedOnAnUnreadableBinding`].
- **Nothing washes a conflict out**: no new request (after expiry,
  request-review by another admin, or an edit of the schedule), a restart,
  or a retry, each tested. A pause and resume makes a fresh request the same
  way and moves no window (not tested separately). Several edits, and
  several changers, are all counted.
  Request-review is not a target change: the admin who asks is not left
  out for asking, and its events stay mangest's as before
  [`TestChangerConflictOutlivesNewRequestsAndRestarts`,
  `TestChangerSeveralAndNobodyLeft`].
- **Scope**: a change to a server the request does not run on, or one before
  the window, is no conflict [`TestChangerScopeIsTheBindingAndTheWindow`].
- **Where it is checked:** inside `ClaimApprove`'s write transaction (so a
  change committed after the review still counts, even one put back so the
  binding and the token are unchanged), and by the API in `approve`,
  `may_decide`, the review's `decision`, `eligible_approvers` and the review
  queue, which all use the one check [`TestChangerRefusedAtTheClaim`, the
  writer cases of `TestChangerCannotApproveTheirOwnRetargeting`].
- **Answer:** `409 changed_target_forbidden` (section 12); the request stays
  pending. D12 stays apart and answers first: the asker or the saver gets
  `self_approval_forbidden` as before.
- **Self-review stays apart (19, 22):** where the host allows self-review and
  every environment says `self`, a changer may approve as a self-review,
  recorded `independent: false` (the review says `self_review: true`), never
  as a second person. With the host's lock on, the default, they may not
  [`TestChangerAndSelfReview`].
- **Nobody left:** when every eligible person is a changer,
  `eligible_approvers` is 0, the queue says so, and nothing loosens the rule.
- **Unchanged:** the asker of a fresh request (D6), the saver of the task
  version, the run-as person, request-review's actor and every audit
  attribution. Unrelated eligible people approve as before.

### 23.3 Upgrade

Migration 0036 fills `target_changes` from the trail with the same list
(person when the event names one, otherwise `mangest` with no person) and
gives every existing request a mark: the last change strictly **before** its
decision (or its making, if never approved). Times there are whole
seconds, so a change in the same second counts as after, and its changer
stays left out. A missing mark counts as 0 (the whole record), which fails
closed. Legacy schedules are all held by 0032 anyway; their fresh requests
follow 23.2 like any other [`TestTargetChangesUpgrade`, checker `0036`].
A legacy approval has no binding, so it names no subject and clears
nothing: every subject's window starts at the first request (fails closed).
Migration 0037 gives every existing request a `request_change_mark`: the
last change strictly before its making, so a change in the same second
counts as after [checker `0037`]. Approvals from the 0032 to 0035 jobs that
a changer gave themselves still open a window after their own approval;
those jobs were never released, so only local data is affected.

### 23.4 Boundaries (not covered; recorded for the owner, O11)

- **No person caused it.** A sync by a Git webhook or by a schedule, and a
  write mangest made for a person before 0036, record no person, so they
  leave nobody out: mangest cannot tell who pushed (D15). They are not
  hidden: the review compares the request with the last approval (20.1).
- **A one-off run's request** has no window: the asker asks again after a
  change themselves. Not covered.
- **An environment's rule** (`require_approval`, `while_review_pending`,
  `review_by`) is not a target change. D10 and O8 stand.
- **A schedule deleted and made again** starts a new window at its first
  request; whoever makes it is its asker (D12).
- **An unbound run's launch sync** started by a person records them as the
  cause of what it reads, like a sync they asked for (same rule, not tested
  separately). A scheduled start's sync records no person.
- The page says why in the dialog and the waiting line; the API adds no
  field naming who changed what.
