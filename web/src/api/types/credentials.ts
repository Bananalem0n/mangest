// ---------- slice 5: credentials, host keys, protected access (docs/api-slice-5.md) ----------

export type CredentialKind = 'ssh_key' | 'become_password' | 'vault_password' | 'git_ssh_key' | 'git_token' | 'secret'

export type CredentialUsedBy = {
  servers: number
  inventory_sources: number
  repositories: number
  task_fields: number
  webhooks?: number
}

export type Credential = {
  id: number
  project_id: number
  name: string
  kind: CredentialKind
  fingerprint: string
  created_by: number | null
  created_at: string
  updated_at: string
  used_by?: CredentialUsedBy
}

export type NewCredential = {
  name: string
  kind: CredentialKind
  value: string
}

export type CredentialChange = {
  name?: string
  value?: string
}
