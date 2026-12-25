---------------------------------------------------------------------------
-- 0031 Changed host keys: a confirmed key the server no longer sends
---------------------------------------------------------------------------

-- Ruling D14 (docs/api-slice-7.md, "A changed key"). host_key_changed_* is
-- the key a server sent instead of its confirmed one, and when mangest first
-- saw it: '' and NULL while it has not changed. host_key_kept_at is set when
-- an admin kept the old key after that, so its connection test may run
-- again. host_key_confirmed_at and host_key_confirmed_by say when and by whom
-- the confirmed key was confirmed: NULL for a key from before this migration
-- or confirmed by nobody mangest knows. The same columns on git_host_keys,
-- for a git host.
ALTER TABLE servers ADD COLUMN host_key_confirmed_at TEXT;
ALTER TABLE servers ADD COLUMN host_key_confirmed_by INTEGER REFERENCES users (id);
ALTER TABLE servers ADD COLUMN host_key_changed_type TEXT NOT NULL DEFAULT '';
ALTER TABLE servers ADD COLUMN host_key_changed_fingerprint TEXT NOT NULL DEFAULT ''
	CHECK (host_key_changed_fingerprint = '' OR host_key_changed_fingerprint LIKE 'SHA256:%');
ALTER TABLE servers ADD COLUMN host_key_changed_at TEXT;
ALTER TABLE servers ADD COLUMN host_key_kept_at TEXT;
ALTER TABLE git_host_keys ADD COLUMN confirmed_at TEXT;
ALTER TABLE git_host_keys ADD COLUMN confirmed_by INTEGER REFERENCES users (id);
ALTER TABLE git_host_keys ADD COLUMN changed_type TEXT NOT NULL DEFAULT '';
ALTER TABLE git_host_keys ADD COLUMN changed_fingerprint TEXT NOT NULL DEFAULT ''
	CHECK (changed_fingerprint = '' OR changed_fingerprint LIKE 'SHA256:%');
ALTER TABLE git_host_keys ADD COLUMN changed_at TEXT;
ALTER TABLE git_host_keys ADD COLUMN kept_at TEXT;
