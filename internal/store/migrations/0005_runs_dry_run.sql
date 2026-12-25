---------------------------------------------------------------------------
-- 0005 Runs say what a dry run really did, and whether changed lines are shown
---------------------------------------------------------------------------

-- ran_for_real_json lists the tasks of a dry run that switched dry-run mode
-- off and so ran for real. show_diff = 1 means Ansible was asked to print
-- the lines it changes in files, which can show a secret, so it is off
-- unless the starter asks.
ALTER TABLE runs ADD COLUMN ran_for_real_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE runs ADD COLUMN show_diff INTEGER NOT NULL DEFAULT 0 CHECK (show_diff IN (0, 1));
