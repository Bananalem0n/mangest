import type { Role, User } from './projects.ts'

// ---------- people and groups (docs/api-slice-2.md, "People and groups") ----------

export type GroupRef = { id: number; slug: string; name: string; role: Role }

export type Group = {
  id: number
  project_id: number | null
  slug: string
  name: string
  description: string
  member_count: number
  members?: User[]
  projects?: { id: number; slug: string; name: string; role: Role }[]
  created_at: string
}

export type AccessPerson = {
  user: User
  role: Role
  own_role: Role | null
  may_run_protected?: boolean
  groups: { id: number; name: string; role: Role; may_run_protected?: boolean }[]
}

export type ProjectAccess = { people: AccessPerson[]; groups: (Group & { role: Role; may_run_protected?: boolean })[] }

// ---------- slice 4: auth, history, repositories, projects (docs/api-slice-4.md) ----------

export type AuthStatus = {
  auth_enabled: boolean
  needs_setup: boolean
  setup_token_required: boolean
  authenticated: boolean
  remote_enabled: boolean
}

export type Health = {
  status: 'ok' | 'degraded' | string
  version: string
  git_version: string | null
  ansible_version: string | null
  ansible_playbook_present?: boolean
  stuck_runs: number[]
}

export type AuditEvent = {
  id: number
  at: string
  actor: string
  actor_user_id: number | null
  action: string
  subject_type: string
  subject_id: number
  subject_name: string
  changes: Record<string, [unknown, unknown]>
}
