-- Outbound webhook notifications for finished runs. Webhook URLs (which
-- contain bearer tokens in Slack/Teams incoming webhooks) and optional
-- HMAC-SHA256 signing secrets are stored encrypted in credentials (kind
-- 'secret') so no webhook secret is ever kept in plaintext or returned by GET.
CREATE TABLE project_webhooks (
	id                    INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id            INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
	name                  TEXT    NOT NULL CHECK (name <> ''),
	kind                  TEXT    NOT NULL DEFAULT 'generic' CHECK (kind IN ('generic', 'slack', 'teams')),
	url_credential_id     INTEGER NOT NULL REFERENCES credentials (id),
	signing_credential_id INTEGER REFERENCES credentials (id),
	on_succeeded          INTEGER NOT NULL DEFAULT 0 CHECK (on_succeeded IN (0, 1)),
	on_failed             INTEGER NOT NULL DEFAULT 1 CHECK (on_failed IN (0, 1)),
	on_cancelled          INTEGER NOT NULL DEFAULT 1 CHECK (on_cancelled IN (0, 1)),
	protected_only        INTEGER NOT NULL DEFAULT 0 CHECK (protected_only IN (0, 1)),
	enabled               INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
	last_sent_at          TEXT,
	last_status_code      INTEGER,
	last_error            TEXT    NOT NULL DEFAULT '',
	created_by            INTEGER REFERENCES users (id),
	created_at            TEXT    NOT NULL,
	updated_at            TEXT    NOT NULL
);
CREATE INDEX project_webhooks_by_project ON project_webhooks (project_id, id);
