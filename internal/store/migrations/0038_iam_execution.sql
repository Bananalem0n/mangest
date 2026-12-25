-- The highest revision is authoritative. NULL is an explicit disable event.
CREATE TABLE iam_execution_policy_history (
    project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    revision INTEGER NOT NULL CHECK (revision > 0),
    policy TEXT CHECK (policy IS NULL OR (typeof(policy) = 'text' AND length(CAST(policy AS BLOB)) BETWEEN 2 AND 32768 AND json_valid(policy) AND json_type(policy) = 'object')),
    actor INTEGER NOT NULL,
    created_at TEXT NOT NULL,
    PRIMARY KEY (project_id, revision)
) WITHOUT ROWID;
