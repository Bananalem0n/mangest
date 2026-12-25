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
