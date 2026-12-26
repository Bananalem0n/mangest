# Changelog

## Unreleased

- A container image can be built from `deploy/container/Dockerfile`, about
  105 MB, and started with `deploy/container/compose.yaml`. It has ansible-core
  2.22.1 from Alpine Linux 3.25, not the 2.16.3 that CI tests with. No image is
  published yet. See "Run it in a container" in [`README.md`](README.md).

## 0.6.0-alpha - first public release

- Connect git repositories, read only, and run their Ansible playbooks from a
  web page, with live output, dry runs, history and artifact downloads.
- Tasks: saved playbooks with a plain name and a form, made in the page or from
  task files in the repository; pinned servers, favorites and presets.
- Servers added by hand or followed from an inventory file, with connection
  tests, server facts and strict SSH host key checks.
- Projects, people, groups and roles; protected environments; an execution
  policy that limits who may start what on which servers.
- Encrypted credentials: SSH keys, sudo and vault passwords, git tokens and task
  secrets, with `mangest rotate-key`.
- Schedules, two-person approval and outgoing webhooks.
- Standards: a grid of which servers meet a task, with findings, exceptions and
  references for each control.
- An emergency stop for each project, in the API and on the command line.
- Optional isolation of runs on Linux through a systemd unit.
- Local sign-in, use behind a reverse proxy, and backup and restore.
- Example task packs in `examples/`.

This is alpha software: the API, the page and the database may change between
versions. See "Known limits" in [`README.md`](README.md).
