-- Runs of a playbook, and each chosen server's place and result in them.
--
-- Neither table refers to servers or repositories with a foreign key: a
-- server or repository can be deleted once no run of it is running, and
-- past runs keep its id and, for a server, the name it had.
-- AUTOINCREMENT keeps a run's id, which names its folder runs/<id> in the
-- data folder, from ever being given out twice.
--
-- arguments_json is the arguments object as the caller sent it. This slice
-- has no secret argument type (docs/api.md, "Start a run").
-- reason, finished_at and exit_code are NULL while the run is running;
-- exit_code stays NULL when Ansible was stopped by a signal or never
-- started. ansible_version is '' when mangest could not read it.
CREATE TABLE runs (
	id               INTEGER PRIMARY KEY AUTOINCREMENT,
	repository_id    INTEGER NOT NULL,
	playbook         TEXT    NOT NULL,
	arguments_json   TEXT    NOT NULL,
	dry_run          INTEGER NOT NULL CHECK (dry_run IN (0, 1)),
	tags_json        TEXT    NOT NULL,
	skip_tags_json   TEXT    NOT NULL,
	timeout_seconds  INTEGER NOT NULL,
	status           TEXT    NOT NULL
		CHECK (status IN ('running', 'succeeded', 'failed', 'cancelled', 'timed_out')),
	reason           TEXT
		CHECK (reason IN ('server_failed', 'no_servers_targeted', 'ansible_error', 'restarted', 'cancelled', 'timed_out')),
	message          TEXT    NOT NULL,
	notes_json       TEXT    NOT NULL,
	commit_hash      TEXT    NOT NULL,
	used_last_commit INTEGER NOT NULL CHECK (used_last_commit IN (0, 1)),
	ansible_version  TEXT    NOT NULL,
	started_by       TEXT    NOT NULL,
	started_at       TEXT    NOT NULL,
	finished_at      TEXT,
	exit_code        INTEGER
);

-- One row per chosen server, in the order the caller gave them (position
-- from 0). server_name is the server's name when the run started. status
-- and the counts are the server's result, filled in when the run ends:
-- status is NULL while the run is running.
CREATE TABLE run_servers (
	run_id      INTEGER NOT NULL REFERENCES runs (id),
	position    INTEGER NOT NULL,
	server_id   INTEGER NOT NULL,
	server_name TEXT    NOT NULL,
	status      TEXT
		CHECK (status IN ('ok', 'changed', 'unreachable', 'failed', 'not_targeted')),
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

-- Finds the runs a server is in, to tell whether it is busy.
CREATE INDEX run_servers_by_server ON run_servers (server_id, run_id);
