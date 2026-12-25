-- Git repositories mangest has connected, read-only.
--
-- The id names the checkout folder, repos/<id> in the data folder, and runs
-- will refer to it. AUTOINCREMENT keeps a deleted repository's id from being
-- given to a new one, so neither a leftover folder nor a past run ever
-- points at a different repository.
-- url is stored as sent. mangest refuses a url that holds a password, so
-- no secret lands here. commit_hash is the full hash of the checkout's HEAD
-- after the last successful connect or sync, at synced_at.
CREATE TABLE repositories (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	name        TEXT    NOT NULL UNIQUE,
	url         TEXT    NOT NULL,
	branch      TEXT    NOT NULL,
	commit_hash TEXT    NOT NULL,
	synced_at   TEXT    NOT NULL,
	created_at  TEXT    NOT NULL
);
