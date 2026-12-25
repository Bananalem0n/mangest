---------------------------------------------------------------------------
-- 0009 Repositories belong to a project and remember a failed sync
---------------------------------------------------------------------------

-- writable = 0 is the rule for every repository until a project admin
-- changes it; writable_set_by and writable_set_at record who and when.
-- sync_error is the plain sentence, sync_detail is what git printed.
-- commit_hash and synced_at stay at the last good copy when a sync fails.
CREATE TABLE repositories_new (
	id              INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id      INTEGER NOT NULL REFERENCES projects (id),
	name            TEXT    NOT NULL,
	url             TEXT    NOT NULL,
	branch          TEXT    NOT NULL,
	commit_hash     TEXT    NOT NULL,
	synced_at       TEXT    NOT NULL,
	sync_status     TEXT    NOT NULL DEFAULT 'synced' CHECK (sync_status IN ('synced', 'sync_failed')),
	sync_error      TEXT    NOT NULL DEFAULT '',
	sync_detail     TEXT    NOT NULL DEFAULT '',
	sync_failed_at  TEXT,
	writable        INTEGER NOT NULL DEFAULT 0 CHECK (writable IN (0, 1)),
	writable_set_by INTEGER REFERENCES users (id),
	writable_set_at TEXT,
	created_by      INTEGER NOT NULL REFERENCES users (id),
	created_at      TEXT    NOT NULL,
	UNIQUE (project_id, name),
	UNIQUE (project_id, id)
);
INSERT INTO repositories_new (id, project_id, name, url, branch, commit_hash, synced_at, created_by, created_at)
SELECT id, 1, name, url, branch, commit_hash, synced_at, 1, created_at FROM repositories;
INSERT INTO sqlite_sequence (name, seq) SELECT 'repositories_new', 0
WHERE NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name = 'repositories_new');
UPDATE sqlite_sequence SET seq = max(seq, coalesce((SELECT seq FROM sqlite_sequence WHERE name = 'repositories'), 0))
WHERE name = 'repositories_new';
DROP TABLE repositories;
ALTER TABLE repositories_new RENAME TO repositories;
