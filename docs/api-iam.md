# Project execution policy (v1)

Settings → General → Execution policy. Only project admins (including owners) can read or replace it. It limits launches; it does not grant membership or replace protected-environment rights, task access, repository checks or approvals. It does not restrict reading results, inventory probes, editing tasks, or deciding approvals. Administrators can disable it. There is no Git policy source.

## Contract

`GET /api/projects/{project_id}/iam/execution-policy` returns 200 with `{"revision":0,"policy":null}` before the first save. `PUT` on the same path takes the last observed revision and the replacement policy. Example for project 1:

```json
{
  "revision": 0,
  "policy": {
    "Version": "1",
    "Statement": [{
      "Effect": "Allow",
      "Principal": ["group:2"],
      "Action": ["tasks:Execute"],
      "Resource": ["projects/1/tasks/3"],
      "Condition": {"Environment": [1], "Target": [5]}
    }]
  }
}
```

This restricts execution to group 2 running task 3 on server 5 in environment 1, subject to existing rights. All other launches are denied, including custom runs. Substitute actual IDs. In place of `policy`, the editor sends `policy_json` as a string so duplicate keys reach server validation. The string must contain an object. Only explicit `policy: null` disables restrictions and restores prior role-based behavior. An active empty `Statement` blocks all covered starts instead.

PUT returns 200 with the incremented revision and policy object or null. A stale revision returns 409 `policy_conflict`; reload and reconcile before retrying. Invalid input or unresolved references return 422 `validation_error`. The envelope is bounded at 72 KiB, the document at 32 KiB and 100 statements. Exact field names only. No comments, duplicate keys, arbitrary attributes or embedded credentials.

## Decision rules

- Every statement needs `Allow` or `Deny`, nonempty principals (`user:N`, `group:N`, `*`), exactly one action and nonempty resources. IDs are positive decimal integers, not display names. References are checked against the project on save.
- `tasks:Execute` accepts `projects/N/tasks/ID` or `projects/N/tasks/*`. `runs:Create` accepts only `projects/N/custom`. Custom runs are broad: they may execute the same underlying playbook outside a task. Leave them denied for task-only access. Task IDs do not pin playbook content or a revision.
- `Condition` is optional. `Environment` and `Target` are optional nonempty arrays of numeric IDs. Both must match when both are supplied. Every selected target must match a complete allow; any matching deny rejects the entire request. This includes owners, dry runs, scheduled run-as users and approved launches. A preflight refusal returns 403 `policy_denied`. Scheduled preflight denials pause the schedule; review before resuming. Revocation after recording can leave a failed or cancelled run. Policy changes do not stop a process already released.
- SQLite migration 0038 keeps per-project revisions with actor and UTC timestamp, including disable events. The application appends versions rather than overwriting. This is neither encrypted policy storage nor a tamper-proof audit log. Restrict database and backup access. Invalid stored documents block execution. No policy history endpoint is exposed.
- The policy limits who may start which run, not what a started run does. Selected server IDs are not a sandbox. Without runner isolation (`docs/api-isolation.md`), every playbook runs as mangest's own OS user, with the network open: a playbook or repository plugin can then reach other destinations and read or change mangest's data folder, including `master.key`, the database and this policy's stored revisions. `--runner-isolation required` refuses runs when no working sandbox is available. Isolated playbooks still run repository code with the selected credential. Connect only repositories whose writers you trust as much as whoever runs mangest; untrusted code is not supported.

## Final authorization and run evidence

For a signed-in or local project user, the final launch transaction checks
current membership, task or custom-run access, target environments, permission
to run on protected targets, and the latest execution policy. A viewer may
still operate a task specifically delegated to their group. Baseline checks
apply even if no policy is configured. For a bound run the transaction also
commits the approval handoff. A change after that commit does not revoke the
launch, even if the operating system has not started the process yet.

The run evidence response includes `manifest.policy` after that decision:
`{"revision":2,"active":true}` identifies the policy evaluated, not the
current policy or the one seen on the preview screen. Revision zero with
`active:false` means never configured; a positive revision with `active:false`
identifies a disable event. A missing field means no recorded decision (for
example legacy evidence or a refusal before handoff). Never infer a revision
from today's settings. This records permission to proceed, not proof that
Ansible started or succeeded. The policy document is not included. Result
visibility is unchanged.
