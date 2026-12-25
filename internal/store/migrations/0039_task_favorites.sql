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
