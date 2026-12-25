/** A person as a run's evidence names them when the run was recorded (docs/api-execution.md, 21). */
export type EvidenceActor = { user_id: number; name: string }
/** A credential a run used: its name and value version, never its value. */
export type EvidenceCredential = { id: number; name: string; kind: string; value_version: number }

export type EvidenceServer = {
  id: number
  name: string
  environment: string
  protected: boolean
  connection: string
  address: string
  port: number
  user: string
  key_file: 'set' | 'not set'
  become: boolean
  groups: string[]
  from_file: string | null
  ssh_credential: EvidenceCredential | null
  become_credential: EvidenceCredential | null
  host_key: { state: string; fingerprint: string } | null
}

export type RunManifest = {
  v: number
  mangest_version: string
  trigger: { kind: 'person' | 'approval' | 'schedule'; by: EvidenceActor | null; schedule: { id: number; name: string } | null }
  runs_as: EvidenceActor
  approval: {
    id: number
    kind: 'run' | 'schedule'
    role: 'request' | 'candidate'
    requested_by: EvidenceActor
    requested_at: string
    approved_by: EvidenceActor | null
    approved_at: string | null
    independent: boolean
    fallback: { instead_of_approval_id: number; after_run_id: number | null; note: string } | null
  } | null
  revision: {
    bound: boolean
    source: 'approved_snapshot' | 'synced_checkout' | 'last_commit'
    repository_id: number
    commit: string
    playbook: string
    task: { id: number; name: string; version: number } | null
    revision_role: 'approved' | 'candidate' | 'fallback' | null
    inventory: { path: string; repository_id: number; commit: string } | null
  }
  inputs: {
    values: { name: string; credential: EvidenceCredential | null }[]
    dry_run: boolean
    show_diff: boolean
    tags: string[]
    skip_tags: string[]
    timeout_seconds: number
    confirmed_protected: boolean
  }
  servers: EvidenceServer[]
}

export type RunExecution = {
  v: number
  at: string
  versions: { ansible_core: string; python: string; jinja: string }
  config: 'repository' | 'none'
  inventory: 'mangest' | 'followed_file'
  environment_passed: string[]
  settings_by_mangest: string[]
  isolation: {
    mode?: 'required' | 'auto' | 'off' | string
    sandbox: string
    os_user: string
    uid?: number
    network: string
    unit?: string
    invocation_id?: string
    template_sha256?: string
    properties?: Record<string, string>
    note: string
    detail: string
  }
}

/** GET …/runs/{id}/evidence: who started a run, from what, and what reached Ansible. */
export type RunEvidence = {
  run_id: number
  recorded: boolean
  manifest: RunManifest | null
  execution: RunExecution | null
  handed_at: string | null
  limits: { not_recorded: string[]; reproducible: 'partial'; reproduction: string; isolation: string; note: string }
}
