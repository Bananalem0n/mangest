---------------------------------------------------------------------------
-- 0015 A task for each playbook, made on its own
---------------------------------------------------------------------------

-- When auto_tasks is on, mangest makes a plain task for each playbook of
-- the repository that has no task yet, archived ones included, when the
-- repository is connected or synced. On by default.
ALTER TABLE repositories ADD COLUMN auto_tasks INTEGER NOT NULL DEFAULT 1
	CHECK (auto_tasks IN (0, 1));
