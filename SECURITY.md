# Security

## Supported version

Only the latest 0.x alpha gets fixes. Older versions do not.

Build with the latest Go 1.27 patch release. Fixes in Go's standard library
reach mangest only when it is built again with a newer Go.

## Report a vulnerability

Do not open a public issue. On GitHub, open the repository's **Security** tab
and choose **Report a vulnerability**. Only the maintainer sees the report.

mangest is maintained by one person, so an answer may take some days.

Please include:

- the version (`mangest --version`) or commit, and the operating system;
- how mangest was started: its flags, whether sign-in was on, whether a
  reverse proxy was in front, and `runner_isolation` from `GET /api/health`;
- the role of the person or program making the attack;
- the steps to reproduce it, and what an attacker gains.

Leave out real passwords, keys, tokens and host names.

## In scope

- Getting past sign-in, a role, the execution policy, an approval or an
  emergency stop.
- Reading or changing another project's data through the API.
- Reading a stored credential or `master.key` through the API, the page, a log
  or a backup.
- Escaping the runner unit when isolation is on.
- Making the page or the API run something the signed-in person did not ask for.
- Unsafe defaults in `deploy/host`.

## The trust boundary

mangest trusts these, by design:

- **Whoever can write to a connected repository.** Unless the runner unit is
  installed and isolation is on, a playbook runs with mangest's own rights. It
  can read the database and `master.key`.
- **Whoever can reach the loopback port before a password is set.** They act as
  the owner. Use `mangest set-password` or `--require-auth`.
- **Whoever can read mangest's data folder on its host.**

These, and the rest of "Known limits" in [`README.md`](README.md), are known.
They are not vulnerabilities by themselves. A way to use one of them that goes
further than the README says is worth reporting.
