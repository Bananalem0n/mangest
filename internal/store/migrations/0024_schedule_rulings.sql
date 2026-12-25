-- Schedules follow rulings Q3 and Q4 and read their cron in a time zone
-- (docs/api-slice-7.md, "Schedules"; findings F4, F5, F6, F14).
--
-- time_zone is an IANA name; a schedule made before this migration was
-- read in UTC and stays so. paused_reason is the plain sentence mangest
-- gives when it pauses a schedule whose maker may no longer start it, so
-- it is empty whenever the schedule is on. last_skip_at and
-- last_skip_reason are the last start that was skipped, such as one found
-- a period or more late after mangest was down.
ALTER TABLE task_schedules ADD COLUMN time_zone TEXT NOT NULL DEFAULT 'UTC' CHECK (time_zone <> '');
ALTER TABLE task_schedules ADD COLUMN paused_reason TEXT NOT NULL DEFAULT '' CHECK (paused_reason = '' OR enabled = 0);
ALTER TABLE task_schedules ADD COLUMN last_skip_at TEXT;
ALTER TABLE task_schedules ADD COLUMN last_skip_reason TEXT NOT NULL DEFAULT '';
