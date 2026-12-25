-- Bound execution of approved runs (docs/api-execution.md, proposed, stage
-- S1). An approval covers one revision: mangest's copy of the repository's
-- files at the commit of its last complete sync, and the binding of the
-- launch inputs mangest controls. Snapshots are kept only while something
-- references them (owner ruling 3).
CREATE TABLE revision_snapshots (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id    INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
	-- No foreign key: a repository delete releases its snapshots first.
	repository_id INTEGER NOT NULL,
	commit_hash   TEXT    NOT NULL CHECK (length(commit_hash) >= 7),
	token         TEXT    NOT NULL UNIQUE CHECK (token GLOB '[0-9a-f]*' AND length(token) = 32),
	digest        TEXT    NOT NULL,
	state         TEXT    NOT NULL DEFAULT 'ready' CHECK (state IN ('ready', 'released', 'missing', 'damaged')),
	created_at    TEXT    NOT NULL,
	released_at   TEXT,
	CHECK ((state = 'released') = (released_at IS NOT NULL))
);
CREATE UNIQUE INDEX revision_snapshots_one_ready ON revision_snapshots (repository_id, commit_hash) WHERE state = 'ready';

CREATE TABLE revision_holds (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	snapshot_id INTEGER NOT NULL REFERENCES revision_snapshots (id),
	kind        TEXT    NOT NULL CHECK (kind IN ('capture', 'launch')),
	claim       TEXT    NOT NULL,
	run_id      INTEGER,
	handed_at   TEXT,
	created_at  TEXT    NOT NULL,
	UNIQUE (snapshot_id, kind, claim)
);

-- A rebuild of run_approvals drops the table, and with foreign keys on that
-- would clear every task_schedules.approval_id through ON DELETE SET NULL.
-- The links are kept aside and put back.
CREATE TABLE migration_0032_links (schedule_id INTEGER PRIMARY KEY, approval_id INTEGER NOT NULL);
INSERT INTO migration_0032_links SELECT id, approval_id FROM task_schedules WHERE approval_id IS NOT NULL;

CREATE TABLE run_approvals_new (
	id              INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id      INTEGER NOT NULL,
	task_id         INTEGER NOT NULL,
	kind            TEXT    NOT NULL DEFAULT 'run' CHECK (kind IN ('run', 'schedule')),
	task_version    INTEGER CHECK (task_version >= 1),
	schedule_id     INTEGER,
	server_ids_json TEXT    NOT NULL,
	values_json     TEXT    NOT NULL DEFAULT '{}',
	dry_run         INTEGER NOT NULL DEFAULT 0 CHECK (dry_run IN (0, 1)),
	show_diff       INTEGER NOT NULL DEFAULT 0 CHECK (show_diff IN (0, 1)),
	use_last_commit INTEGER NOT NULL DEFAULT 0 CHECK (use_last_commit IN (0, 1)),
	status          TEXT    NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'rejected', 'cancelled', 'expired', 'revoked')),
	requested_by    INTEGER NOT NULL REFERENCES users (id),
	requester_name  TEXT    NOT NULL,
	decided_by      INTEGER REFERENCES users (id),
	decider_name    TEXT    NOT NULL DEFAULT '',
	note            TEXT    NOT NULL DEFAULT '',
	run_id          INTEGER REFERENCES runs (id) ON DELETE SET NULL,
	created_at      TEXT    NOT NULL,
	expires_at      TEXT    NOT NULL,
	decided_at      TEXT,
	commit_hash     TEXT    NOT NULL DEFAULT '',
	snapshot_id           INTEGER REFERENCES revision_snapshots (id),
	inventory_snapshot_id INTEGER REFERENCES revision_snapshots (id),
	-- Internal: never returned by the API. Holds ids, versions and
	-- settings, never a secret value.
	binding_json    TEXT    NOT NULL DEFAULT '',
	binding_key     TEXT    NOT NULL DEFAULT '',
	role            TEXT    NOT NULL DEFAULT 'request' CHECK (role IN ('request', 'candidate')),
	superseded_by   INTEGER,
	revoked_by      INTEGER REFERENCES users (id),
	revoker_name    TEXT    NOT NULL DEFAULT '',
	revoked_at      TEXT,
	revoke_note     TEXT    NOT NULL DEFAULT '',
	-- 1 for a request this migration cancelled, until mangest's first
	-- start records the event for it.
	legacy_cancel   INTEGER NOT NULL DEFAULT 0 CHECK (legacy_cancel IN (0, 1)),
	CHECK ((kind = 'schedule') = (schedule_id IS NOT NULL)),
	CHECK (status <> 'revoked' OR (revoked_at IS NOT NULL AND revoke_note <> '')),
	FOREIGN KEY (project_id, task_id) REFERENCES tasks (project_id, id) ON DELETE CASCADE
);
INSERT INTO run_approvals_new (id, project_id, task_id, kind, task_version, schedule_id, server_ids_json, values_json, dry_run,
	show_diff, use_last_commit, status, requested_by, requester_name, decided_by, decider_name, note, run_id, created_at, expires_at,
	decided_at, commit_hash)
SELECT id, project_id, task_id, kind, task_version, schedule_id, server_ids_json, values_json, dry_run,
	show_diff, use_last_commit, status, requested_by, requester_name, decided_by, decider_name, note, run_id, created_at, expires_at,
	decided_at, commit_hash
FROM run_approvals;
DROP TABLE run_approvals;
ALTER TABLE run_approvals_new RENAME TO run_approvals;
CREATE INDEX run_approvals_by_project ON run_approvals (project_id, status, id);
CREATE INDEX run_approvals_by_schedule ON run_approvals (schedule_id) WHERE schedule_id IS NOT NULL;
UPDATE task_schedules SET approval_id = (SELECT l.approval_id FROM migration_0032_links l WHERE l.schedule_id = task_schedules.id)
	WHERE id IN (SELECT schedule_id FROM migration_0032_links);
DROP TABLE migration_0032_links;

CREATE TABLE approval_reviews (
	id                   INTEGER PRIMARY KEY AUTOINCREMENT,
	approval_id          INTEGER NOT NULL REFERENCES run_approvals (id) ON DELETE CASCADE,
	token                TEXT    NOT NULL UNIQUE,
	viewer_id            INTEGER NOT NULL REFERENCES users (id),
	baseline_approval_id INTEGER,
	live_binding_key     TEXT    NOT NULL,
	created_at           TEXT    NOT NULL,
	expires_at           TEXT    NOT NULL
);

ALTER TABLE repositories   ADD COLUMN inputs_commit TEXT NOT NULL DEFAULT '';
ALTER TABLE credentials    ADD COLUMN value_version INTEGER NOT NULL DEFAULT 1 CHECK (value_version >= 1);
ALTER TABLE environments   ADD COLUMN while_review_pending TEXT NOT NULL DEFAULT 'continue'
	CHECK (while_review_pending IN ('continue', 'suspend'));
ALTER TABLE environments   ADD COLUMN policy_version INTEGER NOT NULL DEFAULT 1;
ALTER TABLE task_schedules ADD COLUMN in_force_approval_id INTEGER REFERENCES run_approvals (id) ON DELETE SET NULL;
ALTER TABLE task_schedules ADD COLUMN fallback_approval_id INTEGER REFERENCES run_approvals (id) ON DELETE SET NULL;
ALTER TABLE task_schedules ADD COLUMN in_force_verified INTEGER NOT NULL DEFAULT 0 CHECK (in_force_verified IN (0, 1));
ALTER TABLE task_schedules ADD COLUMN hold_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE task_schedules ADD COLUMN legacy_hold INTEGER NOT NULL DEFAULT 0 CHECK (legacy_hold IN (0, 1));
ALTER TABLE runs           ADD COLUMN approval_id INTEGER;
ALTER TABLE runs           ADD COLUMN revision_role TEXT CHECK (revision_role IN ('approved', 'candidate', 'fallback'));
ALTER TABLE runs           ADD COLUMN handed_at TEXT;

-- Owner ruling 1A, finding H6: nothing approved before binds code, so every
-- request still open is cancelled, and every schedule that needs approval
-- now holds for a fresh review, whatever its request's status. No start is
-- caught up. Schedules that need no approval are untouched.
UPDATE run_approvals
	SET status = 'cancelled', decided_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now'),
		note = 'Approvals now cover the exact code and servers. Ask again.', legacy_cancel = 1
	WHERE status = 'pending' OR (kind = 'run' AND status = 'approved' AND run_id IS NULL);
UPDATE task_schedules
	SET hold_reason = 'legacy_approval', legacy_hold = 1, next_run_at = NULL
	WHERE EXISTS (
		SELECT 1 FROM json_each(task_schedules.server_ids_json) j
		JOIN servers s ON s.project_id = task_schedules.project_id AND s.id = j.value
		JOIN environments e ON e.project_id = s.project_id AND e.id = s.environment_id
		WHERE e.protected = 1 AND e.require_approval = 1
	);
