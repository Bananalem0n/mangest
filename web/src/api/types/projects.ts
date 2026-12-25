// The objects of docs/api-slice-2.md that the page reads. Only the fields
// the page uses are named; the API may send more.

export type Role = 'admin' | 'operator' | 'viewer'

export type User = {
  id: number
  email: string
  display_name: string
  is_owner: boolean
  disabled: boolean
  created_at: string
}

/** A project as GET /api/me lists it. */
export type ProjectRef = {
  id: number
  slug: string
  name: string
  role: Role
}

/** A project as GET /api/projects and GET /api/projects/{id} answer it. */
export type EmergencyStop = {
  engaged_at: string
  engaged_by: number | null
  engaged_by_name: string
  reason: string
  revision: number
}

export type Project = ProjectRef & {
  description: string
  admins_manage_groups: boolean
  created_at: string
  emergency_stop?: EmergencyStop | null
  emergency_stop_revision?: number
}

export type ExecutionPolicyState = {
  revision: number
  policy: Record<string, unknown> | null
}

export type Me = {
  user: User
  projects: ProjectRef[]
}

export type Environment = {
  id: number
  name: string
  protected: boolean
  require_approval?: boolean
  position?: number
  /** docs/api-execution.md, 8.7 and 19 (proposed): only where require_approval is on. */
  while_review_pending?: 'continue' | 'suspend'
  review_by?: 'second_person' | 'self'
  policy_version?: number
}

export type NewProject = {
  name: string
  slug?: string
  description: string
}

export type NewEnvironment = {
  name: string
  protected: boolean
  require_approval?: boolean
}

export type EnvironmentChange = {
  name?: string
  protected?: boolean
  require_approval?: boolean
  /** Accepted only with require_approval on (else 422). */
  while_review_pending?: 'continue' | 'suspend'
  review_by?: 'second_person' | 'self'
}
