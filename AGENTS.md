# mangest: working on the code

For people and coding agents alike. mangest is a web service that lets a
person who is not a DevOps specialist do routine server work with one click.
It runs Ansible playbooks from a git repository against servers. The service
is Go (`cmd/`, `internal/`); the page is React, built with Bun and Vite
(`web/`).

Read first:

- `README.md`: what it does, the trust boundary and the known limits.
- `docs/api.md`, then `docs/api-slice-2.md` to `docs/api-slice-9.md`: the API
  contracts. Each adds to the ones before, and wins where it says
  **Replaces**. The other `docs/api-*.md` files are contracts by topic.
- `docs/data-model/data-model.sql`: every migration from 0005 on, in order. The
  tables of the first version are in `internal/store/migrations`, 0001 to 0004.
  `docs/data-model/check.py` applies the sections and checks what they promise.
- `CONTRIBUTING.md`: how to send a change.

## Build

```sh
scripts/build.sh                      # bin/mangest, with the page in it
go build -o mangest ./cmd/mangest     # the API only
```

It needs Go 1.27 and Bun 1.4 or later. Use `bun`, not `npm`, `npx` or `yarn`.
The version is in one file, `VERSION`; `scripts/build.sh` stamps it into the
binary.

## Check

While you work, test only the package you changed:

```sh
go test ./internal/<pkg>/...
```

Before a pull request, run the check CI runs. It must end with
`ALPHA FAST CHECK PASSED`:

```sh
scripts/check-alpha.sh --fast
```

`scripts/check-alpha.sh --race` is the full gate, which runs nightly. Add
`-race` to your own test command when a change touches how a run starts,
sign-in or secrets.

## Frozen files

Do not edit these, add files under them, or move the tags:

| Tag | Files |
|---|---|
| `slice-1-frozen` | `docs/api.md`, `scripts/check.sh`, `scripts/demo.sh`, `examples/sample-repo/` |
| `slice-2-frozen` | `docs/api-slice-2.md`, `scripts/check-slice-2.sh`, `scripts/demo-slice-2.sh`, `examples/sample-repo-2/` |

They are the first two contracts, with the scripts that prove them. Keeping
them fixed shows that later work has not broken what was promised. The check
compares them with the tags. If one is wrong, open an issue; do not work
around it.

## Rules

- **This machine only.** Tests run `git` and Ansible against this machine
  only, in temporary folders. No test may reach another host. The built page
  loads nothing from another host.
- **No credentials.** No test or script may read your SSH keys, SSH agent,
  tokens or `.env` files. Use dummy values in tests, and example names and
  addresses such as `web-1.example.com` and `192.0.2.10`.
- **Clean up.** A test leaves no process running and no file behind.
- **The product's own rules.** mangest never writes to a connected
  repository. It listens on loopback only unless started with
  `--allow-remote`, which forces sign-in. It stores no secret in plain text in
  the database or its own log, and hides the secrets it knows in run output as
  far as it can (see "Known limits" in `README.md`).

## Going easy on the machine

The tests start many processes, and some packages take several minutes. Run
anything over more than one package at low priority:

```sh
nice -n 15 env GOFLAGS=-p=2 go test ./...
```

## Source size

`python3 -B scripts/source_sizes.py` lists large files. The check reports
changed files only. These are prompts for review, not limits.

## Style

- Go standard library first. Keep packages small, with errors wrapped and
  returned, not logged and swallowed.
- Messages a user sees are one or two plain sentences that say what happened
  and what to do. No Ansible jargon in them: the raw text goes in `detail`.
- Comments explain why, not what.
