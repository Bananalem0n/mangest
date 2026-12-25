# Contributing

mangest is an alpha maintained by one person. Reviews may be slow, and not
every change will be accepted. Please read this before you spend time on one.

## Report a bug or propose a change

- **A bug:** open an issue with the bug report form. Say what you did, what
  you expected and what happened.
- **A small fix:** send a pull request directly.
- **Anything larger:** open an issue first and wait for an answer, so that you
  do not build something that will not be merged.
- **A security problem:** do not open a public issue. Follow
  [`SECURITY.md`](SECURITY.md).

Remove passwords, tokens, real host names and addresses from anything you post.

## Build and check

You need Linux or macOS, Go 1.27, [Bun](https://bun.sh/) 1.4 or later, Ansible,
`python3` and `git`.

```sh
git clone https://github.com/Bananalem0n/mangest.git
cd mangest
scripts/build.sh
scripts/check-alpha.sh --fast
```

The check must end with `ALPHA FAST CHECK PASSED`. CI runs the same check and
the build on every pull request. The first run takes a while; later runs reuse
Go's test cache.

In a fork, the check also needs the tags. If it says a tag is missing:

```sh
git fetch https://github.com/Bananalem0n/mangest.git --tags
```

[`AGENTS.md`](AGENTS.md) has the rules for working on the code, for people and
coding agents alike.

## Make the change

- Work on a branch cut from `main`, named `feat/<name>`, `fix/<name>`,
  `docs/<name>` or `chore/<name>`.
- Where behaviour changes, write the test first and see it fail.
- If you change an API call, update its contract in `docs/`. If you add a
  migration, add the same text as a numbered section to
  `docs/data-model/data-model.sql`, add its number to the lists in
  `docs/data-model/check.py` and in `TestMigrationsMatchTheSchema`
  (`internal/store/slice3_test.go`), and run
  `python3 docs/data-model/check.py`.
- Do not change the frozen files listed in [`AGENTS.md`](AGENTS.md). The check
  fails if you do.
- If you add or update a dependency, say why in the pull request and update
  [`THIRD_PARTY_NOTICES.md`](THIRD_PARTY_NOTICES.md).
- Keep each pull request to one subject.

Commit messages name the kind of change and the area:

```
feat(schedules): pause a schedule when its owner loses access
fix(webhooks): refuse a multicast address
docs(api): correct the reply of the runs list
chore(ci): update the pinned actions
```

## Licence

mangest is licensed under the AGPL-3.0; see [`LICENSE.md`](LICENSE.md). By
sending a contribution you agree that it is provided under that same licence,
and you confirm that you have the right to provide it.

Everyone taking part is expected to follow the
[code of conduct](CODE_OF_CONDUCT.md).
