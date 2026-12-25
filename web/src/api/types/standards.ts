import type { CellEvidence } from './controls.ts'
import type { TaskPin } from './tasks.ts'

// ---------- standards (docs/api-slice-8.md, "Standards") ----------

export type StandardState = 'meets' | 'differs' | 'failed' | 'unreachable' | 'not_checked'

export type StandardTotals = { meets: number; differs: number; failed: number; unreachable: number; not_checked: number; stale: number }

export type Standard = {
  task_id: number
  name: string
  summary: string
  version: number
  changes_servers: boolean
  may_run: boolean
  pins: TaskPin[]
  server_ids: number[]
  totals: StandardTotals
}

export type StandardServer = {
  id: number
  name: string
  environment: { id: number; name: string; protected: boolean }
  totals: StandardTotals
}

export type StandardCell = {
  task_id: number
  server_id: number
  state: StandardState
  changes: number
  untested_steps: number
  run_id: number | null
  checked_at: string | null
  dry_run: boolean | null
  stale: boolean
  /** Absent or null: the task has no catalog of controls. */
  evidence?: CellEvidence | null
}

export type StandardsGrid = {
  stale_after_days: number
  standards: Standard[]
  servers: StandardServer[]
  cells: StandardCell[]
}
