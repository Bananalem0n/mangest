-- The review window of a subject that joined a schedule later
-- (docs/api-execution.md, section 23.2; follow-up of review finding 4).
--
-- request_change_mark: the last target_changes id when the request was
-- made. Unlike target_change_mark, an approval never overwrites it, so the
-- schedule's first request keeps the start of the window for a server,
-- followed file or credential that no independent approval named yet. For
-- a request from before, it is the last change strictly before its making:
-- times are in whole seconds, so a change in the same second counts as
-- after, and its changer stays left out.
ALTER TABLE run_approvals ADD COLUMN request_change_mark INTEGER;
UPDATE run_approvals SET request_change_mark = (SELECT COALESCE(max(tc.id), 0) FROM target_changes tc
	WHERE tc.at < run_approvals.created_at);
