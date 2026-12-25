-- What a review compared (docs/api-execution.md, 8.1 and 8.2, proposed,
-- stage S3).
--
-- impact_key: an internal fingerprint of the comparison the viewer was
-- shown (the changed paths and key names, the targets, the identities and
-- the unknowns; never a value). Approve works the comparison out again and
-- refuses with review_stale when it differs, so a person approves only what
-- they saw. It is never returned.
-- unknown_count: how many items of that comparison mangest could not
-- compare. Approve needs accept_unknown when it is above 0. A token issued
-- before this migration counts as having unknowns, so it fails closed.
ALTER TABLE approval_reviews ADD COLUMN impact_key TEXT NOT NULL DEFAULT '';
ALTER TABLE approval_reviews ADD COLUMN unknown_count INTEGER NOT NULL DEFAULT 1 CHECK (unknown_count >= 0);
