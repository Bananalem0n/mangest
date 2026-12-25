import type { Run } from './runs.ts'
import type { CredentialKind } from './credentials.ts'

// ---------- slice 3: tasks, versions, tags (docs/api-slice-3.md) ----------

export type FieldKind = 'text' | 'number' | 'yes_no' | 'choice' | 'credential'

export type TaskField = {
  variable: string
  label: string
  kind: FieldKind
  default: string | number | boolean | null
  choices: (string | number)[]
  help: string
  required: boolean
  credential_kind?: CredentialKind
  credential_id?: number | null
}

export type Task = {
  id: number
  project_id: number
  repository_id: number
  playbook: string
  slug: string
  name: string
  summary: string
  guidance: string
  changes_servers: boolean
  timeout_seconds: number
  fields: TaskField[]
  origin: 'app' | 'file'
  source_path: string
  source_error: string
  version: number
  playbook_status: 'present' | 'missing' | 'unreadable'
  playbook_hosts: string[]
  run_access: 'operators' | 'groups'
  groups: { id: number; name: string }[]
  pins?: TaskPin[]
  pinned_server_ids?: number[]
  /** docs/api-slice-8.md, "The task object". */
  standard?: boolean
  may_run: boolean
  updated_at: string
  archived_at: string | null
  /** Task list only: null means never run; older responses omit history. */
  last_run?: { status: string; started_at: string } | null
}

/** The definition a version holds, and the fields an edit may send. */
export type TaskDefinition = Pick<Task, 'playbook' | 'name' | 'summary' | 'guidance' | 'changes_servers' | 'timeout_seconds' | 'fields'>

export type TaskVersion = {
  version: number
  note: string
  source_commit: string
  saved_by_user_id: number | null
  saved_by: string
  saved_at: string
}

export type TaskVersionDetail = TaskVersion & {
  definition: TaskDefinition
  changes: Record<string, [unknown, unknown]>
}

export type Tag = { key: string; value: string }

export type TagEntry = Tag & { kind: 'server' | 'repository' | 'task' | 'playbook'; id: number; playbook: string }

export type Playbook = { path: string; plays: { name: string; hosts: string }[] }

export type RepoScan = { commit: string; playbooks: Playbook[] }

/** A run as GET …/runs lists it, with the slice-3 task fields. */
export type TaskRun = Run & {
  task_id: number | null
  task_name?: string | null
  task_version: number | null
  started_by: string
  finished_at: string | null
  /** Whether the caller may read the run's output and files (docs/api-workspace.md, "Run results"). */
  may_see_results?: boolean
}

/** What people wrote about a playbook (docs/api-slice-3.md, "Playbook notes"). */
export type PlaybookNote = {
  repository_id: number
  playbook: string
  description: string
  tags: Tag[]
  updated_by_user_id: number | null
  updated_by: string
  updated_at: string | null
}

export type TaskPin = {
  environment_id: number
  environment_name?: string
  group_name: string
}

export type PlaybookDraft = {
  playbook: string
  commit: string
  name: string
  fields: TaskField[]
  notes: string[]
}

/** One task in the person's own favorites (docs/api-workspace.md). */
export type Favorite = { task_id: number; name: string; changes_servers: boolean; position: number }

/** A task the Overview offers beside the favorites, when the server sends any. */
export type FavoriteSuggestion = { id: number; name: string }
