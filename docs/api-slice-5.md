# mangest slice-5 API contract

Everything in `docs/api.md`, `docs/api-slice-2.md`, `docs/api-slice-3.md`,
and `docs/api-slice-4.md` stays true except where this document notes an
addition or change. All `/api/projects/{id}/...` routes continue to require
sign-in when authentication is configured (`401 unauthorized`).

## Master encryption key

`mangest` encrypts credential secrets at rest using AES-256-GCM before storing
them in SQLite.

- `--key-file <path>`: path to the 32-byte (or 64-hex-character) master key.
  Defaults to `<data>/master.key`. If omitted and `<data>/master.key` does not
  exist, `mangest` generates a cryptographically random 32-byte key and saves
  it with `0600` permissions. If `--key-file` is passed explicitly and the file
  does not exist or is unreadable, startup exits non-zero.
- `mangest rotate-key --data <dir> [--key-file <path>] --new-key-file <path>`:
  offline CLI subcommand that acquires the data-directory lock, re-encrypts
  every row in `credentials` under the new 32-byte key atomically in one
  transaction, and writes `<data>/master.key` (or updates the active key
  when `--new-key-file` points to the target file).

## Credentials (`/api/projects/{id}/credentials`)

Credentials are project-scoped secrets. Values are write-only: no API response,
run log, or audit event ever returns a credential's secret material or plaintext.

Allowed `kind` values:
- `ssh_key` — SSH private key for Ansible host connections (no passphrase)
- `become_password` — sudo / become password
- `vault_password` — Ansible Vault password
- `git_ssh_key` — SSH private key for cloning private Git repositories (no passphrase)
- `git_token` — HTTPS token / personal access token for private Git repositories
- `secret` — generic secret value passed to a task's `credential` field

All SSH keys (`ssh_key`, `git_ssh_key`) are parsed with Go's standard library
(OpenSSH `openssh-key-v1` and PEM PKCS#1 / EC / PKCS#8). Encrypted/passphrased
keys, public keys, and invalid payloads return `400 validation_error`.

`Credential` JSON shape (metadata only):

```json
{
  "id": 1,
  "project_id": 1,
  "name": "deploy-key",
  "kind": "ssh_key",
  "fingerprint": "SHA256:...",
  "created_by": 1,
  "created_at": "2026-12-09T10:00:00Z",
  "updated_at": "2026-12-09T10:00:00Z"
}
```

- `fingerprint` is populated for `ssh_key` and `git_ssh_key`; empty string
  otherwise.

### `GET /api/projects/{id}/credentials` (role: `viewer`)
- Optional filter: `?kind=<kind>`.
- Returns `200` `{"items": [Credential, ...]}` sorted by `name`, `id`.

### `POST /api/projects/{id}/credentials` (role: `admin`)
- Body: `{"name": string, "kind": string, "value": string}`.
- `name` must be non-empty and unique per project (`409 conflict` on duplicate).
- Returns `201` with `Credential`. Never echoes `value`.

### `GET /api/projects/{id}/credentials/{credId}` (role: `viewer`)
- Returns `200` with `Credential` plus `used_by`:

```json
{
  "id": 1,
  "project_id": 1,
  "name": "deploy-key",
  "kind": "ssh_key",
  "fingerprint": "SHA256:...",
  "created_by": 1,
  "created_at": "2026-12-09T10:00:00Z",
  "updated_at": "2026-12-09T10:00:00Z",
  "used_by": {
    "servers": 2,
    "inventory_sources": 1,
    "repositories": 0,
    "task_fields": 0
  }
}
```

### `PATCH /api/projects/{id}/credentials/{credId}` (role: `admin`)
- Body: `{"name"?: string, "value"?: string}` (`kind` is immutable).
- Returns `200` with updated `Credential`.

### `DELETE /api/projects/{id}/credentials/{credId}` (role: `admin`)
- If referenced by any server, inventory source, repository, or task field in
  the project, returns `409` with `code: "in_use"` and `used_by` counts in
  details.
- Otherwise deletes the credential and returns `204`.

## Credential attachments

Every attached credential must belong to the same project and match the
expected `kind`, otherwise the API returns `400` (`validation_error` /
`kind_mismatch`). Sending `null` or `0` clears the attachment.

- **Servers** (`POST /api/projects/{id}/servers`, `PATCH /api/projects/{id}/servers/{serverId}`):
  - Optional `ssh_credential_id` (`ssh_key`), `become_credential_id` (`become_password`).
  - `Server` JSON adds `"ssh_credential_id": number|null`, `"become_credential_id": number|null`,
    and `"host_key_trusted": boolean`.
- **Inventory sources** (`POST /api/projects/{id}/inventory-sources`, `PATCH /api/projects/{id}/inventory-sources/{sourceId}`):
  - Optional `ssh_credential_id` (`ssh_key`), `become_credential_id` (`become_password`).
  - `InventorySource` JSON adds `"ssh_credential_id": number|null`, `"become_credential_id": number|null`.
- **Repositories** (`POST /api/projects/{id}/repositories`, `PATCH /api/projects/{id}/repositories/{repoId}`):
  - Optional `auth_credential_id` (`git_ssh_key` or `git_token`).
  - `Repository` JSON adds `"auth_credential_id": number|null`.
- **Tasks & Runs**:
  - `TaskField.kind` adds `"credential"`. When `kind == "credential"`, the field
    supports `"credential_kind"` (one of the 6 credential kinds, default `"secret"`)
    and optional `"credential_id"` (default project credential of that kind).
  - `POST /api/projects/{id}/tasks/{taskId}/runs` accepts `"values"`
    entries mapping a `credential` field variable to a credential ID (number) in
    the same project of matching `credential_kind` (never raw secrets).
  - Run logs redact decrypted secret strings and SSH private key material before
    persisting or streaming run output.

## Host key verification (`known_hosts`)

Each project stores its own `known_hosts` file under `<data>/projects/<id>/known_hosts`.
For remote SSH hosts (non-loopback hosts, or hosts without `connection=local`),
Ansible runs with strict host key checking against the project's `known_hosts`.

### `POST /api/projects/{id}/servers/{serverId}/trust-host-key` (role: `admin`)
- Body: optional `{"expected_fingerprint"?: string}`.
- Runs `ssh-keyscan` (bounded timeout) against the server's `host` and `port`,
  returns `400 validation_error` for loopback/local servers without SSH, or
  `409 conflict` if `expected_fingerprint` is provided and does not match.
- Appends/replaces the host entry in `<data>/projects/{id}/known_hosts` and
  records `"fingerprint"` + `"host_key_trusted": true` on the server.
- Returns `200` with `{"server_id": number, "host": string, "port": number, "fingerprints": [string, ...], "host_key_trusted": true}`.

## Protected environment access

`project_members` and `project_groups` include `"may_run_protected": boolean`
(default `true`).

- **Replaces/extends** `PUT /api/projects/{id}/members/{userId}` and
  `PUT /api/projects/{id}/groups/{groupId}`: accept optional `"may_run_protected": boolean`
  alongside `"role"`.
- Member and group listing endpoints include `"may_run_protected": boolean`.
- `POST /api/projects/{id}/runs`, `POST /api/projects/{id}/tasks/{taskId}/runs`,
  and `POST /api/projects/{id}/servers/{serverId}/test`:
  - If the target environment is `protected == true`, or if a targeted server
    belongs to any `protected == true` environment, an `operator` (or `viewer`)
    without `may_run_protected` receives `403` with `code: "environment_forbidden"`.
  - Project `admin`s always pass `may_run_protected` checks unless explicitly
    overridden (project admins retain full environment access).
- **Extends** `GET /api/projects/{id}/tasks/{taskId}/targets`: each server or
  target includes `"may_run": boolean` reflecting whether the caller may run on
  that target given its environment protection status.
