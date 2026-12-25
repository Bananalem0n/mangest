-- Two-person approval pins what was asked (docs/api-slice-7.md, F8, D2,
-- D3). A request is of a task run or of a schedule, holds the task's
-- version and the dry-run switch, and expires 24 hours after it was made.
-- A schedule points at its latest request.
CREATE TABLE run_approvals_new (
	id              INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id      INTEGER NOT NULL,
	task_id         INTEGER NOT NULL,
	kind            TEXT    NOT NULL DEFAULT 'run' CHECK (kind IN ('run', 'schedule')),
	-- NULL only for a request made before this migration: the version it
	-- was asked for is not known, so approving it answers task_changed.
	task_version    INTEGER CHECK (task_version >= 1),
	-- No foreign key: a request outlives its schedule, cancelled.
	schedule_id     INTEGER,
	server_ids_json TEXT    NOT NULL,
	values_json     TEXT    NOT NULL DEFAULT '{}',
	dry_run         INTEGER NOT NULL DEFAULT 0 CHECK (dry_run IN (0, 1)),
	show_diff       INTEGER NOT NULL DEFAULT 0 CHECK (show_diff IN (0, 1)),
	use_last_commit INTEGER NOT NULL DEFAULT 0 CHECK (use_last_commit IN (0, 1)),
	status          TEXT    NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'rejected', 'cancelled', 'expired')),
	requested_by    INTEGER NOT NULL REFERENCES users (id),
	requester_name  TEXT    NOT NULL,
	decided_by      INTEGER REFERENCES users (id),
	decider_name    TEXT    NOT NULL DEFAULT '',
	note            TEXT    NOT NULL DEFAULT '',
	run_id          INTEGER REFERENCES runs (id) ON DELETE SET NULL,
	created_at      TEXT    NOT NULL,
	expires_at      TEXT    NOT NULL,
	decided_at      TEXT,
	CHECK ((kind = 'schedule') = (schedule_id IS NOT NULL)),
	FOREIGN KEY (project_id, task_id) REFERENCES tasks (project_id, id) ON DELETE CASCADE
);
INSERT INTO run_approvals_new (id, project_id, task_id, kind, task_version, schedule_id, server_ids_json, values_json, dry_run,
	show_diff, use_last_commit, status, requested_by, requester_name, decided_by, decider_name, note, run_id, created_at, expires_at, decided_at)
SELECT id, project_id, task_id, 'run', NULL, NULL, server_ids_json, values_json, 0,
	show_diff, use_last_commit, status, requested_by, requester_name, decided_by, decider_name, note, run_id, created_at,
	strftime('%Y-%m-%dT%H:%M:%SZ', created_at, '+24 hours'), decided_at
FROM run_approvals;
DROP TABLE run_approvals;
ALTER TABLE run_approvals_new RENAME TO run_approvals;
CREATE INDEX run_approvals_by_project ON run_approvals (project_id, status, id);
CREATE INDEX run_approvals_by_schedule ON run_approvals (schedule_id) WHERE schedule_id IS NOT NULL;

ALTER TABLE task_schedules ADD COLUMN approval_id INTEGER REFERENCES run_approvals (id) ON DELETE SET NULL;
