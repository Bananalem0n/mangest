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
