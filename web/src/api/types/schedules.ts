// ---------- v1.1: recurring schedules ----------

export type TaskSchedule = {
  id: number
  project_id: number
  task_id: number
  task_name: string
  name: string
  cron_expr: string
  server_ids: number[]
  values: Record<string, unknown>
  dry_run: boolean
  show_diff: boolean
  use_last_commit: boolean
  enabled: boolean
  next_run_at: string | null
  last_run_at: string | null
  last_run_id: number | null
  last_error: string
  created_by: number | null
  created_at: string
  updated_at: string
  /** An IANA zone; the cron is read in it. */
  time_zone: string
  /** The next three starts, in UTC. Empty while off or waiting for approval. */
  next_runs: string[]
  /** Why mangest paused it; empty unless mangest did. */
  paused_reason: string
  last_skip_at: string | null
  last_skip_reason: string
  run_as_user_id: number | null
  run_as_name: string
  approval: ScheduleApproval
  /** docs/api-execution.md, section 9 (proposed). Optional while older servers answer without them. */
  hold_reason?: string
  hold_message?: string
  newer_content?: boolean
  revision?: ScheduleRevision
}

export type ScheduleRevisionRef = {
  approval_id: number
  status?: string
  commit: string
  task_version: number | null
  verified?: boolean
  /** false when the revision in force was approved as a self-review. */
  independent?: boolean
}

export type ScheduleRevision = {
  in_force: ScheduleRevisionRef | null
  candidate: ScheduleRevisionRef | null
  fallback: ScheduleRevisionRef | null
  /** true for the one start of the previous revision after a newly approved one failed before Ansible started. */
  running_fallback?: boolean
  note?: string
}

/** held: the schedule does not start until a person acts (docs/api-execution.md). */
export type ScheduleApprovalStatus = 'not_needed' | 'pending' | 'approved' | 'rejected' | 'expired' | 'held'

export type ScheduleApproval = {
  status: ScheduleApprovalStatus
  approval_id: number | null
  task_version: number | null
  decided_by: number | null
  decider_name: string | null
  decided_at: string | null
}

export type NewTaskSchedule = {
  name: string
  cron_expr: string
  time_zone?: string
  server_ids: number[]
  values?: Record<string, unknown>
  dry_run?: boolean
  show_diff?: boolean
  use_last_commit?: boolean
  enabled?: boolean
}

export type TaskScheduleChange = {
  name?: string
  cron_expr?: string
  time_zone?: string
  server_ids?: number[]
  values?: Record<string, unknown>
  dry_run?: boolean
  show_diff?: boolean
  use_last_commit?: boolean
  enabled?: boolean
}
