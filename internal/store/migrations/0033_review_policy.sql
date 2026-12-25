-- Review policy (docs/api-execution.md, section 19, proposed, stage S2).
--
-- review_by: who may approve a run in an environment that requires
-- approval. second_person is D12 as it was: never the asker or the saver
-- of the task version. self lets one person review their own request; such
-- an approval is recorded with independent = 0 and never stands in for a
-- second person's: it holds only while every environment it runs in still
-- says self.
ALTER TABLE environments   ADD COLUMN review_by TEXT NOT NULL DEFAULT 'second_person'
	CHECK (review_by IN ('second_person', 'self'));
ALTER TABLE run_approvals  ADD COLUMN independent INTEGER NOT NULL DEFAULT 1 CHECK (independent IN (0, 1));
-- 1 while a schedule's revision in force is its previous verified revision,
-- put back for one start after a newly approved revision failed before
-- Ansible was handed anything (section 13). Its outcome decides what comes
-- next: success keeps it in force, anything else holds the schedule.
ALTER TABLE task_schedules ADD COLUMN running_fallback INTEGER NOT NULL DEFAULT 0 CHECK (running_fallback IN (0, 1));
