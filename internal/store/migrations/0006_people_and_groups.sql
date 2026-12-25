---------------------------------------------------------------------------
-- 0006 People, groups and sign-in
---------------------------------------------------------------------------

-- password_hash is an argon2id hash, never the password. '' means this
-- person cannot sign in with a password yet. is_owner marks the people who
-- may create projects and accounts.
CREATE TABLE users (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	email         TEXT    NOT NULL UNIQUE,
	display_name  TEXT    NOT NULL,
	password_hash TEXT    NOT NULL DEFAULT '',
	is_owner      INTEGER NOT NULL DEFAULT 0 CHECK (is_owner IN (0, 1)),
	created_at    TEXT    NOT NULL,
	disabled_at   TEXT
);

-- token_hash is the SHA-256 of the session cookie. The cookie itself is
-- never stored, so a copy of the database cannot be used to sign in.
CREATE TABLE sessions (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id      INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
	token_hash   TEXT    NOT NULL UNIQUE,
	created_at   TEXT    NOT NULL,
	last_seen_at TEXT    NOT NULL,
	expires_at   TEXT    NOT NULL
);
CREATE INDEX sessions_by_user ON sessions (user_id);

-- A group is a named set of people (field technicians, the database team).
-- A project or a task is handed to a group once, not to each person.
-- An owner keeps the shared groups, which any project may use. A project
-- can also have groups of its own (project_id, added in 0007), kept by that
-- project's admins when the owner has allowed it.
CREATE TABLE user_groups (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	slug        TEXT    NOT NULL UNIQUE,
	name        TEXT    NOT NULL,
	description TEXT    NOT NULL DEFAULT '',
	created_by  INTEGER NOT NULL REFERENCES users (id),
	created_at  TEXT    NOT NULL
);

CREATE TABLE user_group_members (
	group_id INTEGER NOT NULL REFERENCES user_groups (id) ON DELETE CASCADE,
	user_id  INTEGER NOT NULL REFERENCES users (id),
	added_by INTEGER NOT NULL REFERENCES users (id),
	added_at TEXT    NOT NULL,
	PRIMARY KEY (group_id, user_id)
) WITHOUT ROWID;
CREATE INDEX user_group_members_by_user ON user_group_members (user_id);

-- Slice 1 recorded every run as started by "admin". That name becomes the
-- first account, so old runs still point at a person.
INSERT INTO users (id, email, display_name, is_owner, created_at)
VALUES (1, 'admin@localhost', 'admin', 1, strftime('%Y-%m-%dT%H:%M:%SZ', 'now'));
