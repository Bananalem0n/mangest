# mangest slice-6 API contract

Everything in `docs/api.md` through `docs/api-slice-5.md` stays true except
where this document notes an addition or change. This slice adds pinned
server groups on tasks and static form drafting from playbooks. Schedules,
two-person approval and outgoing webhooks, which were left for
later, were built after this slice; their contract is
`docs/api-slice-7.md`. The build that holds all of them is `0.6.0-alpha`.

## Pinned server groups (`PUT /api/projects/{id}/tasks/{taskId}/pins`)

An admin can pin a task to one or more `(environment_id, group_name)`
server groups rather than hard-coding server IDs, so servers joining or leaving
those groups are picked up automatically. Pins are stored outside task versions
because file-based tasks shared across projects cannot know a project's servers.

- `Task` JSON adds:
  - `"pins": [{"environment_id": number, "environment_name": string, "group_name": string}, ...]`
  - `"pinned_server_ids": [number, ...]` — IDs of live (`in_inventory == true`)
    servers in the project that match any of the task's pins, sorted by server ID.
- Empty `pins` (`[]`) never means "all servers": `pinned_server_ids` is `[]`.

### `PUT /api/projects/{id}/tasks/{taskId}/pins` (role: `admin`)
- Body:
  ```json
  {
    "pins": [
      { "environment_id": 1, "group_name": "web" }
    ]
  }
  ```
- Every `environment_id` must belong to the project (`404 environment_not_found`),
  and `group_name` must be non-empty (`400 validation_error`).
- Because a run requires every chosen server to come from the same followed
  inventory file or all be manual (`422 mixed_servers`), saving a pin set whose
  current matching servers mix manual and inventory sources (or span multiple
  inventory files) returns `422` with `code: "mixed_servers"`.
- Returns `200` with the updated `Task` object and records `task.pins_updated`
  in the audit trail.

### `GET /api/projects/{id}/tasks/{taskId}/targets` (role: `viewer`)
- Extends the target answer with `"pinned_server_ids": [number, ...]`, containing
  the task's `pinned_server_ids` filtered to servers that are currently offered
  (`targeted != false`) and runnable by the caller (`may_run == true`).
- When the task has at least one configured pin (`pins.length > 0`) and
  `pinned_server_ids` is empty, `notes` includes a plain explanation that no
  runnable server currently matches the pin.

## Drafting a task form from a playbook (`GET /api/projects/{id}/repositories/{repoId}/playbook-draft`)

Reads a playbook and any role `meta/argument_specs.yml` files at the
repository's current checked-out commit as static YAML syntax trees — nothing is
evaluated (no Jinja rendering or Ansible lookups) and nothing is saved until the
admin submits the task.

### `GET /api/projects/{id}/repositories/{repoId}/playbook-draft?playbook=<path>` (role: `viewer`)
- Query parameter: `playbook` (required, relative path inside repository;
  `400 validation_error` if missing or invalid).
- Verifies the repository belongs to the project (`404 repository_not_found`) and
  the playbook is present in the current scan (`422 playbook_not_found`).
- Parses:
  - Play `vars_prompt` entries (`name`, `prompt`, `default`, `private`).
    - `private: true` prompts are NOT emitted as plaintext `text` fields;
      instead they appear in `notes` advising the admin to add a `credential`
      field.
  - Referenced role `roles/<name>/meta/argument_specs.yml` (also checking
    `<playbook_dir>/roles/<name>/meta/argument_specs.yml`) across `roles`,
    `tasks`, `pre_tasks`, and `post_tasks` (`include_role` / `import_role`).
    - Scalar types map to `text` (`str`/`path`), `number` (`int`/`float`),
      `yes_no` (`bool`), or `choice` (when `choices` is a non-empty list of
      scalars).
    - `no_log: true` options are omitted and noted as needing a `credential`
      field.
    - Non-scalar types (`list`, `dict`, `raw`, `jsonarg`, `bytes`, `bits`) are
      skipped with an explanatory note in `notes`.
  - Any `default` containing Jinja delimiters (`{{`, `{%`, `{#`) is returned as
    `null` with a note in `notes`.
- Response `200`:
  ```json
  {
    "playbook": "playbooks/deploy.yml",
    "commit": "abc123...",
    "name": "Deploy application",
    "fields": [ /* TaskField objects */ ],
    "notes": [ /* string explanations for skipped/credential/templated items */ ]
  }
  ```
- A playbook with no declared inputs returns `200` with `fields: []` and `notes: []`.
