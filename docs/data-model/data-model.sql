-- Schema changes for slice 2 (people and groups, projects, environments,
-- inventory files, tasks, an audit trail). mangest does not load this file:
-- each numbered section is the migration file of that number in
-- internal/store/migrations. check.py, beside it, checks the sections.
--
-- The sections run in order on top of migrations 0001 to 0004, with foreign
-- keys on, each inside its own transaction, as mangest applies a migration.
--
-- Three slice-1 tables are rebuilt (repositories, servers, run_servers)
-- because SQLite cannot change a UNIQUE or CHECK rule in place. Each rebuild
-- carries the id counter over, so an id that was ever given out is still
-- never given out again.
--
-- Times are UTC text like 2026-12-06T02:15:04Z, as in slice 1.

---------------------------------------------------------------------------
-- 0005 Runs say what a dry run really did, and whether changed lines are shown
---------------------------------------------------------------------------

-- ran_for_real_json lists the tasks of a dry run that switched dry-run mode
-- off and so ran for real. show_diff = 1 means Ansible was asked to print
-- the lines it changes in files, which can show a secret, so it is off
-- unless the starter asks.
ALTER TABLE runs ADD COLUMN ran_for_real_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE runs ADD COLUMN show_diff INTEGER NOT NULL DEFAULT 0 CHECK (show_diff IN (0, 1));

---------------------------------------------------------------------------
-- 0006 People, groups and sign-in
---------------------------------------------------------------------------

-- password_hash is an argon2id hash, never the password. '' means this
-- person cannot sign in with a password yet. is_owner marks the people who
-- may create projects and accounts.
CREATE TABLE users (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	email         TEXT    NOT NULL UNIQUE,
	display_name  TEXT    NOT NULL,
	password_hash TEXT    NOT NULL DEFAULT '',
	is_owner      INTEGER NOT NULL DEFAULT 0 CHECK (is_owner IN (0, 1)),
	created_at    TEXT    NOT NULL,
	disabled_at   TEXT
);

-- token_hash is the SHA-256 of the session cookie. The cookie itself is
-- never stored, so a copy of the database cannot be used to sign in.
CREATE TABLE sessions (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id      INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
	token_hash   TEXT    NOT NULL UNIQUE,
	created_at   TEXT    NOT NULL,
	last_seen_at TEXT    NOT NULL,
	expires_at   TEXT    NOT NULL
);
CREATE INDEX sessions_by_user ON sessions (user_id);

-- A group is a named set of people (field technicians, the database team).
-- A project or a task is handed to a group once, not to each person.
-- An owner keeps the shared groups, which any project may use. A project
-- can also have groups of its own (project_id, added in 0007), kept by that
-- project's admins when the owner has allowed it.
CREATE TABLE user_groups (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	slug        TEXT    NOT NULL UNIQUE,
	name        TEXT    NOT NULL,
	description TEXT    NOT NULL DEFAULT '',
	created_by  INTEGER NOT NULL REFERENCES users (id),
	created_at  TEXT    NOT NULL
);

CREATE TABLE user_group_members (
	group_id INTEGER NOT NULL REFERENCES user_groups (id) ON DELETE CASCADE,
	user_id  INTEGER NOT NULL REFERENCES users (id),
	added_by INTEGER NOT NULL REFERENCES users (id),
	added_at TEXT    NOT NULL,
	PRIMARY KEY (group_id, user_id)
) WITHOUT ROWID;
CREATE INDEX user_group_members_by_user ON user_group_members (user_id);

-- Slice 1 recorded every run as started by "admin". That name becomes the
-- first account, so old runs still point at a person.
INSERT INTO users (id, email, display_name, is_owner, created_at)
VALUES (1, 'admin@localhost', 'admin', 1, strftime('%Y-%m-%dT%H:%M:%SZ', 'now'));

---------------------------------------------------------------------------
-- 0007 Projects, who is in them, environments
---------------------------------------------------------------------------

-- A project is the wall between teams: servers, repositories, tasks and
-- runs each belong to exactly one. Projects are archived, never deleted, so
-- history always has a project to belong to.
CREATE TABLE projects (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	slug        TEXT    NOT NULL UNIQUE,
	name        TEXT    NOT NULL,
	description TEXT    NOT NULL DEFAULT '',
	created_by  INTEGER NOT NULL REFERENCES users (id),
	created_at  TEXT    NOT NULL,
	archived_at TEXT
);

-- admins_manage_groups = 1 is the owner's delegation: this project's admins
-- may make groups for the project and decide who is in them. Such a group
-- carries the project's id, and only that project can use it, so an admin
-- never changes access somewhere they cannot see. NULL is a shared group.
ALTER TABLE projects ADD COLUMN admins_manage_groups INTEGER NOT NULL DEFAULT 0 CHECK (admins_manage_groups IN (0, 1));
ALTER TABLE user_groups ADD COLUMN project_id INTEGER REFERENCES projects (id);
CREATE INDEX user_groups_by_project ON user_groups (project_id);

CREATE TABLE project_members (
	project_id INTEGER NOT NULL REFERENCES projects (id),
	user_id    INTEGER NOT NULL REFERENCES users (id),
	role       TEXT    NOT NULL CHECK (role IN ('admin', 'operator', 'viewer')),
	added_by   INTEGER NOT NULL REFERENCES users (id),
	added_at   TEXT    NOT NULL,
	PRIMARY KEY (project_id, user_id)
) WITHOUT ROWID;
CREATE INDEX project_members_by_user ON project_members (user_id);

-- A group's role in a project. A person's role in a project is the highest
-- of their own row in project_members and the rows of the groups they are
-- in. Deleting a group takes its roles with it.
CREATE TABLE project_groups (
	project_id INTEGER NOT NULL REFERENCES projects (id),
	group_id   INTEGER NOT NULL REFERENCES user_groups (id) ON DELETE CASCADE,
	role       TEXT    NOT NULL CHECK (role IN ('admin', 'operator', 'viewer')),
	added_by   INTEGER NOT NULL REFERENCES users (id),
	added_at   TEXT    NOT NULL,
	PRIMARY KEY (project_id, group_id)
) WITHOUT ROWID;
CREATE INDEX project_groups_by_group ON project_groups (group_id);

-- An environment is a name the project's admins choose freely ("Production",
-- "Client A, live", "lab") and one switch. protected = 1 means a run that
-- changes servers here must be confirmed with the extra tick. Names differ
-- by more than upper and lower case. UNIQUE (project_id, id) exists so other tables can
-- point at "this environment of this project" and the database refuses a
-- row that mixes two projects.
CREATE TABLE environments (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id INTEGER NOT NULL REFERENCES projects (id),
	name       TEXT    NOT NULL COLLATE NOCASE,
	protected  INTEGER NOT NULL DEFAULT 0 CHECK (protected IN (0, 1)),
	position   INTEGER NOT NULL DEFAULT 0,
	UNIQUE (project_id, name),
	UNIQUE (project_id, id)
);

-- Everything slice 1 holds moves into one project, in one environment
-- called 'default'. It is not protected: mangest cannot know which of those
-- servers are production, and slice-1 clients send no confirmation. A new
-- project starts the same way, with one environment called 'default'.
INSERT INTO projects (id, slug, name, created_by, created_at)
VALUES (1, 'default', 'Default project', 1, strftime('%Y-%m-%dT%H:%M:%SZ', 'now'));
INSERT INTO project_members (project_id, user_id, role, added_by, added_at)
VALUES (1, 1, 'admin', 1, strftime('%Y-%m-%dT%H:%M:%SZ', 'now'));
INSERT INTO environments (id, project_id, name, protected, position)
VALUES (1, 1, 'default', 0, 0);

---------------------------------------------------------------------------
-- 0008 Who changed what
---------------------------------------------------------------------------

-- One row per change to the set-up: a task edited, a server added, a
-- repository made writable, a role changed, a group handed a task, a file
-- saved as a commit.
-- Runs are not repeated here; the runs table is their record.
-- actor_user_id is NULL when mangest acted on its own (reading an inventory
-- file after a sync). changes_json holds {"field": [before, after]} and
-- never a password, key or token. No foreign keys: the trail outlives what
-- it describes.
CREATE TABLE audit_events (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	at            TEXT    NOT NULL,
	project_id    INTEGER,
	actor_user_id INTEGER,
	actor_name    TEXT    NOT NULL,
	action        TEXT    NOT NULL,
	subject_type  TEXT    NOT NULL
		CHECK (subject_type IN ('user', 'group', 'project', 'member', 'environment', 'repository', 'file', 'inventory_source', 'server', 'task')),
	subject_id    INTEGER NOT NULL,
	subject_name  TEXT    NOT NULL,
	changes_json  TEXT    NOT NULL DEFAULT '{}'
);
CREATE INDEX audit_events_by_project ON audit_events (project_id, id);
CREATE INDEX audit_events_by_subject ON audit_events (subject_type, subject_id, id);

---------------------------------------------------------------------------
-- 0009 Repositories belong to a project and remember a failed sync
---------------------------------------------------------------------------

-- writable = 0 is the rule for every repository until a project admin
-- changes it; writable_set_by and writable_set_at record who and when.
-- sync_error is the plain sentence, sync_detail is what git printed.
-- commit_hash and synced_at stay at the last good copy when a sync fails.
CREATE TABLE repositories_new (
	id              INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id      INTEGER NOT NULL REFERENCES projects (id),
	name            TEXT    NOT NULL,
	url             TEXT    NOT NULL,
	branch          TEXT    NOT NULL,
	commit_hash     TEXT    NOT NULL,
	synced_at       TEXT    NOT NULL,
	sync_status     TEXT    NOT NULL DEFAULT 'synced' CHECK (sync_status IN ('synced', 'sync_failed')),
	sync_error      TEXT    NOT NULL DEFAULT '',
	sync_detail     TEXT    NOT NULL DEFAULT '',
	sync_failed_at  TEXT,
	writable        INTEGER NOT NULL DEFAULT 0 CHECK (writable IN (0, 1)),
	writable_set_by INTEGER REFERENCES users (id),
	writable_set_at TEXT,
	created_by      INTEGER NOT NULL REFERENCES users (id),
	created_at      TEXT    NOT NULL,
	UNIQUE (project_id, name),
	UNIQUE (project_id, id)
);
INSERT INTO repositories_new (id, project_id, name, url, branch, commit_hash, synced_at, created_by, created_at)
SELECT id, 1, name, url, branch, commit_hash, synced_at, 1, created_at FROM repositories;
INSERT INTO sqlite_sequence (name, seq) SELECT 'repositories_new', 0
WHERE NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name = 'repositories_new');
UPDATE sqlite_sequence SET seq = max(seq, coalesce((SELECT seq FROM sqlite_sequence WHERE name = 'repositories'), 0))
WHERE name = 'repositories_new';
DROP TABLE repositories;
ALTER TABLE repositories_new RENAME TO repositories;

---------------------------------------------------------------------------
-- 0010 Inventory files, and servers that follow them
---------------------------------------------------------------------------

-- One row per inventory (hosts) file that a project follows. After every
-- sync of the repository mangest reads the file again and adds, updates or
-- retires the servers it lists. ssh_user and ssh_key_path are '' to log in
-- the way the repository says, or a value that replaces it for every server
-- from this file. status is how the last read went; error says why in plain
-- words. skipped_json lists hosts in the file that mangest did not take, as
-- [{"name": ..., "reason": ...}].
CREATE TABLE inventory_sources (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id     INTEGER NOT NULL,
	repository_id  INTEGER NOT NULL,
	path           TEXT    NOT NULL,
	environment_id INTEGER NOT NULL,
	ssh_user       TEXT    NOT NULL DEFAULT '',
	ssh_key_path   TEXT    NOT NULL DEFAULT '',
	uses_sudo      INTEGER NOT NULL DEFAULT 0 CHECK (uses_sudo IN (0, 1)),
	status         TEXT    NOT NULL DEFAULT 'not_read' CHECK (status IN ('not_read', 'read', 'unreadable')),
	error          TEXT    NOT NULL DEFAULT '',
	skipped_json   TEXT    NOT NULL DEFAULT '[]',
	read_commit    TEXT    NOT NULL DEFAULT '',
	read_at        TEXT,
	created_by     INTEGER NOT NULL REFERENCES users (id),
	created_at     TEXT    NOT NULL,
	UNIQUE (repository_id, path),
	UNIQUE (project_id, id),
	FOREIGN KEY (project_id, repository_id) REFERENCES repositories (project_id, id),
	FOREIGN KEY (project_id, environment_id) REFERENCES environments (project_id, id)
);

-- origin says who owns the server's name, address, port, user and groups:
-- 'inventory' means the file does, and they cannot be edited in mangest;
-- 'manual' means a person typed them in. in_inventory = 0 means the file no
-- longer lists the server: it stays for history but cannot be picked.
-- status is the result of the latest connection test, as one clear word.
-- 'failed' is every other failure (a changed host key, no usable Python);
-- test_json keeps the full checks, which say which one and why.
CREATE TABLE servers_new (
	id                  INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id          INTEGER NOT NULL REFERENCES projects (id),
	environment_id      INTEGER NOT NULL,
	name                TEXT    NOT NULL,
	origin              TEXT    NOT NULL DEFAULT 'manual' CHECK (origin IN ('manual', 'inventory')),
	inventory_source_id INTEGER,
	in_inventory        INTEGER NOT NULL DEFAULT 1 CHECK (in_inventory IN (0, 1)),
	left_inventory_at   TEXT,
	connection          TEXT    NOT NULL CHECK (connection IN ('ssh', 'local')),
	address             TEXT    NOT NULL DEFAULT '',
	ssh_user            TEXT    NOT NULL DEFAULT '',
	ssh_port            INTEGER NOT NULL DEFAULT 0,
	ssh_key_path        TEXT    NOT NULL DEFAULT '',
	uses_sudo           INTEGER NOT NULL DEFAULT 0 CHECK (uses_sudo IN (0, 1)),
	status              TEXT    NOT NULL DEFAULT 'not_tested'
		CHECK (status IN ('not_tested', 'ready', 'unreachable', 'login_failed', 'sudo_failed', 'failed')),
	tested_at           TEXT,
	test_json           TEXT    NOT NULL,
	created_at          TEXT    NOT NULL,
	UNIQUE (project_id, name),
	CHECK ((origin = 'inventory') = (inventory_source_id IS NOT NULL)),
	FOREIGN KEY (project_id, environment_id) REFERENCES environments (project_id, id),
	FOREIGN KEY (project_id, inventory_source_id) REFERENCES inventory_sources (project_id, id)
);
-- A slice-1 test only says which check failed. A failed login is recorded
-- as 'unreachable' here; the next test tells a refused login from a server
-- that did not answer.
INSERT INTO servers_new (id, project_id, environment_id, name, connection, address, ssh_user, ssh_port, ssh_key_path, uses_sudo, status, tested_at, test_json, created_at)
SELECT s.id, 1, 1, s.name, s.connection, s.address, s.ssh_user, s.ssh_port, s.ssh_key_path, s.uses_sudo,
	CASE
		WHEN json_extract(s.test_json, '$.status') = 'passed' THEN 'ready'
		WHEN EXISTS (SELECT 1 FROM json_each(s.test_json, '$.checks') c WHERE json_extract(c.value, '$.name') = 'login' AND json_extract(c.value, '$.status') = 'failed') THEN 'unreachable'
		WHEN EXISTS (SELECT 1 FROM json_each(s.test_json, '$.checks') c WHERE json_extract(c.value, '$.name') = 'python' AND json_extract(c.value, '$.status') = 'failed') THEN 'failed'
		WHEN EXISTS (SELECT 1 FROM json_each(s.test_json, '$.checks') c WHERE json_extract(c.value, '$.name') = 'sudo' AND json_extract(c.value, '$.status') = 'failed') THEN 'sudo_failed'
		ELSE 'not_tested'
	END,
	json_extract(s.test_json, '$.tested_at'), s.test_json, s.created_at
FROM servers s;

-- Groups move out of groups_json so "servers in the web group" is a query.
CREATE TABLE server_groups (
	server_id INTEGER NOT NULL REFERENCES servers_new (id) ON DELETE CASCADE,
	name      TEXT    NOT NULL,
	PRIMARY KEY (server_id, name)
) WITHOUT ROWID;
CREATE INDEX server_groups_by_name ON server_groups (name, server_id);
INSERT INTO server_groups (server_id, name)
SELECT s.id, g.value FROM servers s, json_each(s.groups_json) g;

INSERT INTO sqlite_sequence (name, seq) SELECT 'servers_new', 0
WHERE NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name = 'servers_new');
UPDATE sqlite_sequence SET seq = max(seq, coalesce((SELECT seq FROM sqlite_sequence WHERE name = 'servers'), 0))
WHERE name = 'servers_new';
DROP TABLE servers;
ALTER TABLE servers_new RENAME TO servers;
CREATE INDEX servers_by_status ON servers (project_id, status);
CREATE INDEX servers_by_source ON servers (inventory_source_id);

---------------------------------------------------------------------------
-- 0011 Runs know their project and starter; a server can be 'stopped'
---------------------------------------------------------------------------

-- As in slice 1, runs carry no foreign keys: a run outlives the server,
-- repository and task it used. started_by is the name at the time.
-- inventory_path is the followed file the run used, '' for servers added by
-- hand. confirmed_protected = 1 records that the starter ticked the box for a
-- protected environment.
ALTER TABLE runs ADD COLUMN project_id INTEGER NOT NULL DEFAULT 1;
ALTER TABLE runs ADD COLUMN started_by_user_id INTEGER;
ALTER TABLE runs ADD COLUMN inventory_path TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN confirmed_protected INTEGER NOT NULL DEFAULT 0 CHECK (confirmed_protected IN (0, 1));
UPDATE runs SET started_by_user_id = 1 WHERE started_by = 'admin';
CREATE INDEX runs_by_project ON runs (project_id, id);
CREATE INDEX runs_by_starter ON runs (started_by_user_id, id);
CREATE INDEX runs_by_status ON runs (project_id, status, id);

-- environment and address are what the confirm step showed for this server,
-- kept so history can still say where a run went after the server changed.
-- 'stopped' is a server whose run was cancelled or timed out part-way.
CREATE TABLE run_servers_new (
	run_id      INTEGER NOT NULL REFERENCES runs (id),
	position    INTEGER NOT NULL,
	server_id   INTEGER NOT NULL,
	server_name TEXT    NOT NULL,
	environment TEXT    NOT NULL DEFAULT '',
	address     TEXT    NOT NULL DEFAULT '',
	status      TEXT
		CHECK (status IN ('ok', 'changed', 'unreachable', 'failed', 'not_targeted', 'stopped')),
	ok          INTEGER NOT NULL DEFAULT 0,
	changed     INTEGER NOT NULL DEFAULT 0,
	unreachable INTEGER NOT NULL DEFAULT 0,
	failed      INTEGER NOT NULL DEFAULT 0,
	skipped     INTEGER NOT NULL DEFAULT 0,
	rescued     INTEGER NOT NULL DEFAULT 0,
	ignored     INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (run_id, position),
	UNIQUE (run_id, server_id)
);
INSERT INTO run_servers_new (run_id, position, server_id, server_name, status, ok, changed, unreachable, failed, skipped, rescued, ignored)
SELECT run_id, position, server_id, server_name, status, ok, changed, unreachable, failed, skipped, rescued, ignored FROM run_servers;
DROP TABLE run_servers;
ALTER TABLE run_servers_new RENAME TO run_servers;
CREATE INDEX run_servers_by_server ON run_servers (server_id, run_id);

---------------------------------------------------------------------------
-- 0012 Tasks: a playbook with a name, a description, a form, and who may run it
---------------------------------------------------------------------------

-- summary is the one line in the task list; guidance is "when to use it".
-- changes_servers = 0 marks a task that only reads. playbook_status is set
-- after every sync: 'missing' when the file is gone, 'unreadable' when it
-- no longer parses. A task is archived, not deleted, so past runs keep it.
-- run_access says who may run it besides project admins: 'operators' means
-- every operator of the project and the groups in task_groups; 'groups'
-- means the groups in task_groups only.
CREATE TABLE tasks (
	id              INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id      INTEGER NOT NULL,
	repository_id   INTEGER NOT NULL,
	playbook        TEXT    NOT NULL,
	slug            TEXT    NOT NULL,
	name            TEXT    NOT NULL,
	summary         TEXT    NOT NULL DEFAULT '',
	guidance        TEXT    NOT NULL DEFAULT '',
	changes_servers INTEGER NOT NULL DEFAULT 1 CHECK (changes_servers IN (0, 1)),
	timeout_seconds INTEGER NOT NULL DEFAULT 1800,
	playbook_status TEXT    NOT NULL DEFAULT 'present' CHECK (playbook_status IN ('present', 'missing', 'unreadable')),
	run_access      TEXT    NOT NULL DEFAULT 'operators' CHECK (run_access IN ('operators', 'groups')),
	created_by      INTEGER REFERENCES users (id),  -- NULL: read from a file by mangest
	created_at      TEXT    NOT NULL,
	updated_by      INTEGER REFERENCES users (id),  -- NULL: read from a file by mangest
	updated_at      TEXT    NOT NULL,
	archived_at     TEXT,
	UNIQUE (project_id, slug),
	UNIQUE (project_id, id),
	FOREIGN KEY (project_id, repository_id) REFERENCES repositories (project_id, id)
);
CREATE INDEX tasks_by_repository ON tasks (repository_id, playbook);

-- A task handed to a group: its members may run it, whatever their role in
-- the project. The group must already be in the task's project, and taking
-- the group out of the project takes its tasks away with it.
CREATE TABLE task_groups (
	project_id INTEGER NOT NULL,
	task_id    INTEGER NOT NULL,
	group_id   INTEGER NOT NULL,
	added_by   INTEGER NOT NULL REFERENCES users (id),
	added_at   TEXT    NOT NULL,
	PRIMARY KEY (task_id, group_id),
	FOREIGN KEY (project_id, task_id) REFERENCES tasks (project_id, id) ON DELETE CASCADE,
	FOREIGN KEY (project_id, group_id) REFERENCES project_groups (project_id, group_id) ON DELETE CASCADE
) WITHOUT ROWID;
CREATE INDEX task_groups_by_group ON task_groups (group_id);

-- One row per form field. variable is the name the playbook receives.
-- default_json and choices_json are JSON so a number stays a number.
-- No field type holds a secret: arguments are saved in history as sent.
CREATE TABLE task_fields (
	task_id      INTEGER NOT NULL REFERENCES tasks (id) ON DELETE CASCADE,
	position     INTEGER NOT NULL,
	variable     TEXT    NOT NULL,
	label        TEXT    NOT NULL,
	kind         TEXT    NOT NULL CHECK (kind IN ('text', 'number', 'yes_no', 'choice')),
	default_json TEXT    NOT NULL DEFAULT 'null',
	choices_json TEXT    NOT NULL DEFAULT '[]',
	help         TEXT    NOT NULL DEFAULT '',
	required     INTEGER NOT NULL DEFAULT 0 CHECK (required IN (0, 1)),
	PRIMARY KEY (task_id, position),
	UNIQUE (task_id, variable),
	CHECK (variable NOT LIKE 'ansible\_%' ESCAPE '\' AND variable NOT LIKE 'mangest\_%' ESCAPE '\')
) WITHOUT ROWID;

-- task_id is NULL for a run started straight from a playbook. task_name is
-- the task's name when the run started.
ALTER TABLE runs ADD COLUMN task_id INTEGER;
ALTER TABLE runs ADD COLUMN task_name TEXT NOT NULL DEFAULT '';
CREATE INDEX runs_by_task ON runs (task_id, id);

---------------------------------------------------------------------------
-- 0013 Task versions, task files, a run's task version and second commit
---------------------------------------------------------------------------

-- One row per saved definition. definition_json holds playbook, name,
-- summary, guidance, changes_servers, timeout_seconds and fields, so a
-- version is complete on its own. source_commit is set for a file task.
CREATE TABLE task_versions (
	task_id         INTEGER NOT NULL REFERENCES tasks (id) ON DELETE CASCADE,
	version         INTEGER NOT NULL CHECK (version >= 1),
	definition_json TEXT    NOT NULL,
	note            TEXT    NOT NULL DEFAULT '',
	source_commit   TEXT    NOT NULL DEFAULT '',
	saved_by        INTEGER REFERENCES users (id),  -- NULL for a read of a file
	saved_at        TEXT    NOT NULL,
	PRIMARY KEY (task_id, version)
) WITHOUT ROWID;

ALTER TABLE tasks ADD COLUMN origin TEXT NOT NULL DEFAULT 'app'
	CHECK (origin IN ('app', 'file'));
ALTER TABLE tasks ADD COLUMN version INTEGER NOT NULL DEFAULT 1;
ALTER TABLE tasks ADD COLUMN source_path TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN source_error TEXT NOT NULL DEFAULT '';

ALTER TABLE repositories ADD COLUMN task_files INTEGER NOT NULL DEFAULT 0
	CHECK (task_files IN (0, 1));

ALTER TABLE runs ADD COLUMN task_version INTEGER;
ALTER TABLE runs ADD COLUMN inventory_repository_id INTEGER;
ALTER TABLE runs ADD COLUMN inventory_commit TEXT NOT NULL DEFAULT '';

---------------------------------------------------------------------------
-- 0014 Tags, and what people write about a playbook
---------------------------------------------------------------------------

-- A tag is a key and a value on one thing of a project, written in
-- mangest and never in a repository. ref_id is the server's, repository's
-- or task's id; for a playbook it is its repository's id and playbook is
-- its path, '' for every other kind. A key is one value per thing. Keys
-- starting with mangest are kept for mangest, as AWS keeps aws:.
CREATE TABLE tags (
	project_id INTEGER NOT NULL REFERENCES projects (id),
	kind       TEXT    NOT NULL CHECK (kind IN ('server', 'repository', 'task', 'playbook')),
	ref_id     INTEGER NOT NULL,
	playbook   TEXT    NOT NULL DEFAULT '',
	key        TEXT    NOT NULL CHECK (length(key) BETWEEN 1 AND 64 AND key NOT LIKE 'mangest%'),
	value      TEXT    NOT NULL DEFAULT '' CHECK (length(value) <= 128),
	PRIMARY KEY (project_id, kind, ref_id, playbook, key),
	CHECK ((kind = 'playbook') = (playbook <> ''))
) WITHOUT ROWID;
CREATE INDEX tags_by_key ON tags (project_id, kind, key, value);

-- A thing that is deleted takes its tags with it. Tasks are archived, not
-- deleted, and keep theirs.
CREATE TRIGGER servers_drop_tags AFTER DELETE ON servers BEGIN
	DELETE FROM tags WHERE kind = 'server' AND ref_id = OLD.id;
END;
CREATE TRIGGER repositories_drop_tags AFTER DELETE ON repositories BEGIN
	DELETE FROM tags WHERE kind IN ('repository', 'playbook') AND ref_id = OLD.id;
END;
CREATE TRIGGER tasks_drop_tags AFTER DELETE ON tasks BEGIN
	DELETE FROM tags WHERE kind = 'task' AND ref_id = OLD.id;
END;

-- What people wrote about a playbook: when to use it, what to watch out
-- for. The playbook file is never changed. A note outlives its playbook
-- leaving the repository, so it is there if the file comes back.
CREATE TABLE playbook_notes (
	repository_id INTEGER NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
	playbook      TEXT    NOT NULL CHECK (playbook <> ''),
	description   TEXT    NOT NULL CHECK (length(description) <= 2000),
	updated_by    INTEGER REFERENCES users (id),
	updated_at    TEXT    NOT NULL,
	PRIMARY KEY (repository_id, playbook)
) WITHOUT ROWID;

---------------------------------------------------------------------------
-- 0015 A task for each playbook, made on its own
---------------------------------------------------------------------------

-- When auto_tasks is on, mangest makes a plain task for each playbook of
-- the repository that has no task yet, archived ones included, when the
-- repository is connected or synced. On by default.
ALTER TABLE repositories ADD COLUMN auto_tasks INTEGER NOT NULL DEFAULT 1
	CHECK (auto_tasks IN (0, 1));

---------------------------------------------------------------------------
-- 0016 Project credentials, audit subject 'credential', and attachments
---------------------------------------------------------------------------

-- Project-scoped encrypted credentials. Secrets are sealed with AES-256-GCM
-- using the process master key and never stored in plaintext.
CREATE TABLE credentials (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id  INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
	name        TEXT    NOT NULL,
	kind        TEXT    NOT NULL CHECK (kind IN ('ssh_key', 'become_password', 'vault_password', 'git_ssh_key', 'git_token', 'secret')),
	ciphertext  BLOB    NOT NULL,
	nonce       BLOB    NOT NULL,
	fingerprint TEXT    NOT NULL DEFAULT '',
	created_by  INTEGER REFERENCES users (id),
	created_at  TEXT    NOT NULL,
	updated_at  TEXT    NOT NULL,
	UNIQUE (project_id, name)
);
CREATE INDEX credentials_by_project ON credentials (project_id, name, id);

-- Extend audit_events subject_type to include 'credential'.
CREATE TABLE audit_events_new (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	at            TEXT    NOT NULL,
	project_id    INTEGER,
	actor_user_id INTEGER,
	actor_name    TEXT    NOT NULL,
	action        TEXT    NOT NULL,
	subject_type  TEXT    NOT NULL
		CHECK (subject_type IN ('user', 'group', 'project', 'member', 'environment', 'repository', 'file', 'inventory_source', 'server', 'task', 'credential')),
	subject_id    INTEGER NOT NULL,
	subject_name  TEXT    NOT NULL,
	changes_json  TEXT    NOT NULL DEFAULT '{}'
);
INSERT INTO audit_events_new (id, at, project_id, actor_user_id, actor_name, action, subject_type, subject_id, subject_name, changes_json)
SELECT id, at, project_id, actor_user_id, actor_name, action, subject_type, subject_id, subject_name, changes_json
FROM audit_events;
INSERT INTO sqlite_sequence (name, seq) SELECT 'audit_events_new', 0
WHERE NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name = 'audit_events_new');
UPDATE sqlite_sequence SET seq = max(seq, coalesce((SELECT seq FROM sqlite_sequence WHERE name = 'audit_events'), 0))
WHERE name = 'audit_events_new';
DROP TABLE audit_events;
ALTER TABLE audit_events_new RENAME TO audit_events;
CREATE INDEX audit_events_by_project ON audit_events (project_id, id);
CREATE INDEX audit_events_by_subject ON audit_events (subject_type, subject_id, id);

-- Credential references and host key trust state on servers, inventory sources, and repositories.
ALTER TABLE servers ADD COLUMN ssh_credential_id INTEGER REFERENCES credentials (id);
ALTER TABLE servers ADD COLUMN become_credential_id INTEGER REFERENCES credentials (id);
ALTER TABLE servers ADD COLUMN host_key_trusted INTEGER NOT NULL DEFAULT 0 CHECK (host_key_trusted IN (0, 1));
ALTER TABLE servers ADD COLUMN host_key_fingerprint TEXT NOT NULL DEFAULT '';

ALTER TABLE inventory_sources ADD COLUMN ssh_credential_id INTEGER REFERENCES credentials (id);
ALTER TABLE inventory_sources ADD COLUMN become_credential_id INTEGER REFERENCES credentials (id);

ALTER TABLE repositories ADD COLUMN auth_credential_id INTEGER REFERENCES credentials (id);

---------------------------------------------------------------------------
-- 0017 Protected environment access per member and group
---------------------------------------------------------------------------

-- Per-member and per-group permission to run against protected environments.
ALTER TABLE project_members ADD COLUMN may_run_protected INTEGER NOT NULL DEFAULT 1 CHECK (may_run_protected IN (0, 1));
ALTER TABLE project_groups ADD COLUMN may_run_protected INTEGER NOT NULL DEFAULT 1 CHECK (may_run_protected IN (0, 1));

---------------------------------------------------------------------------
-- 0018 Task credential fields
---------------------------------------------------------------------------

-- Add 'credential' field kind plus default credential reference to task_fields.
CREATE TABLE task_fields_new (
	task_id         INTEGER NOT NULL REFERENCES tasks (id) ON DELETE CASCADE,
	position        INTEGER NOT NULL,
	variable        TEXT    NOT NULL,
	label           TEXT    NOT NULL,
	kind            TEXT    NOT NULL CHECK (kind IN ('text', 'number', 'yes_no', 'choice', 'credential')),
	default_json    TEXT    NOT NULL DEFAULT 'null',
	choices_json    TEXT    NOT NULL DEFAULT '[]',
	help            TEXT    NOT NULL DEFAULT '',
	required        INTEGER NOT NULL DEFAULT 0 CHECK (required IN (0, 1)),
	credential_kind TEXT    NOT NULL DEFAULT ''
		CHECK (credential_kind IN ('', 'ssh_key', 'become_password', 'vault_password', 'git_ssh_key', 'git_token', 'secret')),
	credential_id   INTEGER REFERENCES credentials (id),
	PRIMARY KEY (task_id, position),
	UNIQUE (task_id, variable),
	CHECK (variable NOT LIKE 'ansible\_%' ESCAPE '\' AND variable NOT LIKE 'mangest\_%' ESCAPE '\'),
	CHECK ((kind = 'credential' AND credential_kind <> '') OR (kind <> 'credential' AND credential_kind = '' AND credential_id IS NULL))
) WITHOUT ROWID;

INSERT INTO task_fields_new (task_id, position, variable, label, kind, default_json, choices_json, help, required)
SELECT task_id, position, variable, label, kind, default_json, choices_json, help, required
FROM task_fields;
DROP TABLE task_fields;
ALTER TABLE task_fields_new RENAME TO task_fields;

---------------------------------------------------------------------------
-- 0019 Task pinned server groups
---------------------------------------------------------------------------

-- Pinned environment server groups per task, stored outside task versions so
-- file tasks shared across projects stay portable.
CREATE TABLE task_pins (
	task_id        INTEGER NOT NULL REFERENCES tasks (id) ON DELETE CASCADE,
	position       INTEGER NOT NULL,
	environment_id INTEGER NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
	group_name     TEXT    NOT NULL CHECK (group_name <> ''),
	PRIMARY KEY (task_id, position),
	UNIQUE (task_id, environment_id, group_name)
) WITHOUT ROWID;

---------------------------------------------------------------------------
-- 0020 Task recurring schedules
---------------------------------------------------------------------------

-- Recurring cron schedules for tasks. Only project admins may create or
-- update schedules; each firing re-validates task status, server membership,
-- and protected-environment permissions before starting a run.
CREATE TABLE task_schedules (
	id              INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id      INTEGER NOT NULL,
	task_id         INTEGER NOT NULL,
	name            TEXT    NOT NULL CHECK (name <> ''),
	cron_expr       TEXT    NOT NULL CHECK (cron_expr <> ''),
	server_ids_json TEXT    NOT NULL DEFAULT '[]',
	values_json     TEXT    NOT NULL DEFAULT '{}',
	dry_run         INTEGER NOT NULL DEFAULT 0 CHECK (dry_run IN (0, 1)),
	show_diff       INTEGER NOT NULL DEFAULT 0 CHECK (show_diff IN (0, 1)),
	use_last_commit INTEGER NOT NULL DEFAULT 0 CHECK (use_last_commit IN (0, 1)),
	enabled         INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
	next_run_at     TEXT,
	last_run_at     TEXT,
	last_run_id     INTEGER REFERENCES runs (id) ON DELETE SET NULL,
	last_error      TEXT    NOT NULL DEFAULT '',
	created_by      INTEGER REFERENCES users (id),
	created_at      TEXT    NOT NULL,
	updated_at      TEXT    NOT NULL,
	FOREIGN KEY (project_id, task_id) REFERENCES tasks (project_id, id) ON DELETE CASCADE
);
CREATE INDEX task_schedules_by_due ON task_schedules (enabled, next_run_at, id);
CREATE INDEX task_schedules_by_task ON task_schedules (project_id, task_id, id);

---------------------------------------------------------------------------
-- 0021 Outbound project run webhooks
---------------------------------------------------------------------------

-- Outbound webhook notifications for finished runs. Webhook URLs (which
-- contain bearer tokens in Slack/Teams incoming webhooks) and optional
-- HMAC-SHA256 signing secrets are stored encrypted in credentials (kind
-- 'secret') so no webhook secret is ever kept in plaintext or returned by GET.
CREATE TABLE project_webhooks (
	id                    INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id            INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
	name                  TEXT    NOT NULL CHECK (name <> ''),
	kind                  TEXT    NOT NULL DEFAULT 'generic' CHECK (kind IN ('generic', 'slack', 'teams')),
	url_credential_id     INTEGER NOT NULL REFERENCES credentials (id),
	signing_credential_id INTEGER REFERENCES credentials (id),
	on_succeeded          INTEGER NOT NULL DEFAULT 0 CHECK (on_succeeded IN (0, 1)),
	on_failed             INTEGER NOT NULL DEFAULT 1 CHECK (on_failed IN (0, 1)),
	on_cancelled          INTEGER NOT NULL DEFAULT 1 CHECK (on_cancelled IN (0, 1)),
	protected_only        INTEGER NOT NULL DEFAULT 0 CHECK (protected_only IN (0, 1)),
	enabled               INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
	last_sent_at          TEXT,
	last_status_code      INTEGER,
	last_error            TEXT    NOT NULL DEFAULT '',
	created_by            INTEGER REFERENCES users (id),
	created_at            TEXT    NOT NULL,
	updated_at            TEXT    NOT NULL
);
CREATE INDEX project_webhooks_by_project ON project_webhooks (project_id, id);

---------------------------------------------------------------------------
-- 0022 Optional two-person approval gate for protected environments
---------------------------------------------------------------------------

-- Optional two-person approval gate on protected environments, plus pending
-- run approval queue enforcing that requested_by != decided_by on approval.
ALTER TABLE environments ADD COLUMN require_approval INTEGER NOT NULL DEFAULT 0 CHECK (require_approval IN (0, 1));

CREATE TABLE run_approvals (
	id              INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id      INTEGER NOT NULL,
	task_id         INTEGER NOT NULL,
	server_ids_json TEXT    NOT NULL,
	values_json     TEXT    NOT NULL DEFAULT '{}',
	show_diff       INTEGER NOT NULL DEFAULT 0 CHECK (show_diff IN (0, 1)),
	use_last_commit INTEGER NOT NULL DEFAULT 0 CHECK (use_last_commit IN (0, 1)),
	status          TEXT    NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'rejected', 'cancelled')),
	requested_by    INTEGER NOT NULL REFERENCES users (id),
	requester_name  TEXT    NOT NULL,
	decided_by      INTEGER REFERENCES users (id),
	decider_name    TEXT    NOT NULL DEFAULT '',
	note            TEXT    NOT NULL DEFAULT '',
	run_id          INTEGER REFERENCES runs (id) ON DELETE SET NULL,
	created_at      TEXT    NOT NULL,
	decided_at      TEXT,
	FOREIGN KEY (project_id, task_id) REFERENCES tasks (project_id, id) ON DELETE CASCADE
);
CREATE INDEX run_approvals_by_project ON run_approvals (project_id, status, id);

---------------------------------------------------------------------------
-- 0023 Approvals pin the task version and expire
---------------------------------------------------------------------------

-- Two-person approval pins what was asked (docs/api-slice-7.md, F8, D2,
-- D3). A request is of a task run or of a schedule, holds the task's
-- version and the dry-run switch, and expires 24 hours after it was made.
-- A schedule points at its latest request.
CREATE TABLE run_approvals_new (
	id              INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id      INTEGER NOT NULL,
	task_id         INTEGER NOT NULL,
	kind            TEXT    NOT NULL DEFAULT 'run' CHECK (kind IN ('run', 'schedule')),
	-- NULL only for a request made before this migration: the version it
	-- was asked for is not known, so approving it answers task_changed.
	task_version    INTEGER CHECK (task_version >= 1),
	-- No foreign key: a request outlives its schedule, cancelled.
	schedule_id     INTEGER,
	server_ids_json TEXT    NOT NULL,
	values_json     TEXT    NOT NULL DEFAULT '{}',
	dry_run         INTEGER NOT NULL DEFAULT 0 CHECK (dry_run IN (0, 1)),
	show_diff       INTEGER NOT NULL DEFAULT 0 CHECK (show_diff IN (0, 1)),
	use_last_commit INTEGER NOT NULL DEFAULT 0 CHECK (use_last_commit IN (0, 1)),
	status          TEXT    NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'rejected', 'cancelled', 'expired')),
	requested_by    INTEGER NOT NULL REFERENCES users (id),
	requester_name  TEXT    NOT NULL,
	decided_by      INTEGER REFERENCES users (id),
	decider_name    TEXT    NOT NULL DEFAULT '',
	note            TEXT    NOT NULL DEFAULT '',
	run_id          INTEGER REFERENCES runs (id) ON DELETE SET NULL,
	created_at      TEXT    NOT NULL,
	expires_at      TEXT    NOT NULL,
	decided_at      TEXT,
	CHECK ((kind = 'schedule') = (schedule_id IS NOT NULL)),
	FOREIGN KEY (project_id, task_id) REFERENCES tasks (project_id, id) ON DELETE CASCADE
);
INSERT INTO run_approvals_new (id, project_id, task_id, kind, task_version, schedule_id, server_ids_json, values_json, dry_run,
	show_diff, use_last_commit, status, requested_by, requester_name, decided_by, decider_name, note, run_id, created_at, expires_at, decided_at)
SELECT id, project_id, task_id, 'run', NULL, NULL, server_ids_json, values_json, 0,
	show_diff, use_last_commit, status, requested_by, requester_name, decided_by, decider_name, note, run_id, created_at,
	strftime('%Y-%m-%dT%H:%M:%SZ', created_at, '+24 hours'), decided_at
FROM run_approvals;
DROP TABLE run_approvals;
ALTER TABLE run_approvals_new RENAME TO run_approvals;
CREATE INDEX run_approvals_by_project ON run_approvals (project_id, status, id);
CREATE INDEX run_approvals_by_schedule ON run_approvals (schedule_id) WHERE schedule_id IS NOT NULL;

ALTER TABLE task_schedules ADD COLUMN approval_id INTEGER REFERENCES run_approvals (id) ON DELETE SET NULL;

---------------------------------------------------------------------------
-- 0024 Schedules follow rulings Q3 and Q4 and read cron in a time zone
---------------------------------------------------------------------------

-- Schedules follow rulings Q3 and Q4 and read their cron in a time zone
-- (docs/api-slice-7.md, "Schedules"; findings F4, F5, F6, F14).
--
-- time_zone is an IANA name; a schedule made before this migration was
-- read in UTC and stays so. paused_reason is the plain sentence mangest
-- gives when it pauses a schedule whose maker may no longer start it, so
-- it is empty whenever the schedule is on. last_skip_at and
-- last_skip_reason are the last start that was skipped, such as one found
-- a period or more late after mangest was down.
ALTER TABLE task_schedules ADD COLUMN time_zone TEXT NOT NULL DEFAULT 'UTC' CHECK (time_zone <> '');
ALTER TABLE task_schedules ADD COLUMN paused_reason TEXT NOT NULL DEFAULT '' CHECK (paused_reason = '' OR enabled = 0);
ALTER TABLE task_schedules ADD COLUMN last_skip_at TEXT;
ALTER TABLE task_schedules ADD COLUMN last_skip_reason TEXT NOT NULL DEFAULT '';

---------------------------------------------------------------------------
-- 0025 Webhook attempts: each try to send, the last 20 per webhook
---------------------------------------------------------------------------

-- Each try to send a webhook, the last 20 per webhook (docs/api-slice-7.md,
-- "Tries"; finding F9). An attempt never holds the address or the signing
-- key: error is one plain sentence. run_id is NULL for a "send a test".
-- Attempts are not events in the trail.
CREATE TABLE webhook_attempts (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	webhook_id  INTEGER NOT NULL REFERENCES project_webhooks (id) ON DELETE CASCADE,
	at          TEXT    NOT NULL,
	run_id      INTEGER,
	delivery_id TEXT    NOT NULL,
	attempt     INTEGER NOT NULL CHECK (attempt >= 1),
	status_code INTEGER,
	error       TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX webhook_attempts_by_webhook ON webhook_attempts (webhook_id, id);

---------------------------------------------------------------------------
-- 0026 Approval commit: the commit a request was made at, shown, not pinned
---------------------------------------------------------------------------

-- The commit mangest had for the task's repository when a request was made
-- (ruling D9 of 2026-12-12, docs/api-slice-7.md, "What the approver
-- approves"). It is shown to the approver and pins nothing: playbook
-- content is governed by the git host. '' for a request made before.
ALTER TABLE run_approvals ADD COLUMN commit_hash TEXT NOT NULL DEFAULT '';

---------------------------------------------------------------------------
-- 0027 Server host keys: the address and port a key was confirmed for
---------------------------------------------------------------------------

-- Host keys, ruling D13 (docs/api-slice-7.md, "Host keys"). A confirmed key
-- belongs to one address and port: host_key_address and host_key_port are
-- what it was confirmed for, and a server whose present ones differ is not
-- confirmed. host_key_type is the key's type, for a confirmed key or one
-- seen before D13. host_key_upgrade marks the ssh servers that were there
-- before this migration, for mangest's next start to look at once in the
-- old project-wide known_hosts file.
ALTER TABLE servers ADD COLUMN host_key_type TEXT NOT NULL DEFAULT '';
ALTER TABLE servers ADD COLUMN host_key_address TEXT NOT NULL DEFAULT '';
ALTER TABLE servers ADD COLUMN host_key_port INTEGER NOT NULL DEFAULT 0;
ALTER TABLE servers ADD COLUMN host_key_upgrade INTEGER NOT NULL DEFAULT 0 CHECK (host_key_upgrade IN (0, 1));
UPDATE servers SET host_key_upgrade = 1 WHERE connection = 'ssh';

---------------------------------------------------------------------------
-- 0028 Git host keys: one per address and port, per project
---------------------------------------------------------------------------

-- The repository's git host key, ruling D13 (docs/api-slice-7.md, "Host
-- keys", "The repository's git host"). One row per address and port the
-- project's repositories reach by ssh. trusted is 1 when an admin confirmed
-- the key, whose line is then in <data>/projects/<id>/known_hosts.d/git; 0
-- when mangest had it from before D13 and nobody confirmed it. A repository
-- marked host_key_upgrade was there before this migration, for mangest's
-- next start to look at once in the old project-wide known_hosts file.
CREATE TABLE git_host_keys (
	project_id  INTEGER NOT NULL REFERENCES projects (id),
	address     TEXT    NOT NULL CHECK (address <> ''),
	port        INTEGER NOT NULL CHECK (port BETWEEN 1 AND 65535),
	trusted     INTEGER NOT NULL CHECK (trusted IN (0, 1)),
	key_type    TEXT    NOT NULL CHECK (key_type <> ''),
	fingerprint TEXT    NOT NULL CHECK (fingerprint LIKE 'SHA256:%'),
	PRIMARY KEY (project_id, address, port)
);
ALTER TABLE repositories ADD COLUMN host_key_upgrade INTEGER NOT NULL DEFAULT 0 CHECK (host_key_upgrade IN (0, 1));
UPDATE repositories SET host_key_upgrade = 1;

---------------------------------------------------------------------------
-- 0029 Standards: tasks servers should always meet
---------------------------------------------------------------------------

-- A task an admin marked as a standard (docs/api-slice-8.md, "Standards").
-- Kept beside the task, not in its version, so marking one needs no new
-- approval. Whether a server meets it is read from runs: no result is kept.
CREATE TABLE task_standards (
	task_id   INTEGER PRIMARY KEY REFERENCES tasks (id) ON DELETE CASCADE,
	marked_by INTEGER REFERENCES users (id),  -- NULL: marked by mangest
	marked_at TEXT    NOT NULL
);

---------------------------------------------------------------------------
-- 0030 Server facts: what is on each server
---------------------------------------------------------------------------

-- The allow-listed facts last read from the server with Ansible's setup
-- module, collected_at inside (docs/api-slice-8.md, "Server facts").
-- NULL: never read, or lost with the host key when the address changed.
ALTER TABLE servers ADD COLUMN facts_json TEXT CHECK (facts_json IS NULL OR json_valid(facts_json));

---------------------------------------------------------------------------
-- 0031 Changed host keys: a confirmed key the server no longer sends
---------------------------------------------------------------------------

-- Ruling D14 (docs/api-slice-7.md, "A changed key"). host_key_changed_* is
-- the key a server sent instead of its confirmed one, and when mangest first
-- saw it: '' and NULL while it has not changed. host_key_kept_at is set when
-- an admin kept the old key after that, so its connection test may run
-- again. host_key_confirmed_at and host_key_confirmed_by say when and by whom
-- the confirmed key was confirmed: NULL for a key from before this migration
-- or confirmed by nobody mangest knows. The same columns on git_host_keys,
-- for a git host.
ALTER TABLE servers ADD COLUMN host_key_confirmed_at TEXT;
ALTER TABLE servers ADD COLUMN host_key_confirmed_by INTEGER REFERENCES users (id);
ALTER TABLE servers ADD COLUMN host_key_changed_type TEXT NOT NULL DEFAULT '';
ALTER TABLE servers ADD COLUMN host_key_changed_fingerprint TEXT NOT NULL DEFAULT ''
	CHECK (host_key_changed_fingerprint = '' OR host_key_changed_fingerprint LIKE 'SHA256:%');
ALTER TABLE servers ADD COLUMN host_key_changed_at TEXT;
ALTER TABLE servers ADD COLUMN host_key_kept_at TEXT;
ALTER TABLE git_host_keys ADD COLUMN confirmed_at TEXT;
ALTER TABLE git_host_keys ADD COLUMN confirmed_by INTEGER REFERENCES users (id);
ALTER TABLE git_host_keys ADD COLUMN changed_type TEXT NOT NULL DEFAULT '';
ALTER TABLE git_host_keys ADD COLUMN changed_fingerprint TEXT NOT NULL DEFAULT ''
	CHECK (changed_fingerprint = '' OR changed_fingerprint LIKE 'SHA256:%');
ALTER TABLE git_host_keys ADD COLUMN changed_at TEXT;
ALTER TABLE git_host_keys ADD COLUMN kept_at TEXT;

---------------------------------------------------------------------------
-- 0032 Bound execution: an approval runs the revision it covers, or nothing
---------------------------------------------------------------------------

-- Bound execution of approved runs (docs/api-execution.md, proposed, stage
-- S1). An approval covers one revision: mangest's copy of the repository's
-- files at the commit of its last complete sync, and the binding of the
-- launch inputs mangest controls. Snapshots are kept only while something
-- references them (owner ruling 3).
CREATE TABLE revision_snapshots (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id    INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
	-- No foreign key: a repository delete releases its snapshots first.
	repository_id INTEGER NOT NULL,
	commit_hash   TEXT    NOT NULL CHECK (length(commit_hash) >= 7),
	token         TEXT    NOT NULL UNIQUE CHECK (token GLOB '[0-9a-f]*' AND length(token) = 32),
	digest        TEXT    NOT NULL,
	state         TEXT    NOT NULL DEFAULT 'ready' CHECK (state IN ('ready', 'released', 'missing', 'damaged')),
	created_at    TEXT    NOT NULL,
	released_at   TEXT,
	CHECK ((state = 'released') = (released_at IS NOT NULL))
);
CREATE UNIQUE INDEX revision_snapshots_one_ready ON revision_snapshots (repository_id, commit_hash) WHERE state = 'ready';

CREATE TABLE revision_holds (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	snapshot_id INTEGER NOT NULL REFERENCES revision_snapshots (id),
	kind        TEXT    NOT NULL CHECK (kind IN ('capture', 'launch')),
	claim       TEXT    NOT NULL,
	run_id      INTEGER,
	handed_at   TEXT,
	created_at  TEXT    NOT NULL,
	UNIQUE (snapshot_id, kind, claim)
);

-- A rebuild of run_approvals drops the table, and with foreign keys on that
-- would clear every task_schedules.approval_id through ON DELETE SET NULL.
-- The links are kept aside and put back.
CREATE TABLE migration_0032_links (schedule_id INTEGER PRIMARY KEY, approval_id INTEGER NOT NULL);
INSERT INTO migration_0032_links SELECT id, approval_id FROM task_schedules WHERE approval_id IS NOT NULL;

CREATE TABLE run_approvals_new (
	id              INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id      INTEGER NOT NULL,
	task_id         INTEGER NOT NULL,
	kind            TEXT    NOT NULL DEFAULT 'run' CHECK (kind IN ('run', 'schedule')),
	task_version    INTEGER CHECK (task_version >= 1),
	schedule_id     INTEGER,
	server_ids_json TEXT    NOT NULL,
	values_json     TEXT    NOT NULL DEFAULT '{}',
	dry_run         INTEGER NOT NULL DEFAULT 0 CHECK (dry_run IN (0, 1)),
	show_diff       INTEGER NOT NULL DEFAULT 0 CHECK (show_diff IN (0, 1)),
	use_last_commit INTEGER NOT NULL DEFAULT 0 CHECK (use_last_commit IN (0, 1)),
	status          TEXT    NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'rejected', 'cancelled', 'expired', 'revoked')),
	requested_by    INTEGER NOT NULL REFERENCES users (id),
	requester_name  TEXT    NOT NULL,
	decided_by      INTEGER REFERENCES users (id),
	decider_name    TEXT    NOT NULL DEFAULT '',
	note            TEXT    NOT NULL DEFAULT '',
	run_id          INTEGER REFERENCES runs (id) ON DELETE SET NULL,
	created_at      TEXT    NOT NULL,
	expires_at      TEXT    NOT NULL,
	decided_at      TEXT,
	commit_hash     TEXT    NOT NULL DEFAULT '',
	snapshot_id           INTEGER REFERENCES revision_snapshots (id),
	inventory_snapshot_id INTEGER REFERENCES revision_snapshots (id),
	-- Internal: never returned by the API. Holds ids, versions and
	-- settings, never a secret value.
	binding_json    TEXT    NOT NULL DEFAULT '',
	binding_key     TEXT    NOT NULL DEFAULT '',
	role            TEXT    NOT NULL DEFAULT 'request' CHECK (role IN ('request', 'candidate')),
	superseded_by   INTEGER,
	revoked_by      INTEGER REFERENCES users (id),
	revoker_name    TEXT    NOT NULL DEFAULT '',
	revoked_at      TEXT,
	revoke_note     TEXT    NOT NULL DEFAULT '',
	-- 1 for a request this migration cancelled, until mangest's first
	-- start records the event for it.
	legacy_cancel   INTEGER NOT NULL DEFAULT 0 CHECK (legacy_cancel IN (0, 1)),
	CHECK ((kind = 'schedule') = (schedule_id IS NOT NULL)),
	CHECK (status <> 'revoked' OR (revoked_at IS NOT NULL AND revoke_note <> '')),
	FOREIGN KEY (project_id, task_id) REFERENCES tasks (project_id, id) ON DELETE CASCADE
);
INSERT INTO run_approvals_new (id, project_id, task_id, kind, task_version, schedule_id, server_ids_json, values_json, dry_run,
	show_diff, use_last_commit, status, requested_by, requester_name, decided_by, decider_name, note, run_id, created_at, expires_at,
	decided_at, commit_hash)
SELECT id, project_id, task_id, kind, task_version, schedule_id, server_ids_json, values_json, dry_run,
	show_diff, use_last_commit, status, requested_by, requester_name, decided_by, decider_name, note, run_id, created_at, expires_at,
	decided_at, commit_hash
FROM run_approvals;
DROP TABLE run_approvals;
ALTER TABLE run_approvals_new RENAME TO run_approvals;
CREATE INDEX run_approvals_by_project ON run_approvals (project_id, status, id);
CREATE INDEX run_approvals_by_schedule ON run_approvals (schedule_id) WHERE schedule_id IS NOT NULL;
UPDATE task_schedules SET approval_id = (SELECT l.approval_id FROM migration_0032_links l WHERE l.schedule_id = task_schedules.id)
	WHERE id IN (SELECT schedule_id FROM migration_0032_links);
DROP TABLE migration_0032_links;

CREATE TABLE approval_reviews (
	id                   INTEGER PRIMARY KEY AUTOINCREMENT,
	approval_id          INTEGER NOT NULL REFERENCES run_approvals (id) ON DELETE CASCADE,
	token                TEXT    NOT NULL UNIQUE,
	viewer_id            INTEGER NOT NULL REFERENCES users (id),
	baseline_approval_id INTEGER,
	live_binding_key     TEXT    NOT NULL,
	created_at           TEXT    NOT NULL,
	expires_at           TEXT    NOT NULL
);

ALTER TABLE repositories   ADD COLUMN inputs_commit TEXT NOT NULL DEFAULT '';
ALTER TABLE credentials    ADD COLUMN value_version INTEGER NOT NULL DEFAULT 1 CHECK (value_version >= 1);
ALTER TABLE environments   ADD COLUMN while_review_pending TEXT NOT NULL DEFAULT 'continue'
	CHECK (while_review_pending IN ('continue', 'suspend'));
ALTER TABLE environments   ADD COLUMN policy_version INTEGER NOT NULL DEFAULT 1;
ALTER TABLE task_schedules ADD COLUMN in_force_approval_id INTEGER REFERENCES run_approvals (id) ON DELETE SET NULL;
ALTER TABLE task_schedules ADD COLUMN fallback_approval_id INTEGER REFERENCES run_approvals (id) ON DELETE SET NULL;
ALTER TABLE task_schedules ADD COLUMN in_force_verified INTEGER NOT NULL DEFAULT 0 CHECK (in_force_verified IN (0, 1));
ALTER TABLE task_schedules ADD COLUMN hold_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE task_schedules ADD COLUMN legacy_hold INTEGER NOT NULL DEFAULT 0 CHECK (legacy_hold IN (0, 1));
ALTER TABLE runs           ADD COLUMN approval_id INTEGER;
ALTER TABLE runs           ADD COLUMN revision_role TEXT CHECK (revision_role IN ('approved', 'candidate', 'fallback'));
ALTER TABLE runs           ADD COLUMN handed_at TEXT;

-- Owner ruling 1A, finding H6: nothing approved before binds code, so every
-- request still open is cancelled, and every schedule that needs approval
-- now holds for a fresh review, whatever its request's status. No start is
-- caught up. Schedules that need no approval are untouched.
UPDATE run_approvals
	SET status = 'cancelled', decided_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now'),
		note = 'Approvals now cover the exact code and servers. Ask again.', legacy_cancel = 1
	WHERE status = 'pending' OR (kind = 'run' AND status = 'approved' AND run_id IS NULL);
UPDATE task_schedules
	SET hold_reason = 'legacy_approval', legacy_hold = 1, next_run_at = NULL
	WHERE EXISTS (
		SELECT 1 FROM json_each(task_schedules.server_ids_json) j
		JOIN servers s ON s.project_id = task_schedules.project_id AND s.id = j.value
		JOIN environments e ON e.project_id = s.project_id AND e.id = s.environment_id
		WHERE e.protected = 1 AND e.require_approval = 1
	);

---------------------------------------------------------------------------
-- 0033 Review policy: self-review apart from a second person's, and the fallback start
---------------------------------------------------------------------------
-- Review policy (docs/api-execution.md, section 19, proposed, stage S2).
--
-- review_by: who may approve a run in an environment that requires
-- approval. second_person is D12 as it was: never the asker or the saver
-- of the task version. self lets one person review their own request; such
-- an approval is recorded with independent = 0 and never stands in for a
-- second person's: it holds only while every environment it runs in still
-- says self.
ALTER TABLE environments   ADD COLUMN review_by TEXT NOT NULL DEFAULT 'second_person'
	CHECK (review_by IN ('second_person', 'self'));
ALTER TABLE run_approvals  ADD COLUMN independent INTEGER NOT NULL DEFAULT 1 CHECK (independent IN (0, 1));
-- 1 while a schedule's revision in force is its previous verified revision,
-- put back for one start after a newly approved revision failed before
-- Ansible was handed anything (section 13). Its outcome decides what comes
-- next: success keeps it in force, anything else holds the schedule.
ALTER TABLE task_schedules ADD COLUMN running_fallback INTEGER NOT NULL DEFAULT 0 CHECK (running_fallback IN (0, 1));

---------------------------------------------------------------------------
-- 0034 What a review compared: its fingerprint and its unknowns
---------------------------------------------------------------------------
-- What a review compared (docs/api-execution.md, 8.1 and 8.2, proposed,
-- stage S3).
--
-- impact_key: an internal fingerprint of the comparison the viewer was
-- shown (the changed paths and key names, the targets, the identities and
-- the unknowns; never a value). Approve works the comparison out again and
-- refuses with review_stale when it differs, so a person approves only what
-- they saw. It is never returned.
-- unknown_count: how many items of that comparison mangest could not
-- compare. Approve needs accept_unknown when it is above 0. A token issued
-- before this migration counts as having unknowns, so it fails closed.
ALTER TABLE approval_reviews ADD COLUMN impact_key TEXT NOT NULL DEFAULT '';
ALTER TABLE approval_reviews ADD COLUMN unknown_count INTEGER NOT NULL DEFAULT 1 CHECK (unknown_count >= 0);

---------------------------------------------------------------------------
-- 0035 Run evidence: who started a run, from what, and what reached Ansible
---------------------------------------------------------------------------
-- What a run was started from and with (docs/api-execution.md, section 21,
-- proposed, stage S4 evidence).
--
-- One row per run recorded from this version on, written in the same
-- transaction as the run itself, so a run is never recorded without it. A
-- run recorded before has none, and its evidence says so: nothing is made up
-- for it.
--
-- trigger: what started the run: a person's start (person), a second
-- person's approval of a request (approval), or a schedule (schedule).
-- schedule_id: the schedule a start was of. No foreign key: a schedule may
-- be deleted, and manifest_json keeps its name.
-- manifest_json: who asked, who approved, whom the run ran as, the revision,
-- the inputs and the servers as mangest held them when it recorded the run.
-- Never a secret: a credential is named with its value version only, a key
-- file only as set or not set, a value only by its name.
-- execution_json: what mangest gave Ansible, written immediately before
-- Ansible's process starts. '' when the run ended before that, so nothing
-- of the run reached Ansible.
CREATE TABLE run_evidence (
	run_id         INTEGER PRIMARY KEY REFERENCES runs (id) ON DELETE CASCADE,
	trigger        TEXT    NOT NULL CHECK (trigger IN ('person', 'approval', 'schedule')),
	schedule_id    INTEGER,
	manifest_json  TEXT    NOT NULL CHECK (json_valid(manifest_json)),
	execution_json TEXT    NOT NULL DEFAULT '' CHECK (execution_json = '' OR json_valid(execution_json)),
	created_at     TEXT    NOT NULL,
	CHECK ((trigger = 'schedule') = (schedule_id IS NOT NULL))
);
CREATE INDEX run_evidence_schedule ON run_evidence (schedule_id) WHERE schedule_id IS NOT NULL;

---------------------------------------------------------------------------
-- 0036 Who changed what a schedule runs on
---------------------------------------------------------------------------
-- Who changed what a schedule runs on (docs/api-execution.md, section 23,
-- proposed; review finding 4).
--
-- One row per change of a server, a followed file's settings or a
-- credential's value, written in the same transaction as the change and its
-- audit event. A schedule's request is not approved independently by anyone
-- who changed one of the request's servers, followed files or credentials
-- after the schedule's last independent approval.
--
-- changed_by: the person who caused the change: the one who made it, or the
-- one whose call made mangest write it (a followed file read again after
-- their sync, its settings given to its servers). NULL when no person
-- caused it: mangest on its own (a sync by a Git webhook or a schedule), or
-- a change from before this migration that mangest made by itself.
-- changed_by_name: their display name then, or mangest.
-- via: person when changed_by made the change, mangest when mangest wrote
-- it. The audit event keeps its own actor: mangest stays mangest there.
-- audit_event_id: the change's event. No foreign keys: like the trail, the
-- record outlives what it describes. Never a value, a key or a token.
CREATE TABLE target_changes (
	id              INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id      INTEGER NOT NULL,
	at              TEXT    NOT NULL,
	changed_by      INTEGER,
	changed_by_name TEXT    NOT NULL,
	via             TEXT    NOT NULL CHECK (via IN ('person', 'mangest')),
	action          TEXT    NOT NULL,
	subject_type    TEXT    NOT NULL CHECK (subject_type IN ('server', 'inventory_source', 'credential')),
	subject_id      INTEGER NOT NULL,
	audit_event_id  INTEGER,
	CHECK (via = 'mangest' OR changed_by IS NOT NULL)
);
CREATE INDEX target_changes_by_subject ON target_changes (project_id, subject_type, subject_id, id);

-- The changes the trail already holds. A write mangest made for a person
-- before this migration names no person: who caused it is not known.
INSERT INTO target_changes (project_id, at, changed_by, changed_by_name, via, action, subject_type, subject_id, audit_event_id)
SELECT project_id, at, actor_user_id, actor_name, CASE WHEN actor_user_id IS NULL THEN 'mangest' ELSE 'person' END,
	action, subject_type, subject_id, id
FROM audit_events
WHERE project_id IS NOT NULL AND (
	(subject_type = 'server' AND action IN ('server.added', 'server.updated', 'server.removed', 'server.left_inventory',
		'server.host_key_trusted', 'server.host_key_invalidated'))
	OR (subject_type = 'inventory_source' AND action IN ('inventory_source.followed', 'inventory_source.updated', 'inventory_source.unfollowed'))
	OR (subject_type = 'credential' AND (action = 'credential.deleted'
		OR (action = 'credential.updated' AND json_extract(changes_json, '$.rotated') IS NOT NULL))))
ORDER BY id;

-- target_change_mark: the last target_changes id when the request was made,
-- then, once it is approved, when it was approved. A schedule's review
-- window starts after the mark of its last independent approval, or, with
-- none, of its first request. For a request from before, the mark is the
-- last change strictly before its decision (or its making): times are in
-- whole seconds, so a change in the same second counts as after, and its
-- changer stays left out.
ALTER TABLE run_approvals ADD COLUMN target_change_mark INTEGER;
UPDATE run_approvals SET target_change_mark = (SELECT COALESCE(max(tc.id), 0) FROM target_changes tc
	WHERE tc.at < CASE WHEN run_approvals.status IN ('approved', 'revoked') AND run_approvals.decided_at IS NOT NULL
		THEN run_approvals.decided_at ELSE run_approvals.created_at END);

---------------------------------------------------------------------------
-- 0037 The window of a subject that joined later
---------------------------------------------------------------------------
-- The review window of a subject that joined a schedule later
-- (docs/api-execution.md, section 23.2; follow-up of review finding 4).
--
-- request_change_mark: the last target_changes id when the request was
-- made. Unlike target_change_mark, an approval never overwrites it, so the
-- schedule's first request keeps the start of the window for a server,
-- followed file or credential that no independent approval named yet. For
-- a request from before, it is the last change strictly before its making:
-- times are in whole seconds, so a change in the same second counts as
-- after, and its changer stays left out.
ALTER TABLE run_approvals ADD COLUMN request_change_mark INTEGER;
UPDATE run_approvals SET request_change_mark = (SELECT COALESCE(max(tc.id), 0) FROM target_changes tc
	WHERE tc.at < run_approvals.created_at);

----------------------------------------------------------------------------
-- 0038 iam_execution
-- The highest revision is authoritative. NULL is an explicit disable event.
CREATE TABLE iam_execution_policy_history (
    project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    revision INTEGER NOT NULL CHECK (revision > 0),
    policy TEXT CHECK (policy IS NULL OR (typeof(policy) = 'text' AND length(CAST(policy AS BLOB)) BETWEEN 2 AND 32768 AND json_valid(policy) AND json_type(policy) = 'object')),
    actor INTEGER NOT NULL,
    created_at TEXT NOT NULL,
    PRIMARY KEY (project_id, revision)
) WITHOUT ROWID;

----------------------------------------------------------------------------
-- 0039 Task favorites
----------------------------------------------------------------------------
-- A person's own ordered list of tasks, per project (docs/api-workspace.md).
-- It is a reference only: no values, servers or confirmations, so it can
-- never start a run or grant a right. A task that is archived, or a project
-- the person loses, hides the row rather than deleting it.
CREATE TABLE task_favorites (
	person_id  INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
	project_id INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
	task_id    INTEGER NOT NULL,
	position   INTEGER NOT NULL CHECK (position >= 0),
	created_at TEXT    NOT NULL,
	PRIMARY KEY (person_id, project_id, task_id),
	UNIQUE (person_id, project_id, position),
	FOREIGN KEY (project_id, task_id) REFERENCES tasks (project_id, id) ON DELETE CASCADE
) WITHOUT ROWID;

----------------------------------------------------------------------------
-- 0040 Task presets
----------------------------------------------------------------------------
-- A person's own named filling of one task's run form (docs/api-workspace.md,
-- "Run presets"). It never starts a run or grants a right, and holds no
-- confirmation and no credential. servers keeps each server's name, since a
-- server can be deleted outright and the preset still names what went.
-- run_values, because VALUES is an SQL keyword.
CREATE TABLE task_presets (
	id         INTEGER PRIMARY KEY,
	person_id  INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
	project_id INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
	task_id    INTEGER NOT NULL,
	name       TEXT    NOT NULL CHECK (length(trim(name)) > 0),
	servers    TEXT    NOT NULL DEFAULT '[]' CHECK (json_valid(servers) AND json_type(servers) = 'array'),
	run_values TEXT    NOT NULL DEFAULT '{}' CHECK (json_valid(run_values) AND json_type(run_values) = 'object'),
	dry_run    INTEGER NOT NULL DEFAULT 0 CHECK (dry_run IN (0, 1)),
	show_diff  INTEGER NOT NULL DEFAULT 0 CHECK (show_diff IN (0, 1)),
	created_at TEXT    NOT NULL,
	updated_at TEXT    NOT NULL,
	FOREIGN KEY (project_id, task_id) REFERENCES tasks (project_id, id) ON DELETE CASCADE
);

CREATE UNIQUE INDEX task_presets_name ON task_presets (person_id, task_id, name COLLATE NOCASE);

----------------------------------------------------------------------------
-- 0041 Emergency stop
----------------------------------------------------------------------------
-- A project's emergency stop (docs/api-emergency-stop.md):
-- set while emergency_stop_at is not NULL, and
-- then no run of the project starts. One current state per project, so
-- columns and not a table; its history is in audit_events. The revision goes
-- up on every engage and release, so a release names the stop it saw.
ALTER TABLE projects ADD COLUMN emergency_stop_at TEXT;
ALTER TABLE projects ADD COLUMN emergency_stop_by INTEGER REFERENCES users (id);
ALTER TABLE projects ADD COLUMN emergency_stop_reason TEXT NOT NULL DEFAULT '' CHECK (length(emergency_stop_reason) <= 500);
ALTER TABLE projects ADD COLUMN emergency_stop_revision INTEGER NOT NULL DEFAULT 0 CHECK (emergency_stop_revision >= 0);

----------------------------------------------------------------------------
-- 0042 Control evidence
----------------------------------------------------------------------------
-- Structured findings from check runs, per-control exceptions and framework
-- references (docs/api-slice-9.md). Reports and observations are history and cascade
-- with their run; exceptions are current state and cascade with their
-- server; references stay unverified until a person reviews them.

-- servers has UNIQUE (project_id, name) from 0010, not (project_id, id),
-- which control_exceptions references to keep exceptions within one project.
CREATE UNIQUE INDEX servers_project_and_id ON servers (project_id, id);

CREATE TABLE evidence_reports (
	id             INTEGER PRIMARY KEY,
	project_id     INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
	run_id         INTEGER NOT NULL REFERENCES runs (id) ON DELETE CASCADE,
	task_id        INTEGER NOT NULL,
	task_version   INTEGER NOT NULL,
	commit_hash    TEXT    NOT NULL,
	server_id      INTEGER NOT NULL,          -- history: no FK, as run_servers
	server_name    TEXT    NOT NULL,
	dry_run        INTEGER NOT NULL CHECK (dry_run IN (0, 1)),
	observed_at    TEXT    NOT NULL,          -- the run's finished_at
	status         TEXT    NOT NULL CHECK (status IN ('accepted', 'missing', 'rejected')),
	reason         TEXT    NOT NULL DEFAULT '' CHECK (reason IN ('', 'run_incomplete', 'not_a_file', 'too_large',
	                 'not_valid_json', 'does_not_match_task', 'wrong_server', 'control_invalid', 'contains_secret')),
	detail         TEXT    NOT NULL DEFAULT '' CHECK (length(detail) <= 300),
	check_id       TEXT    NOT NULL DEFAULT '',
	check_revision INTEGER,
	platform       TEXT    NOT NULL DEFAULT '{}' CHECK (json_valid(platform) AND length(platform) <= 300),
	sha256         TEXT    NOT NULL DEFAULT '',
	size_bytes     INTEGER NOT NULL DEFAULT 0 CHECK (size_bytes BETWEEN 0 AND 8388608),
	CHECK ((status = 'rejected') = (reason <> '')),
	UNIQUE (run_id, server_id),
	FOREIGN KEY (project_id, task_id) REFERENCES tasks (project_id, id)
);
CREATE INDEX evidence_reports_latest ON evidence_reports (project_id, task_id, server_id, run_id DESC);

CREATE TABLE control_observations (
	report_id  INTEGER NOT NULL REFERENCES evidence_reports (id) ON DELETE CASCADE,
	control_id TEXT    NOT NULL CHECK (length(control_id) BETWEEN 1 AND 63),
	outcome    TEXT    NOT NULL CHECK (outcome IN ('met', 'not_met', 'not_applicable', 'unknown', 'check_failed')),
	observed   TEXT    NOT NULL CHECK (length(observed) <= 300),
	expected   TEXT    NOT NULL CHECK (length(expected) <= 200),
	PRIMARY KEY (report_id, control_id)
) WITHOUT ROWID;

CREATE TABLE control_exceptions (
	id            INTEGER PRIMARY KEY,
	project_id    INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
	task_id       INTEGER NOT NULL,
	control_id    TEXT    NOT NULL CHECK (length(control_id) BETWEEN 1 AND 63),
	server_id     INTEGER NOT NULL,
	reason        TEXT    NOT NULL CHECK (length(trim(reason)) BETWEEN 1 AND 500),
	owner_user_id INTEGER NOT NULL REFERENCES users (id),
	expires_at    TEXT    NOT NULL,
	created_by    INTEGER NOT NULL REFERENCES users (id),
	created_at    TEXT    NOT NULL,
	revoked_by    INTEGER REFERENCES users (id),
	revoked_at    TEXT,
	CHECK (expires_at > created_at),
	CHECK ((revoked_at IS NULL) = (revoked_by IS NULL)),
	FOREIGN KEY (project_id, task_id) REFERENCES tasks (project_id, id),
	FOREIGN KEY (project_id, server_id) REFERENCES servers (project_id, id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX control_exceptions_one_open
	ON control_exceptions (task_id, control_id, server_id) WHERE revoked_at IS NULL;

CREATE TABLE control_references (
	id          INTEGER PRIMARY KEY,
	project_id  INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
	task_id     INTEGER NOT NULL,
	control_id  TEXT    NOT NULL CHECK (length(control_id) BETWEEN 1 AND 63),
	source      TEXT    NOT NULL CHECK (length(source) BETWEEN 1 AND 120),   -- benchmark name as printed
	edition     TEXT    NOT NULL CHECK (length(edition) BETWEEN 1 AND 40),   -- version as printed
	profile     TEXT    NOT NULL CHECK (length(profile) BETWEEN 1 AND 60),   -- e.g. "Level 1 - Server"
	reference   TEXT    NOT NULL CHECK (length(reference) BETWEEN 1 AND 40), -- recommendation id
	platform    TEXT    NOT NULL DEFAULT '' CHECK (length(platform) <= 60),  -- shown on matching servers only
	limitations TEXT    NOT NULL DEFAULT '' CHECK (length(limitations) <= 500),
	status      TEXT    NOT NULL DEFAULT 'unverified' CHECK (status IN ('unverified', 'reviewed')),
	review_note TEXT    NOT NULL DEFAULT '' CHECK (length(review_note) <= 500),
	reviewed_by INTEGER REFERENCES users (id),
	reviewed_at TEXT,
	CHECK ((status = 'reviewed') = (reviewed_by IS NOT NULL AND reviewed_at IS NOT NULL AND review_note <> '')),
	UNIQUE (task_id, control_id, source, edition, profile),
	FOREIGN KEY (project_id, task_id) REFERENCES tasks (project_id, id)
);
