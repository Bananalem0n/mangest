# mangest PRD (draft)

Status: gathering requirements, 2026-12-06. Nothing here is approved yet.
Lines marked **(proposal)** are suggestions that the owner has not confirmed.
Everything else is either the owner's own requirement or an addition the owner
accepted.

## Intent

Let a technical person who is not a DevOps/SRE specialist (a new joiner, a
field technician, a developer) do routine server work with one click, with the
option to pass custom arguments. The motivating case: an engineer repeatedly
logs in to a server, copies a file out, uploads it to Drive and downloads it
again. That should be one click and a download.

The tool is general purpose: server management and bringing servers to a
standard (patching, monitoring agents and similar). It is not tied to any PAM
product.

## Users

- **Admin:** installs the app, connects repositories, adds servers, owns
  credentials.
- **Author:** the expert who prepares tasks for others.
- **Operator:** the person the product is for. Picks a task and runs it.

**(proposal)** Version 1 has a single admin login that plays all three. The
separate operator role arrives with roadmap step 2 (see open question 1).

Actor flow: `docs/diagrams/phase1-actors.png`. It was drawn before section 1.1
was rewritten, so its set-up phase shows only the import path.

## Non-goals

- Not a monitoring system. It can install a monitoring agent, but it does not
  collect or graph metrics.
- Not a PAM or access gateway.
- Not a CI/CD system.

## Success measures

- From installing the app to the first successful run: under 10 minutes.
- The motivating file fetch: two clicks, ending in a download.

## Roadmap

1. Ansible
2. Key and variable management
3. Terraform
4. Docker and Kubernetes
5. Others

**(proposal)** A minimal credential store has to ship with step 1, because
Ansible cannot reach a server without one. Step 2 then becomes the full
version (rotation, scoping per team).

## 1. Ansible

### 1.1 Repositories and onboarding

Everything in the Ansible domain (playbooks, roles, inventory, variables) is
kept in git by default, so that any change can be reverted.

Set-up asks two questions and leads to one of three paths:

```
Do you already have an Ansible repository?
├─ yes → A. Import it
└─ no  → Do you want it on a git service (GitHub, Bitbucket, GitLab, ...)?
         ├─ yes → B. Start new, connected to that service
         └─ no  → C. Start new, in a local git repository inside the app
```

#### A. Import an existing repository

The owner's requirement: an existing Ansible repository can be migrated into
mangest. The steps below are **(proposal)**.

1. **Connect.** Repository URL, an access key or token, and the branch to
   follow.
2. **Scan.** Read-only. Find playbooks, inventories, roles, `group_vars` and
   `host_vars`, `ansible.cfg`, requirements files and vault-encrypted files.
3. **Report.** Show what was found and what needs attention before it can run
   from the app:
   - vault-encrypted files: the vault password has to be added to the
     credential store
   - `vars_prompt`: a prompt cannot be answered in a web run, so each one
     becomes a field on the task's argument form (1.9)
   - inventory entries that point at files on someone's laptop, such as
     `ansible_ssh_private_key_file`
   - dynamic inventory plugins that need cloud credentials
   - collections and roles listed in requirements files (1.11)
   - tasks that run on the control machine (`delegate_to: localhost`,
     `local_action`), because they will now run on the mangest host
4. **Draft tasks.** Each playbook found becomes a draft saved task (1.7),
   hidden from operators until an author reviews and publishes it.
5. **First run.** The app suggests a dry run (1.10) before the first real one.

Rules for import:

- The app cannot write to a connected repository by default. It pulls and
  does not push. This holds for every remote repository and above all for an
  imported one. Only an admin can switch a repository to read-write.
- **(proposal)** Importing never changes the repository.
- **(proposal)** The repository keeps working with plain `ansible-playbook`
  outside mangest. Nothing mangest needs is required to be in it.

#### B. Start new, connected to a git service

The owner's requirement: a new set-up asks whether to integrate with a service
such as GitHub or Bitbucket.

- **(proposal)** Version 1 connects by plain git URL with a deploy key or
  access token. That works the same way for GitHub, Bitbucket, GitLab, Gitea
  and any other git server.
- **(proposal)** The user creates the empty repository on the service. The app
  writes a starter layout (`inventory/`, `group_vars/`, `playbooks/`,
  `roles/`) and pushes the first commit.
- **(proposal)** Pushing needs write access, which is off by default. Set-up
  asks the admin to turn it on for this repository. If the admin declines,
  the app only pulls, and the starter layout is not pushed.
- **(proposal)** Extras that need each service's own API come later: syncing
  the moment someone pushes, and pull requests for review.

#### C. Start new, local only

- **(proposal)** The same starter layout, in a git repository the app keeps on
  its own disk.
- **(proposal)** A git service can be attached later. The existing history is
  pushed to it, so nothing is lost by starting local.

#### Sync rules **(proposal)**

- The app pulls on a timer and again before every run, so a run always uses
  the latest files. The commit used is recorded with the run (1.11).
- The app never rewrites history and never force-pushes.
- If the remote changed while the app holds commits it has not pushed, the app
  merges. If the merge conflicts, it stops and shows the conflict.

#### Revert

- **(proposal)** The app shows the history of each file and of the whole
  repository. "Revert to this version" adds a new commit that restores the old
  content.
- Reverting files does not undo what a run already did on the servers. Going
  back means running the older version again, and whether that restores the
  servers depends on the playbook. The revert screen has to say this.

### 1.2 Execution mode: push, not pull

**(proposal)** Run `ansible-playbook` from the app's server over SSH (push).

| | Push (`ansible-playbook`) | Pull (`ansible-pull`) |
|---|---|---|
| Who starts the run | The app, when someone clicks | Each server, on a timer |
| Needed on each server | SSH access and Python | Ansible, git and a scheduled job |
| Live output in the web UI | Yes | No, results have to be reported back |
| Custom arguments per run | Yes | Awkward |
| Servers the app cannot reach | Does not work | Works |

Click-to-run with arguments and live output is the core of the product, and
only push gives that. Pull is worth adding later as a second mode for servers
the app cannot reach, such as field sites behind NAT.

### 1.3 Run playbooks from the web UI

Pick a playbook and target hosts, run it, watch the output live, and see past
runs with who ran them, when, with which arguments, and the result.

### 1.4 Upload Ansible files

Upload playbooks or roles in the web UI.

- An upload becomes a git commit, authored as the logged-in user. If a git
  service is connected, the commit is pushed to it.
- **(proposal)** Uploading and editing are switched off for a repository that
  is connected read-only.
- Open: whether an upload goes straight to the main branch or to a separate
  branch for review (open question 4).

### 1.5 Custom runs: arguments and filters

Run with custom arguments, or restrict a run to part of a playbook.

- Arguments are passed as Ansible extra vars. Extra vars override every other
  variable source in Ansible, so a per-run argument always wins.
- Ansible has no flag for filtering by role. It filters tasks by tag
  (`--tags`, `--skip-tags`) and hosts by `--limit`.
  **(proposal)** The UI lists a playbook's tags and hosts
  (`--list-tags`, `--list-hosts`) as checkboxes. Running a single role on its
  own is done by generating a small wrapper playbook for it.

### 1.6 Group vars and vars managed in the app

Define group variables and other variables in the app.

- **(proposal)** The app's variable editor reads and writes the repository's
  own `group_vars` and `host_vars` files. There is then one set of variables,
  it has history and revert like everything else, and Ansible's normal rules
  decide which value wins. This replaces the earlier idea of a separate layer
  of app variables on top of the repository's.
- **(proposal)** Secret values are the exception. They are never written to
  git. They live in the encrypted credential store, are injected when a run
  starts, and are masked in run output.
- For a read-only repository the editor is view-only.

### 1.7 Saved tasks

A saved task bundles a playbook, its target hosts, preset variables, and a
form describing which arguments the person running it may change. This is
what makes "one click, or custom arguments" possible: the click runs the
presets, the form exposes the rest.

- **(proposal)** Saved tasks are stored in the app, not in the repository, so
  they also work for a read-only repository (open question 5).

### 1.8 Results the operator can read

- Each run ends with a summary per server: ok, changed or failed.
- A failure shows a plain reason first, with the raw Ansible output one click
  away.
- Files produced by a run are offered as downloads on the run page. This is
  what closes the motivating case.
- **(proposal)** Each run gets its own folder on the app's server, and the
  playbook is told its path through a variable. Anything a playbook puts
  there, for example with Ansible's `fetch` module, appears as a download.
  Files are deleted after a retention period, and there is a size limit.

### 1.9 Typed argument form

- The author defines each argument an operator may set: text, number, choice
  from a list, yes/no, or secret, with a default, whether it is required, and
  the allowed values.
- An operator can set only those arguments. There is no free-text field for
  extra variables on a saved task.
- **(proposal)** Values are passed to Ansible as a JSON file
  (`-e @file.json`), not pasted into a command line.
- **(proposal)** Where a playbook already declares its inputs (`vars_prompt`,
  or a role's `meta/argument_specs.yml`), the app drafts the form from them.

### 1.10 Run safety

- **Dry run:** any task can be run with `--check --diff` first, to show what
  would change. Some tasks cannot be previewed (`command` and `shell` tasks
  are skipped in check mode), so the result is a guide and the screen says so.
- **Confirmation:** an author can mark a task as risky. Running it asks for
  confirmation and names the servers it will touch.
- **One run at a time per server:** a second run aimed at a busy server waits
  or is refused.
- **Cancel:** a running job can be stopped from the run page.
- **(proposal)** A time limit per task, after which the run is stopped and
  marked as timed out.

### 1.11 Run environment

- A playbook needs a particular Ansible version and set of collections. The
  app has to provide them.
- Every run records the git commit and the Ansible version it used.
- **(proposal)** Version 1 ships one Ansible version with the app and installs
  the collections and roles listed in the repository's requirements files
  when it syncs. A separate environment per repository, as AWX does with its
  execution environments, comes later.

### 1.12 Adding a server

- Adding a server runs a connection test straight away and reports, in plain
  words, whether login works, whether Python is usable, and whether sudo works.
- **(proposal)** The server's host key is shown on first connection and
  remembered. If it later changes, runs against that server are blocked until
  an admin accepts the new key.

## Later, not version 1

- Schedules
- Webhooks and an API, so a run can start without a person
- Notifications when a run fails
- Approval steps before a risky run
- A page of facts per server (OS, uptime, last patched)
- `ansible-pull` mode for servers the app cannot reach (1.2)
- Git service extras: sync on push, pull requests (1.1 B)
- A separate run environment per repository (1.11)

## Open questions

1. Users and roles in version 1: single admin login, or separate author and
   operator roles from the start? Proceeding on: single login.
2. Does the app ship with ready-made tasks (patching, monitoring agent, file
   fetch) so it is useful without an existing Ansible repository?
3. Is a standards view (which servers match a declared standard, with a fix
   button) the eventual destination, or is the product a task runner only?
4. Upload target: main branch, or a separate branch for review (1.4)?
5. Do saved tasks need history and revert too? If so they should move into
   git (1.7).

Settled: a connected repository is read-only until an admin changes it
(1.1 A).

## Not decided yet

Language and framework, and how the app is installed.
