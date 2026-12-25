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
