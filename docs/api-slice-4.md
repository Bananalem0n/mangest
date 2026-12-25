# mangest API — slice 4: local sign-in, remote deployment, and history filter

Adds to `docs/api.md`, `docs/api-slice-2.md`, and `docs/api-slice-3.md` without breaking loopback single-user mode.

## Authentication mode

- By default (`--listen 127.0.0.1:8080`, without `--allow-remote`, `--public-url` or `--require-auth`), mangest acts as user `1` (`admin@localhost`) until any user in `users` has a password hash (`auth_enabled: false`).
- Once a password is set (`POST /api/auth/setup` or `mangest set-password`), or when `--allow-remote`, `--public-url` or `--require-auth` is passed, `auth_enabled` is `true` and every API call other than `/api/health`, `/api/auth/status`, `/api/auth/setup`, `/api/auth/login`, and `/api/auth/logout` requires a valid `mangest_session` cookie; otherwise it answers `401 unauthenticated`.
- Passwords use PBKDF2-HMAC-SHA256 (`600,000` iterations, 16-byte random salt) and constant-time comparison. Password length is `10..128` runes, valid UTF-8, not all whitespace, no control characters (other than tab).
- Session cookies (`mangest_session`) are `HttpOnly`, `SameSite=Lax`, `Path=/`, 7-day lifetime, stored as hex SHA-256 in `sessions.token_hash`, and `Secure` when `--secure-cookies` is set, `--public-url` uses `https://`, or TLS / `X-Forwarded-Proto: https` (with `--public-url`) is present.

## Calls

### `GET /api/auth/status` (public)
Returns:
```json
{
  "auth_enabled": true,
  "needs_setup": false,
  "setup_token_required": false,
  "authenticated": true,
  "remote_enabled": true
}
```

### `POST /api/auth/setup` (public, first-run only)
Claims the owner account (`users.id = 1`) when no user has a password yet.
- Body: `{"email": "...", "display_name": "...", "password": "...", "setup_token": "..."}` (`email`, `display_name`, `setup_token` optional unless `setup_token_required` is `true`).
- Answers `200` with `GET /api/me` shape, sets `mangest_session`, and records `user.password_set` in `audit_events` (including `email` or `display_name` if changed, never the password or hash).
- Refusals: `409 already_configured`, `403 invalid_setup_token`, `422 validation_error`.

### `POST /api/auth/login` (public)
- Body: `{"email": "...", "password": "..."}`.
- Answers `200` with `GET /api/me` shape and sets `mangest_session`.
- Refusals: `401 invalid_credentials`, `429 rate_limited` (with `Retry-After` header after 10 failures in 5 minutes per IP or email), `422 validation_error`.

### `POST /api/auth/logout` (public)
- Body: empty or `{}`.
- Deletes the session row for `mangest_session` if present, clears the cookie, and answers `204 No Content`.

### `POST /api/auth/password` (authenticated)
- Body: `{"current_password": "...", "new_password": "..."}`.
- Verifies `current_password`, updates the caller's password hash, revokes all *other* sessions for the caller, records `user.password_changed` in `audit_events`, and answers `204 No Content`.

### `POST /api/users/{id}/password` (owner only)
- Body: `{"password": "..."}`.
- Sets user `{id}`'s password, revokes all existing sessions for that user, records `user.password_set`, and answers `204 No Content`.

### `POST /api/users` (owner only, extended)
- Accepts optional `"password"` alongside `"email"`, `"display_name"`, `"is_owner"`. When sent, validates and sets the initial password (recording `user.password_set`). Claim the owner's password first via `POST /api/auth/setup` before setting passwords on non-owner accounts, since any password in `users` enables sign-in.
- `PATCH /api/users/{id}` with `{"disabled": true}` immediately revokes all rows in `sessions` for that user.

## Host & CSRF protection

- Requests with an unrecognized `Host` or `Origin` (for example `Origin: http://evil.test`) continue to answer `404 not_found` on every method, preserving slice 1's host/origin check (`--public-url` is accepted alongside loopback when configured, and `--allow-remote` accepts the addressed host).
- State-changing requests (`POST`, `PUT`, `PATCH`, `DELETE`) additionally verify same-origin via `http.CrossOriginProtection` (`Sec-Fetch-Site` / `Origin` vs `Host`, trusting `--public-url` when set — so `Sec-Fetch-Site: cross-site` or a cross-origin loopback `Origin` such as `http://localhost:3000` against `127.0.0.1:8080` with a session cookie is refused) and reject cookie-authenticated `application/x-www-form-urlencoded`, `multipart/form-data`, and `text/plain` bodies with `403 csrf_rejected`.

## Runs history filter

- `GET /api/projects/{project_id}/runs` (and `/api/runs`) now accepts `?since=<RFC3339>` (e.g. `2026-12-08T00:00:00Z`), returning `422 validation_error` (`details.field = "since"`) if invalid.

## CLI flags & subcommands

- `--allow-remote`: allow binding non-loopback `--listen` addresses (e.g. `0.0.0.0:8080`) and enforce sign-in (printing a one-time `setup_token` on first start if no password exists).
- `--public-url <origin>`: external `http://` or `https://` origin when behind a reverse proxy. **Replaces** the earlier reading in which it left sign-in as it was (changed on 2026-12-12): behind a proxy every request reaches mangest from loopback, so `--public-url` enforces sign-in as `--allow-remote` does, with or without `--require-auth`, and prints a one-time `setup_token` on start while no password exists.
- `--secure-cookies`: force `Secure` on session cookies.
- `--require-auth`: enforce sign-in even on loopback before a password is set.
- `mangest set-password [--data ./data] [--email admin@localhost]`: reads a new password from standard input, hashes it, revokes existing sessions for that user, records `user.password_set` (`actor = "mangest"`), and writes it to the database.

## Health

- `GET /api/health` includes additive boolean `"ansible_playbook_present"` (`true` when `ansible-playbook` is on `PATH`) alongside `"git_version"`, `"ansible_version"`, and `"stuck_runs"`.

## Editing a manual server

`PATCH /api/projects/{project_id}/servers/{id}` (and the slice-1 `/api/servers/{id}` alias, project admin) extends slice-2's `environment_id`-only update so a server with `origin` `"manual"` can edit its settings in place.

- Optional body fields: `name`, `address`, `ssh_user`, `ssh_port`, `ssh_key_path`, `groups`, `uses_sudo`, `environment_id`. Fields omitted stay unchanged. `connection` cannot be changed (rejected as an unknown field with `422 validation_error`).
- Refusals:
  - `409 server_from_inventory` when `origin` is `"inventory"`.
  - `422 validation_error` when any field is `null` or fails the same validation rules as `POST …/servers` (`name`, `address`, `ssh_user`, `ssh_port`, `ssh_key_path`, `groups`, `environment_id`), or when an SSH field (`ssh_user`, `ssh_port`, `ssh_key_path`, or a non-empty `address`) is sent for a `local` server.
  - `409 name_taken` when `name` already belongs to another server in the same project.
- Status reset: changing `address`, `ssh_user`, `ssh_port`, `ssh_key_path`, or setting `uses_sudo` from `false` to `true`, resets `status` to `"not_tested"`, `test.tested_at` to `null` (database `tested_at = NULL`), and `test` to empty checks (database `test_json = "{}"`). Changing only `name`, `groups`, `environment_id`, or `uses_sudo` from `true` to `false` keeps the existing test result and status.
- Audit: records a single `server.updated` event containing before/after pairs for each field that actually changed (and records no event when nothing changed).
