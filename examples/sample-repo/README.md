# Sample Ansible repository

A small repository used by `scripts/demo.sh` and by tests. It is safe to run
against the local machine: its playbooks only read files and write into the
folder mangest gives them.

- `playbooks/fetch-file.yml` copies one file from the server into the run's
  artifacts folder, so it can be downloaded. Argument: `source_path`.
- `playbooks/ping.yml` checks that the chosen servers answer.
- `playbooks/web-only.yml` targets the `web` group only.
