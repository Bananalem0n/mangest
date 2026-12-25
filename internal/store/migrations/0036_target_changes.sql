-- Who changed what a schedule runs on (docs/api-execution.md, section 23,
-- proposed; review finding 4).
--
-- One row per change of a server, a followed file's settings or a
-- credential's value, written in the same transaction as the change and its
-- audit event. A schedule's request is not approved independently by anyone
-- who changed one of the request's servers, followed files or credentials
-- after the schedule's last independent approval.
--
-- changed_by: the person who caused the change: the one who made it, or the
-- one whose call made mangest write it (a followed file read again after
-- their sync, its settings given to its servers). NULL when no person
-- caused it: mangest on its own (a sync by a Git webhook or a schedule), or
-- a change from before this migration that mangest made by itself.
-- changed_by_name: their display name then, or mangest.
-- via: person when changed_by made the change, mangest when mangest wrote
-- it. The audit event keeps its own actor: mangest stays mangest there.
-- audit_event_id: the change's event. No foreign keys: like the trail, the
-- record outlives what it describes. Never a value, a key or a token.
CREATE TABLE target_changes (
	id              INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id      INTEGER NOT NULL,
	at              TEXT    NOT NULL,
	changed_by      INTEGER,
	changed_by_name TEXT    NOT NULL,
	via             TEXT    NOT NULL CHECK (via IN ('person', 'mangest')),
	action          TEXT    NOT NULL,
	subject_type    TEXT    NOT NULL CHECK (subject_type IN ('server', 'inventory_source', 'credential')),
	subject_id      INTEGER NOT NULL,
	audit_event_id  INTEGER,
	CHECK (via = 'mangest' OR changed_by IS NOT NULL)
);
CREATE INDEX target_changes_by_subject ON target_changes (project_id, subject_type, subject_id, id);

-- The changes the trail already holds. A write mangest made for a person
-- before this migration names no person: who caused it is not known.
INSERT INTO target_changes (project_id, at, changed_by, changed_by_name, via, action, subject_type, subject_id, audit_event_id)
SELECT project_id, at, actor_user_id, actor_name, CASE WHEN actor_user_id IS NULL THEN 'mangest' ELSE 'person' END,
	action, subject_type, subject_id, id
FROM audit_events
WHERE project_id IS NOT NULL AND (
	(subject_type = 'server' AND action IN ('server.added', 'server.updated', 'server.removed', 'server.left_inventory',
		'server.host_key_trusted', 'server.host_key_invalidated'))
	OR (subject_type = 'inventory_source' AND action IN ('inventory_source.followed', 'inventory_source.updated', 'inventory_source.unfollowed'))
	OR (subject_type = 'credential' AND (action = 'credential.deleted'
		OR (action = 'credential.updated' AND json_extract(changes_json, '$.rotated') IS NOT NULL))))
ORDER BY id;

-- target_change_mark: the last target_changes id when the request was made,
-- then, once it is approved, when it was approved. A schedule's review
-- window starts after the mark of its last independent approval, or, with
-- none, of its first request. For a request from before, the mark is the
-- last change strictly before its decision (or its making): times are in
-- whole seconds, so a change in the same second counts as after, and its
-- changer stays left out.
ALTER TABLE run_approvals ADD COLUMN target_change_mark INTEGER;
UPDATE run_approvals SET target_change_mark = (SELECT COALESCE(max(tc.id), 0) FROM target_changes tc
	WHERE tc.at < CASE WHEN run_approvals.status IN ('approved', 'revoked') AND run_approvals.decided_at IS NOT NULL
		THEN run_approvals.decided_at ELSE run_approvals.created_at END);
