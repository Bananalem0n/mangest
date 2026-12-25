---------------------------------------------------------------------------
-- 0014 Tags, and what people write about a playbook
---------------------------------------------------------------------------

-- A tag is a key and a value on one thing of a project, written in
-- mangest and never in a repository. ref_id is the server's, repository's
-- or task's id; for a playbook it is its repository's id and playbook is
-- its path, '' for every other kind. A key is one value per thing. Keys
-- starting with mangest are kept for mangest, as AWS keeps aws:.
CREATE TABLE tags (
	project_id INTEGER NOT NULL REFERENCES projects (id),
	kind       TEXT    NOT NULL CHECK (kind IN ('server', 'repository', 'task', 'playbook')),
	ref_id     INTEGER NOT NULL,
	playbook   TEXT    NOT NULL DEFAULT '',
	key        TEXT    NOT NULL CHECK (length(key) BETWEEN 1 AND 64 AND key NOT LIKE 'mangest%'),
	value      TEXT    NOT NULL DEFAULT '' CHECK (length(value) <= 128),
	PRIMARY KEY (project_id, kind, ref_id, playbook, key),
	CHECK ((kind = 'playbook') = (playbook <> ''))
) WITHOUT ROWID;
CREATE INDEX tags_by_key ON tags (project_id, kind, key, value);

-- A thing that is deleted takes its tags with it. Tasks are archived, not
-- deleted, and keep theirs.
CREATE TRIGGER servers_drop_tags AFTER DELETE ON servers BEGIN
	DELETE FROM tags WHERE kind = 'server' AND ref_id = OLD.id;
END;
CREATE TRIGGER repositories_drop_tags AFTER DELETE ON repositories BEGIN
	DELETE FROM tags WHERE kind IN ('repository', 'playbook') AND ref_id = OLD.id;
END;
CREATE TRIGGER tasks_drop_tags AFTER DELETE ON tasks BEGIN
	DELETE FROM tags WHERE kind = 'task' AND ref_id = OLD.id;
END;

-- What people wrote about a playbook: when to use it, what to watch out
-- for. The playbook file is never changed. A note outlives its playbook
-- leaving the repository, so it is there if the file comes back.
CREATE TABLE playbook_notes (
	repository_id INTEGER NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
	playbook      TEXT    NOT NULL CHECK (playbook <> ''),
	description   TEXT    NOT NULL CHECK (length(description) <= 2000),
	updated_by    INTEGER REFERENCES users (id),
	updated_at    TEXT    NOT NULL,
	PRIMARY KEY (repository_id, playbook)
) WITHOUT ROWID;
