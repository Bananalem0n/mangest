-- Add 'credential' field kind plus default credential reference to task_fields.
CREATE TABLE task_fields_new (
	task_id         INTEGER NOT NULL REFERENCES tasks (id) ON DELETE CASCADE,
	position        INTEGER NOT NULL,
	variable        TEXT    NOT NULL,
	label           TEXT    NOT NULL,
	kind            TEXT    NOT NULL CHECK (kind IN ('text', 'number', 'yes_no', 'choice', 'credential')),
	default_json    TEXT    NOT NULL DEFAULT 'null',
	choices_json    TEXT    NOT NULL DEFAULT '[]',
	help            TEXT    NOT NULL DEFAULT '',
	required        INTEGER NOT NULL DEFAULT 0 CHECK (required IN (0, 1)),
	credential_kind TEXT    NOT NULL DEFAULT ''
		CHECK (credential_kind IN ('', 'ssh_key', 'become_password', 'vault_password', 'git_ssh_key', 'git_token', 'secret')),
	credential_id   INTEGER REFERENCES credentials (id),
	PRIMARY KEY (task_id, position),
	UNIQUE (task_id, variable),
	CHECK (variable NOT LIKE 'ansible\_%' ESCAPE '\' AND variable NOT LIKE 'mangest\_%' ESCAPE '\'),
	CHECK ((kind = 'credential' AND credential_kind <> '') OR (kind <> 'credential' AND credential_kind = '' AND credential_id IS NULL))
) WITHOUT ROWID;

INSERT INTO task_fields_new (task_id, position, variable, label, kind, default_json, choices_json, help, required)
SELECT task_id, position, variable, label, kind, default_json, choices_json, help, required
FROM task_fields;
DROP TABLE task_fields;
ALTER TABLE task_fields_new RENAME TO task_fields;
