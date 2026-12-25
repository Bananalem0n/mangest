# mangest

**Status: alpha (0.6.0-alpha).** The API, the page and the database may change
between versions. Back up `./data` and `master.key` before upgrading.

mangest lets a person who is not a DevOps specialist do routine server work
with one click. It runs Ansible playbooks from a git repository against
servers you add, stores encrypted credentials per project, enforces role
and environment permissions on who may start which run, and keeps a record
of every run with its output and artifacts.

Source: <https://github.com/Bananalem0n/mangest>. Read
[`CONTRIBUTING.md`](CONTRIBUTING.md) before sending a change,
[`SECURITY.md`](SECURITY.md) to report a vulnerability, and
[`CHANGELOG.md`](CHANGELOG.md) for what this version does.

## Trust: connect only repositories you trust

Permissions and the execution policy decide who may start a run, on which
servers. They do not limit what a started playbook does. That depends on
whether runs are isolated.

**Without isolation**, Ansible runs as mangest's own OS user, with the
network open. This is always so on macOS, and on Linux until the runner unit
below is installed. A playbook, and any code it loads from the repository
(inventory and vars plugins, lookups, roles, collections), can read and
change whatever that user can: the data folder with `master.key` and the
database, other projects' files, the credential files of runs in progress,
and the user's home folder. It can also do anything its SSH keys and become
passwords allow, on any server they open, targets or not.

**With isolation**, on Linux with systemd, each run is a systemd unit with a
throwaway user. It sees a read-only copy of its repository, its own
artifacts folder and the credentials it was given. mangest's data folder,
`/etc/mangest` and other runs are hidden from it. It cannot reach loopback
or the cloud metadata address, but the rest of the network stays open, and
it can still do anything its own credentials allow.

So connect only repositories whose writers you trust as much as whoever
runs mangest. Mutually untrusted teams need separate mangest installs, each
under its own OS user.

`--runner-isolation` (or `MANGEST_RUNNER_ISOLATION`; the flag wins) chooses
what happens. mangest probes the runner unit once, at start:

| Mode | The runner unit works | It is missing or fails the probe |
|---|---|---|
| `auto` (default) | Runs are isolated. | Runs are not isolated. Startup logs a warning. |
| `off` | Runs are not isolated. Startup logs a warning. | The same. |
| `required` | Runs are isolated. | Every run (task, custom, schedule, approval launch, webhook) is recorded as failed before Ansible starts, so nothing runs. |

Once the probe has passed, a run whose unit cannot start fails; it is not
run again outside the unit. macOS has no working backend, so there `auto`
means no isolation and `required` refuses every run.

To install the unit on a server, put the binary at
`/opt/mangest/bin/mangest` and the data in `/var/lib/mangest/data`, run
mangest as the user `mangest` (never root), then run
`deploy/host/install-runner.sh` as root and restart mangest. The binary and
every folder above it must belong to root and not be writable by anyone else.
Ansible must be the system package, in `/usr/bin`. It also needs polkit.

`deploy/host/install.sh` prepares a Debian or Ubuntu server with that
layout and runs the same script. It does not install the binary or polkit:
put the binary in place and run `apt-get install polkitd` first. Then run
`sudo bash deploy/host/install.sh` and `sudo systemctl restart mangest`, and
check `runner_isolation` in `GET /api/health`. Do the same after replacing the
binary: the installed unit must match the binary.

Isolated runs accept less: for example, SSH keys must be stored
credentials, not key paths, and a followed inventory must be a plain static
file. `GET /api/health` reports the mode and whether runs are isolated under
`runner_isolation`, and each run's evidence records its `sandbox`. Details:
[`docs/api-isolation.md`](docs/api-isolation.md).

## Build and start

mangest runs on Linux and macOS. It does not build on Windows.

You need Go 1.27 and [Bun](https://bun.sh/) 1.4 or later to build the full
binary with the embedded web UI. Build from a clone: `go install` from GitHub
does not work, because the module path is `mangest`. To run playbooks, `git`,
Ansible (`ansible`, `ansible-playbook` and `ansible-inventory`) and the OpenSSH
client (`ssh` and `ssh-keyscan`) must be on `PATH`. mangest starts without them.
`GET /api/health` says whether `git`, `ansible` and `ansible-playbook` are there;
it does not check the others.

```sh
git clone https://github.com/Bananalem0n/mangest.git
cd mangest
scripts/build.sh
./bin/mangest --listen 127.0.0.1:8080 --data ./data
```

Until a password is set, anyone who can reach that port on this machine acts
as the owner. On a shared machine, run `mangest set-password` first or start
with `--require-auth`.

To build the API binary without rebuilding the embedded web UI:

```sh
go build -o mangest ./cmd/mangest
```

Common flags and subcommands:

- `--listen`: `host:port` to listen on. The host must be `127.0.0.1`, `::1`
  or `localhost` unless `--allow-remote` is set.
- `--data`: folder for `mangest.db`, `master.key`, per-project `known_hosts`,
  and run artifacts (created if missing).
- `--key-file`: path to the 32-byte credential master key file (defaults to
  `<data>/master.key`, created automatically at mode `0600` on first start).
- `--allow-remote`: allow a `--listen` host that is not loopback. Forces
  sign-in.
- `--public-url https://...`: the address people use when mangest is behind a
  reverse proxy. Forces sign-in.
- `--require-auth`: require sign-in on loopback even before a password is set.
- `--secure-cookies`: always mark session cookies `Secure`.
- `--runner-isolation auto|off|required`: see the trust section above.
- `--allow-self-review`: let an environment that requires approval be set so
  that the person asking may approve their own run. Off by default.
- `--evidence-max-kib N`: the largest findings file read after a check run,
  64 to 8192 KiB (default 1024).
- `--allow-loopback-webhooks`: let webhooks reach this machine, for tests and
  demos. Refused with `--allow-remote`.
- `mangest set-password [--data ./data] [--email admin@localhost]`: set or
  reset the password of an existing account, at least 10 characters. It reads
  one line from standard input without a prompt, and a terminal shows what you
  type.
- `mangest rotate-key [--data ./data] [--key-file path] [--new-key-file path]`:
  re-encrypt every stored credential under a replacement master key while
  mangest is stopped. For `<data>/master.key` it makes the new key itself,
  unless `--new-key-file` names one, and leaves the old one beside it as
  `master.key.old`. Older backups need that key: move it somewhere safe, or
  delete it if you no longer need them. With `--key-file`, `--new-key-file`
  must name a key file that already exists.
- `mangest backup [--data ./data] --out backup.tar`: write the database
  (an online `VACUUM INTO` snapshot, safe while mangest runs) and every
  `known_hosts` file to one `0600` tar. `master.key` is left out on purpose;
  keep it somewhere else. The database and host files are copied separately.
  Stop mangest before a recovery backup if host keys could change during
  the copy. Run output, artifacts and executable revision snapshots are not
  included. Neither are mangest's copies of the connected repositories: they
  are fetched again after a restore.
- `mangest restore backup.tar --data ./new-data [--key-file master.key]`:
  unpack a backup into a new, empty folder (a folder that is not empty is
  refused), with owner-only permissions. `--key-file` copies the master key
  the credentials were sealed with in as `master.key`. An archive entry that
  would land outside the folder, or is not a plain file, is refused and
  nothing is restored. Then start mangest with `--data ./new-data`.
  Sync each repository once: the first sync fetches its copy again, at the
  branch's current commit, with the stored credential. Until then its scan
  and task forms ask you to sync; a run or schedule that needs no approval
  syncs by itself. The machine must be able to reach each repository's
  address. For a repository reached over SSH, confirm its git host's key
  again in the repository's settings if a sync asks for it; backups from
  before git host keys were included need this.
  Check the restored schedules before relying on them. If an approved
  revision is missing, request a fresh review. Restoring the database
  does not undo changes already made to servers.
- `mangest emergency-stop --data DIR --project ID --reason TEXT`: with mangest
  stopped, switch on a project's emergency stop, so that no run of it starts.
  See [`docs/emergency-stop-cli.md`](docs/emergency-stop-cli.md).
- `mangest runner-unit --data DIR [--bin path] --print unit|polkit`: print the
  systemd unit or polkit rule that `deploy/host/install-runner.sh` installs.
  (`run-exec` and `run-artifacts` are internal: only that unit calls them.)
- `mangest upgrade-impact [--data ./data]`: with mangest stopped, list by
  project the schedules the upgrade to approvals that cover the exact code
  will hold for a fresh review, and the requests it will cancel. It opens
  the database read-only and changes nothing.
- `--keep-logs-days N` / `--keep-artifacts-days N`: delete the output log /
  artifacts of runs that ended more than N days ago, checked hourly. The run
  record stays in history. `0` (default) keeps them for ever.
- `./bin/mangest --version` prints the version (`mangest 0.6.0-alpha`). The
  version is in the file `VERSION`; `scripts/build.sh` stamps it in. A plain
  `go build` says `dev`.

Stop it with Ctrl-C or `SIGTERM`. Check that it is up:

```sh
curl http://127.0.0.1:8080/api/health
```

The API contracts are in `docs/`. Start with [`docs/api.md`](docs/api.md);
[`docs/api-slice-2.md`](docs/api-slice-2.md) to
[`docs/api-slice-9.md`](docs/api-slice-9.md) each add to the ones before.
By topic there are also [execution of approved runs](docs/api-execution.md),
[execution policy](docs/api-iam.md), [runner isolation](docs/api-isolation.md),
[emergency stop](docs/api-emergency-stop.md) and
[what it does to reads](docs/api-emergency-reads.md),
[suggested tasks](docs/api-suggestions.md) and
[favorites, run results and presets](docs/api-workspace.md).

## Start with the starter pack

A new install has no task to run until someone writes a playbook.
[`examples/starter-pack/`](examples/starter-pack/README.md) holds eight
ready-made tasks for Debian, Ubuntu and RHEL-family servers: security
updates, restarts after updates, clock sync, automatic security updates,
a monitoring agent, a disk space report, SSH sign-in rules and a report of
who can sign in. They have not yet been run on a Linux server; its README
says what was proven and what was not.

1. Copy the folder into a git repository of your own, so that
   `playbooks/` and `.mangest/` are at its top.
2. Connect that repository in mangest, and in its panel tick **Task files**.
3. Run each task as a dry run on one server, then pin servers and switch
   on **This is a standard** for the ones every server should meet.

## Running it for a team

For shared team use on a server:

1. **Create an owner password** before exposing sign-in remotely:

   ```sh
   ./bin/mangest set-password --data ./data
   ```

   This sets it for the first account, `admin@localhost`. `--email` picks
   another account, which must already exist.

2. **Put mangest behind a TLS reverse proxy** (Caddy, nginx, or similar)
   forwarding HTTPS traffic to loopback `127.0.0.1:8080`, and disable
   response buffering on `/api/projects/*/runs/*/output` so live run logs
   stream immediately via Server-Sent Events (SSE). Pass your external base
   URL and enforce secure session cookies:

   ```sh
   ./bin/mangest --listen 127.0.0.1:8080 --data ./data \
     --public-url https://mangest.example.com --secure-cookies
   ```

   `--public-url` always requires sign-in, as `--allow-remote` does: behind
   a proxy every request reaches mangest from loopback, so it cannot tell
   you from a visitor. `--require-auth` is no longer needed with it. If no
   password exists yet, mangest prints a one-time `setup_token` at start,
   needed to claim the owner account.

   If mangest must bind directly on a non-loopback address, add
   `--allow-remote` (which also forces authentication for all callers).

3. **Back up both `<data>/mangest.db` and `<data>/master.key`** (or your
   external `--key-file`); `mangest backup` covers the database and
   `known_hosts`, store the key apart from it. Encrypted SSH keys, sudo/vault passwords, git
   tokens, and task secrets cannot be decrypted without the matching 32-byte
   master key. Rotate keys offline using `mangest rotate-key`.

4. **Trust SSH host keys cleanly**: mangest checks each project's
   `known_hosts` file with strict host-key verification. Add SSH servers and
   click **Trust host key** (or call `POST …/trust-host-key`) to pin their
   fingerprints before running playbooks.

5. **On Debian or Ubuntu, `deploy/host/install.sh` sets up a service.** Build
   with `scripts/build.sh`, copy `bin/mangest` to `/opt/mangest/bin/mangest`
   (owned by root, mode 0755) and run `sudo bash deploy/host/install.sh`. The
   listen address is in `/etc/mangest/env`. Sign-in is always on: find the
   one-time token with `sudo journalctl -u mangest | grep setup_token`. Behind a
   proxy, add `--public-url` to `ExecStart` with `sudo systemctl edit mangest`
   (put an empty `ExecStart=` line before the new one). A timer keeps the last
   seven nightly backups in `/var/backups/mangest/nightly`, on the same machine
   and without `master.key`: copy both somewhere else.

## Known limits

- A playbook from a connected repository runs with mangest's own rights
  unless the runner unit is installed and isolation is on. Repository authors
  are trusted.
- Run output and artifacts have no size limit, and are kept for ever unless
  `--keep-logs-days` and `--keep-artifacts-days` are set.
- Webhooks may be sent to private network addresses. Loopback and link-local
  addresses are refused.
- Everyone in a project, viewers included, can see its runs and their status.
  Operators and admins, whoever started a run, and people who may run its task
  can also read its output and download its artifacts.
- Hiding secrets in run output is best effort. It does not cover artifacts, or
  a secret printed in an encoded form such as base64. Use `no_log: true` in the playbook.
- Behind a reverse proxy, the sign-in limit counts the proxy as one client, so
  one person's failed sign-ins can lock out others for a few minutes.
- This is alpha software. There is no promise that an upgrade keeps working
  with your data.

## Check

```sh
scripts/check-alpha.sh --fast
```

This is the check CI runs on every pull request. It compares the frozen files
with their tags, then runs `gofmt`, `go vet`, the Go tests and, when `web/`
differs from `main`, the page's tests, types and lint. It ends with
`ALPHA FAST CHECK PASSED`. It needs:

- a git clone with the tags `slice-1-frozen` and `slice-2-frozen`, and a local
  `main` branch (without one, the page is always checked);
- Go 1.27, Bun 1.4 or later, Ansible and `python3` on `PATH`;
- a git name and email, for the tests that make commits.

`scripts/check-alpha.sh --race` is the full gate, which runs nightly: every
test again with the race detector, the build, the demos and the data model
check. It also needs a C compiler (for the race detector), `curl` and
`openssl`. `scripts/check.sh` is the frozen check of the first version.

The tests run `git` and Ansible against this machine only, in temporary
folders.

## License

mangest™ © 2026 Ukasyah Dewastoro. Licensed under the GNU Affero General
Public License, version 3 (AGPL-3.0); see `LICENSE.md`.

The licences of the libraries in a built binary are in
[`THIRD_PARTY_NOTICES.md`](THIRD_PARTY_NOTICES.md).
