-- The commit mangest had for the task's repository when a request was made
-- (ruling D9 of 2026-12-12, docs/api-slice-7.md, "What the approver
-- approves"). It is shown to the approver and pins nothing: playbook
-- content is governed by the git host. '' for a request made before.
ALTER TABLE run_approvals ADD COLUMN commit_hash TEXT NOT NULL DEFAULT '';
