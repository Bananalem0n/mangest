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
