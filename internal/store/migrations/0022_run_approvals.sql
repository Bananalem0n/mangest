-- Optional two-person approval gate on protected environments, plus pending
-- run approval queue enforcing that requested_by != decided_by on approval.
ALTER TABLE environments ADD COLUMN require_approval INTEGER NOT NULL DEFAULT 0 CHECK (require_approval IN (0, 1));

CREATE TABLE run_approvals (
	id              INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id      INTEGER NOT NULL,
	task_id         INTEGER NOT NULL,
	server_ids_json TEXT    NOT NULL,
	values_json     TEXT    NOT NULL DEFAULT '{}',
	show_diff       INTEGER NOT NULL DEFAULT 0 CHECK (show_diff IN (0, 1)),
	use_last_commit INTEGER NOT NULL DEFAULT 0 CHECK (use_last_commit IN (0, 1)),
	status          TEXT    NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'rejected', 'cancelled')),
	requested_by    INTEGER NOT NULL REFERENCES users (id),
	requester_name  TEXT    NOT NULL,
	decided_by      INTEGER REFERENCES users (id),
	decider_name    TEXT    NOT NULL DEFAULT '',
	note            TEXT    NOT NULL DEFAULT '',
	run_id          INTEGER REFERENCES runs (id) ON DELETE SET NULL,
	created_at      TEXT    NOT NULL,
	decided_at      TEXT,
	FOREIGN KEY (project_id, task_id) REFERENCES tasks (project_id, id) ON DELETE CASCADE
);
CREATE INDEX run_approvals_by_project ON run_approvals (project_id, status, id);
