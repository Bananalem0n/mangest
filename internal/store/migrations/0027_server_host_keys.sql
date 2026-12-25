-- Host keys, ruling D13 (docs/api-slice-7.md, "Host keys"). A confirmed key
-- belongs to one address and port: host_key_address and host_key_port are
-- what it was confirmed for, and a server whose present ones differ is not
-- confirmed. host_key_type is the key's type, for a confirmed key or one
-- seen before D13. host_key_upgrade marks the ssh servers that were there
-- before this migration, for mangest's next start to look at once in the
-- old project-wide known_hosts file.
ALTER TABLE servers ADD COLUMN host_key_type TEXT NOT NULL DEFAULT '';
ALTER TABLE servers ADD COLUMN host_key_address TEXT NOT NULL DEFAULT '';
ALTER TABLE servers ADD COLUMN host_key_port INTEGER NOT NULL DEFAULT 0;
ALTER TABLE servers ADD COLUMN host_key_upgrade INTEGER NOT NULL DEFAULT 0 CHECK (host_key_upgrade IN (0, 1));
UPDATE servers SET host_key_upgrade = 1 WHERE connection = 'ssh';
