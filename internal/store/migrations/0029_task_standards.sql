---------------------------------------------------------------------------
-- 0029 Standards: tasks servers should always meet
---------------------------------------------------------------------------

-- A task an admin marked as a standard (docs/api-slice-8.md, "Standards").
-- Kept beside the task, not in its version, so marking one needs no new
-- approval. Whether a server meets it is read from runs: no result is kept.
CREATE TABLE task_standards (
	task_id   INTEGER PRIMARY KEY REFERENCES tasks (id) ON DELETE CASCADE,
	marked_by INTEGER REFERENCES users (id),  -- NULL: marked by mangest
	marked_at TEXT    NOT NULL
);
