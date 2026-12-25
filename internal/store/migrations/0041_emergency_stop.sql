----------------------------------------------------------------------------
-- 0041 Emergency stop
----------------------------------------------------------------------------
-- A project's emergency stop (docs/api-emergency-stop.md):
-- set while emergency_stop_at is not NULL, and
-- then no run of the project starts. One current state per project, so
-- columns and not a table; its history is in audit_events. The revision goes
-- up on every engage and release, so a release names the stop it saw.
ALTER TABLE projects ADD COLUMN emergency_stop_at TEXT;
ALTER TABLE projects ADD COLUMN emergency_stop_by INTEGER REFERENCES users (id);
ALTER TABLE projects ADD COLUMN emergency_stop_reason TEXT NOT NULL DEFAULT '' CHECK (length(emergency_stop_reason) <= 500);
ALTER TABLE projects ADD COLUMN emergency_stop_revision INTEGER NOT NULL DEFAULT 0 CHECK (emergency_stop_revision >= 0);
