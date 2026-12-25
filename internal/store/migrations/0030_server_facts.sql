---------------------------------------------------------------------------
-- 0030 Server facts: what is on each server
---------------------------------------------------------------------------

-- The allow-listed facts last read from the server with Ansible's setup
-- module, collected_at inside (docs/api-slice-8.md, "Server facts").
-- NULL: never read, or lost with the host key when the address changed.
ALTER TABLE servers ADD COLUMN facts_json TEXT CHECK (facts_json IS NULL OR json_valid(facts_json));
