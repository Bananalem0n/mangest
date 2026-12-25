import type { RunDetail } from './runs.ts'

// ---------- v1.1: two-person run approvals ----------

export type RunApprovalStatus = 'pending' | 'approved' | 'rejected' | 'cancelled' | 'expired' | 'revoked'

export type RunApproval = {
  id: number
  project_id: number
  kind: 'run' | 'schedule'
  task_id: number
  task_name: string
  task_version: number | null
  current_task_version: number
  schedule_id: number | null
  schedule_name: string
  dry_run: boolean
  expires_at: string
  /** Whether the person asking could approve it now. */
  may_decide: boolean
  server_ids: number[]
  server_names: string[]
  values: Record<string, unknown>
  show_diff: boolean
  use_last_commit: boolean
  /** The commit mangest had when the request was made; nothing is pinned to it (D9). */
  commit: string
  status: RunApprovalStatus
  requested_by: number
  requester_name: string
  decided_by: number | null
  decider_name: string
  note: string
  run_id: number | null
  created_at: string
  decided_at: string | null
  /** docs/api-execution.md, 9 and 19 (proposed). Optional while older servers answer without them. */
  role?: 'request' | 'candidate'
  /** false for an approval its asker gave as a self-review: never a second person's. */
  independent?: boolean
  revoked_by?: number | null
  revoker_name?: string
  revoked_at?: string | null
  revoke_note?: string
  /** How many people could approve a pending request now; null once decided. */
  eligible_approvers?: number | null
}

export type ApprovedRunOut = {
  approval: RunApproval
  run: RunDetail
}

/** One path that differs between the approved revision and the request (docs/api-execution.md, 8.1, stage S3). Key names only, never a value. */
export type ReviewFile = {
  path: string
  change: 'added' | 'removed' | 'modified'
  class: 'code' | 'variables' | 'config' | 'inventory' | 'task_file' | 'documentation' | 'other'
  /** How the task's playbook reaches it. not_traced never means unused. */
  reach: 'playbook' | 'traced' | 'implicit' | 'not_traced'
  keys?: { added: string[]; removed: string[]; changed: string[]; hidden?: number }
  encrypted?: boolean
  link?: boolean
}

export type ReviewSection = {
  kind: 'task' | 'values' | 'code' | 'variables' | 'config' | 'inventory' | 'task_file' | 'documentation' | 'other'
  title: string
  files: ReviewFile[]
  rows: { what: string; baseline: string; candidate: string }[]
}

export type ReviewTargetField = { field: string; baseline?: string; candidate: string; actual: string; changed?: boolean }

export type ReviewTarget = { server_id: number; name: string; provenance: string; flags: string[]; fields: ReviewTargetField[] }

/**
 * GET …/approvals/{id}/review (docs/api-execution.md, 8.1). Never a value of a credential or a variable, a key file path or a digest. Fields of stage
 * S3 are optional while an older server answers without them.
 */
export type ApprovalReview = {
  review_token: string
  expires_at: string
  as_of_sync: { commit: string; synced_at: string | null; complete: boolean }
  /** The approved revision in force, or with none in force the schedule's last approval (in_force false). */
  baseline: { approval_id: number; commit: string; task_version: number | null; in_force?: boolean } | null
  candidate: {
    approval_id: number
    commit: string
    task_version: number | null
    role?: string
    /** As Git records it; not checked by mangest. */
    author_from_git?: { name: string; note: string }
  }
  actual: { commit: string; binding_matches_candidate: boolean }
  comparison?: { compared: boolean; why_not: string; summary: string; labels: string[]; label_note: string }
  targets: ReviewTarget[]
  identity: { server_id: number; credential: string; role: string; since_baseline?: string; since_request?: string }[]
  sections: ReviewSection[]
  dependencies?: { complete: boolean; files: string[]; more: number; notes: string[] }
  newer_commits?: { commit: string; synced_at: string | null; complete: boolean; message: string } | null
  unknown: { what: string; why: string }[]
  not_bound: string
  not_evaluated: string
  not_undone?: string
  decision: { may_approve: boolean; self_review: boolean }
}

/** GET …/review-queue (docs/api-execution.md, 8.4): requests, candidates and held schedules; server names only for who may see them. */
export type ReviewQueueItem = {
  kind: 'request' | 'candidate' | 'held_schedule'
  schedule_id: number | null
  approval_id: number | null
  task_id: number
  task_name: string
  reason: string
  message: string
  since: string | null
  may_see_details: boolean
  eligible_approvers: number | null
  summary: string
  servers: string[]
}

/** POST …/approvals/{id}/revoke: runs already handed to Ansible are listed, never stopped. */
export type RevokeOut = {
  approval: RunApproval
  started_runs: { run_id: number; status: string }[]
}
