-- The repository's git host key, ruling D13 (docs/api-slice-7.md, "Host
-- keys", "The repository's git host"). One row per address and port the
-- project's repositories reach by ssh. trusted is 1 when an admin confirmed
-- the key, whose line is then in <data>/projects/<id>/known_hosts.d/git; 0
-- when mangest had it from before D13 and nobody confirmed it. A repository
-- marked host_key_upgrade was there before this migration, for mangest's
-- next start to look at once in the old project-wide known_hosts file.
CREATE TABLE git_host_keys (
	project_id  INTEGER NOT NULL REFERENCES projects (id),
	address     TEXT    NOT NULL CHECK (address <> ''),
	port        INTEGER NOT NULL CHECK (port BETWEEN 1 AND 65535),
	trusted     INTEGER NOT NULL CHECK (trusted IN (0, 1)),
	key_type    TEXT    NOT NULL CHECK (key_type <> ''),
	fingerprint TEXT    NOT NULL CHECK (fingerprint LIKE 'SHA256:%'),
	PRIMARY KEY (project_id, address, port)
);
ALTER TABLE repositories ADD COLUMN host_key_upgrade INTEGER NOT NULL DEFAULT 0 CHECK (host_key_upgrade IN (0, 1));
UPDATE repositories SET host_key_upgrade = 1;
