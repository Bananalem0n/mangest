-- Project-scoped encrypted credentials. Secrets are sealed with AES-256-GCM
-- using the process master key and never stored in plaintext.
CREATE TABLE credentials (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id  INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
	name        TEXT    NOT NULL,
	kind        TEXT    NOT NULL CHECK (kind IN ('ssh_key', 'become_password', 'vault_password', 'git_ssh_key', 'git_token', 'secret')),
	ciphertext  BLOB    NOT NULL,
	nonce       BLOB    NOT NULL,
	fingerprint TEXT    NOT NULL DEFAULT '',
	created_by  INTEGER REFERENCES users (id),
	created_at  TEXT    NOT NULL,
	updated_at  TEXT    NOT NULL,
	UNIQUE (project_id, name)
);
CREATE INDEX credentials_by_project ON credentials (project_id, name, id);

-- Extend audit_events subject_type to include 'credential'.
CREATE TABLE audit_events_new (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	at            TEXT    NOT NULL,
	project_id    INTEGER,
	actor_user_id INTEGER,
	actor_name    TEXT    NOT NULL,
	action        TEXT    NOT NULL,
	subject_type  TEXT    NOT NULL
		CHECK (subject_type IN ('user', 'group', 'project', 'member', 'environment', 'repository', 'file', 'inventory_source', 'server', 'task', 'credential')),
	subject_id    INTEGER NOT NULL,
	subject_name  TEXT    NOT NULL,
	changes_json  TEXT    NOT NULL DEFAULT '{}'
);
INSERT INTO audit_events_new (id, at, project_id, actor_user_id, actor_name, action, subject_type, subject_id, subject_name, changes_json)
SELECT id, at, project_id, actor_user_id, actor_name, action, subject_type, subject_id, subject_name, changes_json
FROM audit_events;
INSERT INTO sqlite_sequence (name, seq) SELECT 'audit_events_new', 0
WHERE NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name = 'audit_events_new');
UPDATE sqlite_sequence SET seq = max(seq, coalesce((SELECT seq FROM sqlite_sequence WHERE name = 'audit_events'), 0))
WHERE name = 'audit_events_new';
DROP TABLE audit_events;
ALTER TABLE audit_events_new RENAME TO audit_events;
CREATE INDEX audit_events_by_project ON audit_events (project_id, id);
CREATE INDEX audit_events_by_subject ON audit_events (subject_type, subject_id, id);

-- Credential references and host key trust state on servers, inventory sources, and repositories.
ALTER TABLE servers ADD COLUMN ssh_credential_id INTEGER REFERENCES credentials (id);
ALTER TABLE servers ADD COLUMN become_credential_id INTEGER REFERENCES credentials (id);
ALTER TABLE servers ADD COLUMN host_key_trusted INTEGER NOT NULL DEFAULT 0 CHECK (host_key_trusted IN (0, 1));
ALTER TABLE servers ADD COLUMN host_key_fingerprint TEXT NOT NULL DEFAULT '';

ALTER TABLE inventory_sources ADD COLUMN ssh_credential_id INTEGER REFERENCES credentials (id);
ALTER TABLE inventory_sources ADD COLUMN become_credential_id INTEGER REFERENCES credentials (id);

ALTER TABLE repositories ADD COLUMN auth_credential_id INTEGER REFERENCES credentials (id);
