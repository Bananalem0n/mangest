-- Each try to send a webhook, the last 20 per webhook (docs/api-slice-7.md,
-- "Tries"; finding F9). An attempt never holds the address or the signing
-- key: error is one plain sentence. run_id is NULL for a "send a test".
-- Attempts are not events in the trail.
CREATE TABLE webhook_attempts (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	webhook_id  INTEGER NOT NULL REFERENCES project_webhooks (id) ON DELETE CASCADE,
	at          TEXT    NOT NULL,
	run_id      INTEGER,
	delivery_id TEXT    NOT NULL,
	attempt     INTEGER NOT NULL CHECK (attempt >= 1),
	status_code INTEGER,
	error       TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX webhook_attempts_by_webhook ON webhook_attempts (webhook_id, id);
