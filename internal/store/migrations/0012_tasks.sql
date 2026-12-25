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
