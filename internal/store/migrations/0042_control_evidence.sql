----------------------------------------------------------------------------
-- 0042 Control evidence
----------------------------------------------------------------------------
-- Structured findings from check runs, per-control exceptions and framework
-- references (docs/api-slice-9.md). Reports and observations are history and cascade
-- with their run; exceptions are current state and cascade with their
-- server; references stay unverified until a person reviews them.

-- servers has UNIQUE (project_id, name) from 0010, not (project_id, id),
-- which control_exceptions references to keep exceptions within one project.
CREATE UNIQUE INDEX servers_project_and_id ON servers (project_id, id);

CREATE TABLE evidence_reports (
	id             INTEGER PRIMARY KEY,
	project_id     INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
	run_id         INTEGER NOT NULL REFERENCES runs (id) ON DELETE CASCADE,
	task_id        INTEGER NOT NULL,
	task_version   INTEGER NOT NULL,
	commit_hash    TEXT    NOT NULL,
	server_id      INTEGER NOT NULL,          -- history: no FK, as run_servers
	server_name    TEXT    NOT NULL,
	dry_run        INTEGER NOT NULL CHECK (dry_run IN (0, 1)),
	observed_at    TEXT    NOT NULL,          -- the run's finished_at
	status         TEXT    NOT NULL CHECK (status IN ('accepted', 'missing', 'rejected')),
	reason         TEXT    NOT NULL DEFAULT '' CHECK (reason IN ('', 'run_incomplete', 'not_a_file', 'too_large',
	                 'not_valid_json', 'does_not_match_task', 'wrong_server', 'control_invalid', 'contains_secret')),
	detail         TEXT    NOT NULL DEFAULT '' CHECK (length(detail) <= 300),
	check_id       TEXT    NOT NULL DEFAULT '',
	check_revision INTEGER,
	platform       TEXT    NOT NULL DEFAULT '{}' CHECK (json_valid(platform) AND length(platform) <= 300),
	sha256         TEXT    NOT NULL DEFAULT '',
	size_bytes     INTEGER NOT NULL DEFAULT 0 CHECK (size_bytes BETWEEN 0 AND 8388608),
	CHECK ((status = 'rejected') = (reason <> '')),
	UNIQUE (run_id, server_id),
	FOREIGN KEY (project_id, task_id) REFERENCES tasks (project_id, id)
);
CREATE INDEX evidence_reports_latest ON evidence_reports (project_id, task_id, server_id, run_id DESC);

CREATE TABLE control_observations (
	report_id  INTEGER NOT NULL REFERENCES evidence_reports (id) ON DELETE CASCADE,
	control_id TEXT    NOT NULL CHECK (length(control_id) BETWEEN 1 AND 63),
	outcome    TEXT    NOT NULL CHECK (outcome IN ('met', 'not_met', 'not_applicable', 'unknown', 'check_failed')),
	observed   TEXT    NOT NULL CHECK (length(observed) <= 300),
	expected   TEXT    NOT NULL CHECK (length(expected) <= 200),
	PRIMARY KEY (report_id, control_id)
) WITHOUT ROWID;

CREATE TABLE control_exceptions (
	id            INTEGER PRIMARY KEY,
	project_id    INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
	task_id       INTEGER NOT NULL,
	control_id    TEXT    NOT NULL CHECK (length(control_id) BETWEEN 1 AND 63),
	server_id     INTEGER NOT NULL,
	reason        TEXT    NOT NULL CHECK (length(trim(reason)) BETWEEN 1 AND 500),
	owner_user_id INTEGER NOT NULL REFERENCES users (id),
	expires_at    TEXT    NOT NULL,
	created_by    INTEGER NOT NULL REFERENCES users (id),
	created_at    TEXT    NOT NULL,
	revoked_by    INTEGER REFERENCES users (id),
	revoked_at    TEXT,
	CHECK (expires_at > created_at),
	CHECK ((revoked_at IS NULL) = (revoked_by IS NULL)),
	FOREIGN KEY (project_id, task_id) REFERENCES tasks (project_id, id),
	FOREIGN KEY (project_id, server_id) REFERENCES servers (project_id, id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX control_exceptions_one_open
	ON control_exceptions (task_id, control_id, server_id) WHERE revoked_at IS NULL;

CREATE TABLE control_references (
	id          INTEGER PRIMARY KEY,
	project_id  INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
	task_id     INTEGER NOT NULL,
	control_id  TEXT    NOT NULL CHECK (length(control_id) BETWEEN 1 AND 63),
	source      TEXT    NOT NULL CHECK (length(source) BETWEEN 1 AND 120),   -- benchmark name as printed
	edition     TEXT    NOT NULL CHECK (length(edition) BETWEEN 1 AND 40),   -- version as printed
	profile     TEXT    NOT NULL CHECK (length(profile) BETWEEN 1 AND 60),   -- e.g. "Level 1 - Server"
	reference   TEXT    NOT NULL CHECK (length(reference) BETWEEN 1 AND 40), -- recommendation id
	platform    TEXT    NOT NULL DEFAULT '' CHECK (length(platform) <= 60),  -- shown on matching servers only
	limitations TEXT    NOT NULL DEFAULT '' CHECK (length(limitations) <= 500),
	status      TEXT    NOT NULL DEFAULT 'unverified' CHECK (status IN ('unverified', 'reviewed')),
	review_note TEXT    NOT NULL DEFAULT '' CHECK (length(review_note) <= 500),
	reviewed_by INTEGER REFERENCES users (id),
	reviewed_at TEXT,
	CHECK ((status = 'reviewed') = (reviewed_by IS NOT NULL AND reviewed_at IS NOT NULL AND review_note <> '')),
	UNIQUE (task_id, control_id, source, edition, profile),
	FOREIGN KEY (project_id, task_id) REFERENCES tasks (project_id, id)
);
