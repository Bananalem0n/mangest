// ---------- v1.1: outbound webhooks ----------

export type WebhookKind = 'generic' | 'slack' | 'teams'

export type ProjectWebhook = {
  id: number
  project_id: number
  name: string
  kind: WebhookKind
  url_credential_id: number
  url_credential_name: string
  signing_credential_id: number | null
  signing_credential_name: string
  on_succeeded: boolean
  on_failed: boolean
  on_cancelled: boolean
  protected_only: boolean
  enabled: boolean
  last_sent_at: string | null
  last_status_code: number | null
  last_error: string
  created_by: number | null
  created_at: string
  updated_at: string
  /** The last 20 tries to send, newest first. */
  attempts: WebhookAttempt[]
}

export type WebhookAttempt = {
  at: string
  /** null for a test. */
  run_id: number | null
  delivery_id: string
  attempt: number
  status_code: number | null
  error: string
}

export type NewProjectWebhook = {
  name: string
  kind: WebhookKind
  url_credential_id: number
  signing_credential_id?: number | null
  on_succeeded?: boolean
  on_failed?: boolean
  on_cancelled?: boolean
  protected_only?: boolean
  enabled?: boolean
}

export type ProjectWebhookChange = {
  name?: string
  kind?: WebhookKind
  url_credential_id?: number
  signing_credential_id?: number | null
  on_succeeded?: boolean
  on_failed?: boolean
  on_cancelled?: boolean
  protected_only?: boolean
  enabled?: boolean
}
