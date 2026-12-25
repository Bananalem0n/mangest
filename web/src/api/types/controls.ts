// ---------- control evidence (docs/api-slice-9.md) ----------

export type EvidenceStatus = 'accepted' | 'missing' | 'rejected' | 'none'

export type ControlCounts = {
  not_met: number
  accepted: number
  check_failed: number
  unknown: number
  not_reported: number
  not_applicable: number
  met: number
}

/** A cell's evidence; absent or null when the task has no catalog. */
export type CellEvidence = { status: EvidenceStatus; current: boolean; counts: ControlCounts }

export type ControlsReport = {
  status: EvidenceStatus
  /** The server's plain sentence when status is missing or rejected, else ''. */
  message: string
  run_id: number | null
  task_version: number | null
  commit_hash: string
  observed_at: string | null
  current: boolean
  /** The latest run left no valid report and this is the previous valid one. */
  earlier: boolean
}

export type ControlOutcome = 'met' | 'not_met' | 'not_applicable' | 'unknown' | 'check_failed'

export type ControlShown = 'meets' | 'not_met' | 'accepted_exception' | 'not_applicable' | 'not_judged' | 'check_failed' | 'not_reported'

export type ControlException = {
  id: number
  control_id: string
  server_id: number
  reason: string
  owner: { id: number; name: string }
  expires_at: string
  created_at: string
  created_by: { id: number; name: string }
  revoked_at?: string | null
  revoked_by?: { id: number; name: string } | null
  state: 'active' | 'expired' | 'revoked'
}

export type ControlExceptionsReply = { exceptions: ControlException[] }

export type ControlReference = {
  source: string
  edition: string
  profile: string
  reference: string
  status: 'unverified' | 'reviewed'
  limitations: string
}

export type Control = {
  id: string
  title: string
  outcome: ControlOutcome | null
  shown: ControlShown
  observed: string
  expected: string
  exception: ControlException | null
  references: ControlReference[]
}

export type ControlsReply = { report: ControlsReport; controls: Control[] }

export type NewControlException = { control_id: string; server_id: number; reason: string; owner_user_id: number; expires_at: string }
