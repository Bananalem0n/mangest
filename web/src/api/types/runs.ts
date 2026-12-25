export type RunResult = { server_id: number; server_name: string; status: string }

export type Run = {
  id: number
  playbook: string
  /** The task's name, null for a custom run (docs/api-slice-3.md). */
  task_name?: string | null
  status: string
  dry_run: boolean
  started_at: string
  results: RunResult[]
}

// ---------- slice 3: running (docs/api.md "Runs", docs/api-slice-3.md "Run a task") ----------

export type RunCounts = { ok: number; changed: number; unreachable: number; failed: number; skipped: number; rescued: number; ignored: number }

export type RunDetail = {
  id: number
  repository_id: number
  playbook: string
  server_ids: number[]
  arguments: Record<string, unknown>
  dry_run: boolean
  show_diff: boolean
  tags: string[]
  skip_tags: string[]
  timeout_seconds: number
  status: 'running' | 'succeeded' | 'failed' | 'cancelled' | 'timed_out'
  reason: string | null
  message: string
  notes: string[]
  commit: string
  used_last_commit: boolean
  started_by: string
  started_by_user_id: number | null
  started_at: string
  finished_at: string | null
  confirmed_protected: boolean
  task_id: number | null
  task_name: string
  task_version: number | null
  results: { server_id: number; server_name: string; environment: string; address: string; status: string; counts: RunCounts }[]
  /** Whether the caller may read the run's output and files (docs/api-workspace.md, "Run results"). Only the run list and the single run carry it. */
  may_see_results?: boolean
}

export type RecentRun = {
  run_id: number
  started_at: string
  dry_run: boolean
  show_diff: boolean
  server_ids: number[]
  values: Record<string, unknown>
  dropped_servers: { id: number; name: string }[]
  dropped_values: string[]
}

/** A person's own named filling of one task's run form, answered as a recent run is (docs/api-workspace.md, "Run presets"). */
export type Preset = Omit<RecentRun, 'run_id' | 'started_at'> & { id: number; name: string; updated_at: string }

/** What a preset saves: never the tick, use_last_commit or a credential. */
export type PresetBody = { name: string; server_ids: number[]; values: Record<string, unknown>; dry_run: boolean; show_diff: boolean }

export type Targets = {
  playbook: string
  commit: string
  servers: { id: number; name: string; targeted: boolean | null; may_run?: boolean }[]
  pinned_server_ids?: number[]
  notes: string[]
}

export type Artifact = { path: string; size: number; modified_at: string }

/** What both a task run and a custom run send besides their own fields. */
export type RunCommon = {
  server_ids: number[]
  dry_run: boolean
  confirm_protected: boolean
  show_diff: boolean
  use_last_commit: boolean
}

export type RunListFilter = {
  status?: string
  task_id?: number
  server_id?: number
  since?: string
  limit?: number
}
