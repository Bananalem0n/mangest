-- Per-member and per-group permission to run against protected environments.
ALTER TABLE project_members ADD COLUMN may_run_protected INTEGER NOT NULL DEFAULT 1 CHECK (may_run_protected IN (0, 1));
ALTER TABLE project_groups ADD COLUMN may_run_protected INTEGER NOT NULL DEFAULT 1 CHECK (may_run_protected IN (0, 1));
