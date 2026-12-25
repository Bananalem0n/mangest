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
