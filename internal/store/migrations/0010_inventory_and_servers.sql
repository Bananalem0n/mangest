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
