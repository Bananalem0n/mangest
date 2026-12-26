# mangest

mangest is a self-hosted web page for routine server work: a person who is not
a DevOps specialist picks a task and runs it with one click. Each task is an
Ansible playbook from a git repository that you connect. It is for teams where
a few people write playbooks and others need to run them.

**Status: alpha (0.6.0-alpha), maintained by one person.** The API, the page
and the database may change between versions. Back up the data folder and
`master.key` before upgrading.

By default, only the machine that runs mangest can reach it. Connect only
repositories you trust: without [isolation](#trust-and-isolation), a playbook
can do whatever the user that runs mangest can.

- [What it does](#what-it-does)
- [Quick start](#quick-start)
- [First tasks: the starter pack](#first-tasks-the-starter-pack)
- [Trust and isolation](#trust-and-isolation)
- [Running it for a team](#running-it-for-a-team)
- [Backup and restore](#backup-and-restore)
- [Command reference](#command-reference)
- [Known limits](#known-limits)
- [Documentation](#documentation)
- [Development](#development)
- [Contributing](#contributing), [Security](#security), [License](#license)

## What it does

- Connects git repositories read-only and runs their Ansible playbooks, with
  live output and dry runs.
- Turns a playbook into a task with a plain name and a form. You make tasks in
  the page or keep them as files in the repository.
- Runs against servers you add by hand or follow from an inventory file, with
  connection tests and strict SSH host key checks.
- Limits who may start which run on which servers, with projects, groups and
  roles. A real run on servers in a protected environment must be confirmed. A
  project admin can add allow and deny rules in an
  [execution policy](docs/api-iam.md).
- Stores SSH keys, passwords, git tokens and task secrets encrypted, for each
  project.
- Runs tasks on a schedule, asks a second person for approval where you require
  it, and sends webhooks.
- Lets you mark a task as a standard that its servers should always meet, and
  shows which servers meet it, with findings and exceptions.
- Keeps a record of every run, with its output and artifacts.
- Stops every new run of a project with one emergency stop.

[`CHANGELOG.md`](CHANGELOG.md) lists what this version holds.

## Quick start

mangest runs on Linux and macOS. It does not build on Windows. Building from
source is the only way to get it: there are no prebuilt binaries, packages or
container images. To build a container image yourself, see
[Run it in a container](#run-it-in-a-container).

To build it, you need `git`, Go 1.27 and [Bun](https://bun.sh/) 1.4 or later.

To run playbooks, these must be on `PATH`: `git`, Ansible (`ansible`,
`ansible-playbook` and `ansible-inventory`) and the OpenSSH client (`ssh` and
`ssh-keyscan`). mangest starts without them.

```sh
git clone https://github.com/Bananalem0n/mangest.git
cd mangest
scripts/build.sh
```

Build from a clone: `go install` from GitHub does not work, because the module
path is `mangest`.

**Until a password is set, anyone who can reach mangest's port on this machine
acts as the owner.** On a shared machine, set a password before the first
start. `set-password` prints no prompt: type a password of at least 10
characters and press Enter. The terminal shows what you type.

```sh
./bin/mangest set-password --data ./data
```

Start mangest:

```sh
./bin/mangest --listen 127.0.0.1:8080 --data ./data
```

Open <http://127.0.0.1:8080/>. If you set a password, sign in as
`admin@localhost`. A new install has one empty project, "Default project", and
opens on its Overview. The **Servers** page lists the steps from there to a
first run.

mangest runs in the foreground. From another terminal, check that it is up:

```sh
curl http://127.0.0.1:8080/api/health
```

The reply also says whether `git`, `ansible` and `ansible-playbook` are there.
It does not check the other programs.

Stop mangest with Ctrl-C or `SIGTERM`.

## First tasks: the starter pack

A new install has no task to run until someone writes a playbook.
[`examples/starter-pack/`](examples/starter-pack/README.md) holds eight
ready-made tasks for Debian, Ubuntu and RHEL-family servers: security updates,
restarts after updates, clock sync, automatic security updates, a monitoring
agent, a disk space report, SSH sign-in rules and a report of who can sign in.

**They have not yet been run on a Linux server.** The pack's README says what
was proven, what was not, and what the servers need. Try them on a test server
first.

1. Copy the folder into a git repository of your own, so that `playbooks/` and
   `.mangest/` are at its top.
2. In mangest, add a server and
   [confirm its SSH host key](#confirm-ssh-host-keys).
3. Connect your repository. Then open its settings and tick **Read the task
   files in .mangest/tasks/**.
4. Run each task with **Dry run** ticked, on one server, and read what it says.
5. For a task that servers should always meet, open its Edit page, pin it to
   the server groups it applies to, then tick **This is a standard**. A server
   meets it when a dry run would change nothing.

[`examples/home-servers/`](examples/home-servers/README.md) is a second pack,
with maintenance and CIS Level 1 tasks for Ubuntu 24.04 and AlmaLinux 10. It
has not been run on a Linux server either. It does not cover every control of
the CIS benchmarks, and passing its checks does not make a server compliant.

## Trust and isolation

**Connect only repositories whose writers you trust as much as whoever runs
mangest.** Mutually untrusted teams need separate mangest installs, each under
its own OS user.

Permissions and the execution policy decide who may start a run, and on which
servers. They do not limit what a started playbook does. That depends on
whether runs are isolated.

**Without isolation**, Ansible runs as mangest's own OS user, with the network
open. This is always so on macOS. On Linux it is so until you
[install the runner unit](#install-the-runner-unit), the systemd unit that
mangest starts for each isolated run. A playbook, and any code it loads from
the repository (inventory and vars plugins, lookups, roles, collections), can
read and change whatever that user can:

- the data folder, with `master.key` and the database;
- other projects' files, and the credential files of runs in progress;
- the user's home folder.

It can also do anything its SSH keys and become passwords allow, on any server
they open, whether or not that server is a target of the run.

**With isolation**, on Linux with systemd, each run is its own instance of the
runner unit, with a throwaway user. It sees a read-only copy of its repository,
its own artifacts folder and the credentials it was given. mangest's data
folder, `/etc/mangest` and other runs are hidden from it. It cannot reach
loopback or the cloud metadata address. The rest of the network stays open, and
the run can still do anything its own credentials allow.

### Isolation modes

Set the mode with `--runner-isolation` or the environment variable
`MANGEST_RUNNER_ISOLATION`. If both are set, the flag wins. mangest probes the
runner unit once, at start:

| Mode | The runner unit works | It is missing or fails the probe |
|---|---|---|
| `auto` (default) | Runs are isolated. | Runs are not isolated. Startup logs a warning. |
| `off` | Runs are not isolated. Startup logs a warning. | The same. |
| `required` | Runs are isolated. | Every run (task, custom, schedule, approval launch, webhook) is recorded as failed before Ansible starts, so nothing runs. |

Once the probe has passed, a run whose unit cannot start fails. It is not run
again outside the unit. macOS has no working backend, so there `auto` means no
isolation and `required` refuses every run.

`GET /api/health` reports the mode, and whether runs are isolated, under
`runner_isolation`. Each run's evidence records its `sandbox`.

Isolated runs accept less. For example, SSH keys must be stored credentials,
not key paths, and a followed inventory must be a plain static file. See
[`docs/api-isolation.md`](docs/api-isolation.md).

### Install the runner unit

On Debian or Ubuntu, [the service installer](#install-it-as-a-service) installs
the unit too. On another Linux system with systemd (the unit is tested only on
Ubuntu 24.04):

1. Put the binary at `/opt/mangest/bin/mangest`. The binary and every folder
   above it must belong to root and not be writable by anyone else.
2. Run mangest as the user `mangest`, never root, with its data in
   `/var/lib/mangest/data`.
3. Install polkit, and Ansible as the system package, in `/usr/bin`.
4. Run the script from the clone, as root, then restart mangest:

   ```sh
   sudo bash deploy/host/install-runner.sh
   ```

5. Check `runner_isolation` in `GET /api/health`.

Run the script and restart mangest again each time you replace the binary: the
installed unit must match it.

## Running it for a team

### Set the owner's password

If you did not do this in the quick start, do it before anyone else can reach
mangest:

```sh
./bin/mangest set-password --data ./data
```

It sets the password of the first account, `admin@localhost`. `--email` picks
another account, which must already exist.

If sign-in is required and no password exists yet, mangest prints a one-time
`setup_token` at start. You need it to claim the owner account in the page.

### Put it behind a reverse proxy

mangest speaks plain HTTP. Keep it on loopback, with a TLS reverse proxy (Caddy,
nginx or similar) that forwards HTTPS traffic to `127.0.0.1:8080`. Turn off
response buffering on `/api/projects/*/runs/*/output`, so that live output,
sent as Server-Sent Events, arrives at once. Then give mangest its outside
address:

```sh
./bin/mangest --listen 127.0.0.1:8080 --data ./data \
  --public-url https://mangest.example.com --secure-cookies
```

`--public-url` always requires sign-in: behind a proxy every request reaches
mangest from loopback, so it cannot tell you from a visitor. You do not need
`--require-auth` with it.

If mangest must listen on an address that is not loopback, add
`--allow-remote`. It requires sign-in too. Do not use a public address without
TLS: passwords would cross the network in the clear.

### Install it as a service

On Debian or Ubuntu, `deploy/host/install.sh` installs Ansible, git and curl,
makes the user `mangest` and its folders, and sets up the service, the runner
unit and a nightly backup. It does not install the binary or polkit, so do
those first:

```sh
scripts/build.sh
sudo install -D -o root -g root -m 0755 bin/mangest /opt/mangest/bin/mangest
sudo apt-get update && sudo apt-get install polkitd
sudo bash deploy/host/install.sh
sudo systemctl restart mangest
```

Sign-in is always on. Each start without a password makes a new one-time token,
and only the newest works. Once mangest is up, show it with:

```sh
sudo journalctl -u mangest | grep setup_token | tail -n 1
```

- **Address:** the listen address is in `/etc/mangest/env`.
- **Proxy:** run `sudo systemctl edit mangest` and add these lines. The empty
  `ExecStart=` is needed. Then restart mangest.

  ```ini
  [Service]
  ExecStart=
  ExecStart=/opt/mangest/bin/mangest --listen ${MANGEST_LISTEN} --data /var/lib/mangest/data --allow-remote --public-url https://mangest.example.com
  ```

- **Isolation:** check `runner_isolation` in `GET /api/health`.
- **New binary:** after replacing it, run `install.sh` again and restart
  mangest.
- **Backups:** a timer keeps the last seven nightly backups in
  `/var/backups/mangest/nightly`. They are on the same machine and do not hold
  `master.key`. Copy both somewhere else.

### Run it in a container

No image is published yet. Build one from a clone, with Docker or Podman:

```sh
docker build -f deploy/container/Dockerfile -t mangest .
```

The image is about 105 MB (measured on arm64). It is Alpine Linux 3.25 with
mangest, git, the OpenSSH client and `ansible-core`, which has the
`ansible.builtin` modules only. One collection is added, `ansible.posix`,
because mangest itself needs it to read Ansible's results.

**Its Ansible is newer than the one mangest is tested with.** The image has
ansible-core 2.22.1. CI and the service installer use Ubuntu 24.04's, which is
2.16.3. Two differences matter most:

- Servers need Python 3.9 or later. 2.16 also managed servers with Python 2.7
  or 3.6, such as RHEL 8 with its own Python.
- A `when:` condition must give true or false. 2.16 also took a text value as
  true; 2.22 fails the task. Try your playbooks with **Dry run** first.

Start it, with the port on this machine only and the data in a volume:

```sh
docker run -d --name mangest --restart unless-stopped \
  -p 127.0.0.1:8080:8080 -v mangest-data:/var/lib/mangest mangest
```

- **Sign-in is always on.** Inside a container mangest must listen on every
  address, which needs `--allow-remote`. A new install prints a one-time
  token. Show it, then open <http://127.0.0.1:8080/> and claim the owner
  account with it:

  ```sh
  docker logs mangest 2>&1 | grep setup_token | tail -n 1
  ```

  To set the password without the page, before the first start:

  ```sh
  docker run --rm -i -v mangest-data:/var/lib/mangest mangest \
    set-password --data /var/lib/mangest/data
  ```

- **Keep the port on loopback.** mangest speaks plain HTTP, so
  `-p 127.0.0.1:8080:8080` publishes it to this machine only. For other
  people, put a TLS reverse proxy in front, as in
  [Put it behind a reverse proxy](#put-it-behind-a-reverse-proxy). Arguments
  after the image name replace the image's own, so give all of them:

  ```sh
  docker run -d --name mangest --restart unless-stopped \
    -p 127.0.0.1:8080:8080 -v mangest-data:/var/lib/mangest mangest \
    --listen 0.0.0.0:8080 --data /var/lib/mangest/data --allow-remote \
    --public-url https://mangest.example.com --secure-cookies
  ```

- **Collections go in the volume.** Install the ones your playbooks use in the
  running container. They stay there when you replace the container:

  ```sh
  docker exec mangest ansible-galaxy collection install community.general
  ```

  Or build the image with all the community collections, with
  `--build-arg ANSIBLE_PACKAGE=ansible`. It is then about 332 MB.
- **Runs are not isolated.** The runner unit needs systemd, which the
  container does not have, so `auto` means no isolation and `required` refuses
  every run. A playbook runs as mangest's own user inside the container and
  can read the data folder, `master.key` included. The container keeps a
  playbook away from the rest of the host. It does not keep it away from
  mangest's own data, or from anything its credentials open.
- **The volume holds everything.** `/var/lib/mangest` is the home of the user
  `mangest` (uid 10001): the data folder with `master.key`, and Ansible's own
  files. To mount a folder of the host instead, give it to uid 10001 first.
  [Back it up](#backup-and-restore) as you would any other install.

- **To update** Alpine, Ansible and git, build again with `--pull --no-cache`
  and replace the container. The volume keeps your data.

Or start it with Docker Compose. `deploy/container/compose.yaml` does the same,
and locks the container down further: its root file system is read-only, it has
no Linux capabilities, and no process in it can gain privileges.

```sh
docker compose -f deploy/container/compose.yaml up -d --build
docker compose -f deploy/container/compose.yaml logs | grep setup_token | tail -n 1
```

The comments in the file say how to change the port and add flags. Compose
names the volume `mangest_data`, so it does not pick up the data of a container
started with `docker run` as above.

`deploy/container/test.sh` builds the image, checks a container made from it,
and runs a playbook in it, both with plain `docker run` and with the Compose
file. CI runs it on every pull request.

### Confirm SSH host keys

mangest checks SSH host keys strictly. A run cannot start on an SSH server
until a project admin has confirmed its key. Open the server in the page,
choose **Review the key**, compare the fingerprint with the server's own, and
choose **Confirm this key**. The API call is `POST …/trust-host-key`.

## Backup and restore

A usable backup has two parts: the archive that `mangest backup` writes, and
the master key. Store them apart.

```sh
./bin/mangest backup --data ./data --out backup.tar
```

The archive holds the database and every `known_hosts` file: the confirmed host
keys of servers and git hosts. It does not hold:

- `master.key`, or your `--key-file`;
- run output and artifacts;
- executable revision snapshots: the copies of a repository's files at one
  commit that mangest keeps for requests and schedules that need approval;
- mangest's copies of the connected repositories, which are fetched again after
  a restore.

The archive is one tar file with mode `0600`. The command is safe while mangest
runs: it takes an online snapshot of the database (`VACUUM INTO`). The host key
files are copied separately, so stop mangest before a recovery backup if host
keys could change during the copy.

### Keep the master key

The master key is a 32-byte key in `<data>/master.key`, made on first start
with mode `0600`. Without the matching key, nobody can decrypt the stored SSH
keys, sudo and vault passwords, git tokens and task secrets. The backup leaves
it out on purpose: a file with both would give every credential to whoever gets
it.

### Restore

1. Restore into a new or empty folder, and give the master key that was in use
   when the backup was made:

   ```sh
   ./bin/mangest restore backup.tar --data ./new-data --key-file master.key
   ```

   Only its owner may have access to the key file (`chmod 600 master.key`), or
   restore refuses it. The key is copied in as `master.key`. A folder that is
   not empty is refused. An archive entry that would land outside the folder, or
   is not a plain file, is refused too, and nothing is restored. The restored
   files are readable by their owner only.
2. If the old mangest still runs, stop it. Both would start the same schedules.
3. Start mangest on the new folder:

   ```sh
   ./bin/mangest --data ./new-data
   ```

4. Sync each repository once. The first sync fetches its copy again, at the
   branch's current commit, with the stored credential, so the machine must be
   able to reach the repository's address. Until then its scan and task forms
   ask you to sync. A run or schedule that needs no approval syncs by itself.
5. If a sync over SSH asks for it, confirm the git host's key again in the
   repository's settings. Backups from before git host keys were included need
   this.
6. Check the schedules before relying on them. The backup leaves out the
   revision snapshots that schedules needing approval use. If an approved
   revision is missing, ask for a fresh review.

Restoring the database does not undo changes already made to servers.

### Rotate the master key

Stop mangest, then run:

```sh
./bin/mangest rotate-key --data ./data
```

This encrypts every stored credential again under a new key. The old key stays
beside it as `master.key.old`, and the next rotation overwrites that file.
Older backups need that key: move it somewhere safe, or delete it if you no
longer need them.

`--new-key-file` names a key to use instead of a generated one. If your key is
not in the data folder, give both `--key-file` and `--new-key-file`; the new
key file must already exist, with mode `0600`.

## Command reference

`./bin/mangest --help` prints the same flags.

### Server flags

| Flag | Default | What it does |
|---|---|---|
| `--listen host:port` | `127.0.0.1:8080` | The address to listen on. The host must be `127.0.0.1`, `[::1]` or `localhost` unless `--allow-remote` is set. |
| `--data folder` | `./data` | The folder for `mangest.db`, `master.key`, `known_hosts` files, repository copies and run files. Made if missing. |
| `--key-file path` | `<data>/master.key` | The [master key](#keep-the-master-key) file. A file named here must already exist, with mode `0600`. |
| `--public-url URL` | none | The address people use when mangest is [behind a reverse proxy](#put-it-behind-a-reverse-proxy). Requires sign-in. |
| `--allow-remote` | off | Allows a `--listen` host that is not loopback. Requires sign-in. |
| `--require-auth` | off | Requires sign-in on loopback even before a password is set. |
| `--secure-cookies` | off | Always marks session cookies `Secure`. |
| `--runner-isolation mode` | `auto` | `auto`, `off` or `required`: see [Isolation modes](#isolation-modes). |
| `--allow-self-review` | off | Lets an environment that requires approval be set so that the person asking may approve their own run. |
| `--keep-logs-days N` | `0` | Deletes the output of runs that ended more than N days ago, checked hourly. The run stays in history. `0` keeps it for ever. |
| `--keep-artifacts-days N` | `0` | The same for artifacts. |
| `--evidence-max-kib N` | `1024` | The largest findings file read after a check run, from 64 to 8192 KiB. |
| `--allow-loopback-webhooks` | off | Lets webhooks reach this machine, for tests and demos. Refused with `--allow-remote`. |
| `--version` | | Prints the version and exits. |

### Subcommands

| Command | What it does |
|---|---|
| `mangest set-password [--data ./data] [--email admin@localhost]` | Sets or resets the password of an existing account, at least 10 characters, read from standard input. |
| `mangest backup [--data ./data] --out backup.tar` | Writes a [backup](#backup-and-restore). The file must not exist yet. |
| `mangest restore backup.tar --data ./new-data [--key-file master.key]` | [Restores](#restore) a backup into a new, empty folder. |
| `mangest rotate-key [--data ./data] [--key-file path] [--new-key-file path]` | [Replaces the master key](#rotate-the-master-key), with mangest stopped. |
| `mangest emergency-stop --data DIR --project ID --reason TEXT` | With mangest stopped, switches on a project's emergency stop, so that no run of it starts. See [`docs/emergency-stop-cli.md`](docs/emergency-stop-cli.md). |
| `mangest upgrade-impact [--data ./data]` | With mangest stopped, lists by project the schedules that upgrading an older database will hold for a fresh review, and the requests it will cancel. Changes nothing. |
| `mangest runner-unit --data DIR [--bin path] --print unit\|polkit` | Prints the systemd unit or polkit rule that `deploy/host/install-runner.sh` installs. |

`run-exec` and `run-artifacts` are internal: only the runner unit calls them.

## Known limits

- A playbook from a connected repository runs with mangest's own rights
  unless the runner unit is installed and isolation is on. Repository authors
  are trusted.
- In a container, runs are never isolated: the runner unit needs systemd.
- Run output and artifacts have no size limit, and are kept for ever unless
  `--keep-logs-days` and `--keep-artifacts-days` are set.
- Webhooks may be sent to private network addresses. Loopback and link-local
  addresses are refused.
- Everyone in a project, viewers included, can see its runs and their status.
  Operators and admins, whoever started a run, and people who may run its task
  can also read its output and download its artifacts.
- Hiding secrets in run output is best effort. It does not cover artifacts, or
  a secret printed in an encoded form such as base64. Use `no_log: true` in the
  playbook.
- Behind a reverse proxy, the sign-in limit counts the proxy as one client, so
  one person's failed sign-ins can lock out others for a few minutes.
- This is alpha software. There is no promise that an upgrade keeps working
  with your data.

## Documentation

The API contracts are in `docs/`. Start with [`docs/api.md`](docs/api.md).
mangest was built in numbered steps, called slices. Each slice's file adds to
the ones before:

- [slice 2](docs/api-slice-2.md): people, projects, environments and inventory
  files
- [slice 3](docs/api-slice-3.md): tasks and task files
- [slice 4](docs/api-slice-4.md): sign-in and remote use
- [slice 5](docs/api-slice-5.md): the master key and credentials
- [slice 6](docs/api-slice-6.md): pinned servers and drafted forms
- [slice 7](docs/api-slice-7.md): schedules, approval and webhooks
- [slice 8](docs/api-slice-8.md): standards, server facts and the overview
- [slice 9](docs/api-slice-9.md): control evidence

By topic:

- [execution of approved runs](docs/api-execution.md)
- [execution policy](docs/api-iam.md)
- [runner isolation](docs/api-isolation.md)
- [emergency stop](docs/api-emergency-stop.md) and
  [what it does to reads](docs/api-emergency-reads.md)
- [suggested tasks](docs/api-suggestions.md)
- [favorites, run results and presets](docs/api-workspace.md)

The database schema is in
[`docs/data-model/data-model.sql`](docs/data-model/data-model.sql), with a
[diagram](docs/diagrams/data-model.png). [`docs/PRD.md`](docs/PRD.md) is the
early requirements draft: it explains the intent, not what is built.

## Development

To build the API without the web page, which needs no Bun:

```sh
go build -o mangest ./cmd/mangest
```

The version is in the file `VERSION`, and `scripts/build.sh` stamps it in. A
plain `go build` says `dev`.

Before a pull request, run the check that CI runs:

```sh
scripts/check-alpha.sh --fast
```

It checks that the frozen files, which must not change (listed in
[`AGENTS.md`](AGENTS.md)), still match their git tags, and tests the helper
scripts. Then it runs `gofmt`, `go vet`, the Go tests and, when `web/` differs
from `main`, the page's tests, types and lint. It ends with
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

## Contributing

Read [`CONTRIBUTING.md`](CONTRIBUTING.md) before sending a change, and
[`AGENTS.md`](AGENTS.md) for the rules of the code.

## Security

Do not report a vulnerability in a public issue: follow
[`SECURITY.md`](SECURITY.md).

## License

mangest™ © 2026 Ukasyah Dewastoro. Licensed under the GNU Affero General
Public License, version 3 (AGPL-3.0); see [`LICENSE.md`](LICENSE.md).

The licences of the libraries in a built binary are in
[`THIRD_PARTY_NOTICES.md`](THIRD_PARTY_NOTICES.md).
