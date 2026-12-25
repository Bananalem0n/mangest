-- Recurring cron schedules for tasks. Only project admins may create or
-- update schedules; each firing re-validates task status, server membership,
-- and protected-environment permissions before starting a run.
CREATE TABLE task_schedules (
	id              INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id      INTEGER NOT NULL,
	task_id         INTEGER NOT NULL,
	name            TEXT    NOT NULL CHECK (name <> ''),
	cron_expr       TEXT    NOT NULL CHECK (cron_expr <> ''),
	server_ids_json TEXT    NOT NULL DEFAULT '[]',
	values_json     TEXT    NOT NULL DEFAULT '{}',
	dry_run         INTEGER NOT NULL DEFAULT 0 CHECK (dry_run IN (0, 1)),
	show_diff       INTEGER NOT NULL DEFAULT 0 CHECK (show_diff IN (0, 1)),
	use_last_commit INTEGER NOT NULL DEFAULT 0 CHECK (use_last_commit IN (0, 1)),
	enabled         INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
	next_run_at     TEXT,
	last_run_at     TEXT,
	last_run_id     INTEGER REFERENCES runs (id) ON DELETE SET NULL,
	last_error      TEXT    NOT NULL DEFAULT '',
	created_by      INTEGER REFERENCES users (id),
	created_at      TEXT    NOT NULL,
	updated_at      TEXT    NOT NULL,
	FOREIGN KEY (project_id, task_id) REFERENCES tasks (project_id, id) ON DELETE CASCADE
);
CREATE INDEX task_schedules_by_due ON task_schedules (enabled, next_run_at, id);
CREATE INDEX task_schedules_by_task ON task_schedules (project_id, task_id, id);
