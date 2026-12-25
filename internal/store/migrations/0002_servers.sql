-- Servers mangest can run playbooks on.
--
-- AUTOINCREMENT keeps a deleted server's id from being given to a new one,
-- so a past run's server_ids never point at a different machine.
-- groups_json is a JSON list of group names. test_json is the latest
-- connection test as the API returns it. Neither ever holds a key's
-- contents: ssh_key_path is only the path.
CREATE TABLE servers (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	name         TEXT    NOT NULL UNIQUE,
	connection   TEXT    NOT NULL CHECK (connection IN ('ssh', 'local')),
	address      TEXT    NOT NULL DEFAULT '',
	ssh_user     TEXT    NOT NULL DEFAULT '',
	ssh_port     INTEGER NOT NULL DEFAULT 0,
	ssh_key_path TEXT    NOT NULL DEFAULT '',
	groups_json  TEXT    NOT NULL DEFAULT '[]',
	uses_sudo    INTEGER NOT NULL DEFAULT 0 CHECK (uses_sudo IN (0, 1)),
	created_at   TEXT    NOT NULL,
	test_json    TEXT    NOT NULL
);
