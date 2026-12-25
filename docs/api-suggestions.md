# mangest API, suggested tasks

This file adds to `docs/api-workspace.md`, "Favorites". Everything there
still holds. It adds no path, table, migration or dependency.

## Read with suggestions: `GET /favorites?suggestions=true`

Under `/api/projects/{project_id}`, with the same role rule as
`GET /favorites`: any role in the project.

```json
{
  "favorites": [
    {"task_id": 4, "name": "Security updates", "changes_servers": true, "position": 0}
  ],
  "suggested": [
    {"id": 7, "name": "Show disk use"},
    {"id": 2, "name": "Restart web"}
  ]
}
```

- `favorites` is exactly what `GET /favorites` answers.
- `suggested` is sent only when `suggestions=true` is asked for. It is never
  in the answer of `GET /favorites` without the parameter, of
  `?suggestions=false`, or of `PUT /favorites` (whatever its query).
- `suggestions` other than `true` or `false` is `422 validation_error` with
  `details.field` `suggestions`.

### What is suggested

At most three tasks of this project, chosen from the runs the acting person
(`runs.started_by_user_id`, the account id, never the name) started in the
last 30 days. A run counts only when all of these hold:

- it is of a saved task of this project (custom runs never count);
- its evidence says a person started it (`run_evidence.trigger = person`):
  runs of schedules, runs started by an approval, and runs recorded before
  evidence existed never count;
- it ended `succeeded` and was not a dry run.

A task is then left out when it is archived, is already one of the person's
favorites, or the person may not run it now (the same check that gives a
task's `may_run`, `docs/api-slice-3.md`, "Who may run a task", a hand-over
to a group included).

Order: most counted runs first, then the latest such start, then the lower
task id. `suggested` is `[]` when nothing qualifies.

Suggestions are worked out when asked for, from runs already recorded.
Nothing is stored and nothing is recorded in the trail. A suggestion never
starts a run and gives no right.

If suggestions cannot be worked out, the call still answers 200 with the
favorites and `"suggested": []`: a suggestion is a convenience and never
costs the person their favorites **(builder's choice, not ruled)**.
