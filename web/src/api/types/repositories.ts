import type { HostKeyState, Skipped } from './servers.ts'

/** A repository. The page names only what it reads; the slice-1 calls answer more. */
export type Repository = {
  id: number
  name: string
  url?: string
  branch?: string
  commit?: string
  synced_at?: string
  sync_status?: 'synced' | 'sync_failed'
  sync_error?: string
  task_files?: boolean
  auto_tasks?: boolean
  auth_credential_id?: number | null
  /** The git host reached by SSH, "" and 0 when the url is not SSH (docs/api-slice-7.md, "The repository's git host"). */
  ssh_host?: string
  ssh_port?: number
  host_key_state?: HostKeyState
  host_key_type?: string
  host_key_fingerprint?: string
  /** Ruling D14 (docs/api-slice-7.md, "A changed key"). */
  host_key_confirmed_at?: string | null
  host_key_confirmed_by?: string
  host_key_changed_fingerprint?: string
  host_key_changed_type?: string
  host_key_changed_at?: string | null
}

export type Scan = { inventories: string[] }

/**
 * One host of GET …/inventory?path=. These are the only fields the page
 * keeps: a host's other variables are never shown.
 */
export type PreviewHost = {
  name: string
  address: string
  ssh_port: number
  ssh_user: string
  connection: string
  groups: string[]
}

export type InventoryPreview = { path: string; hosts: PreviewHost[]; skipped: Skipped[] }

export type NewRepository = {
  name: string
  url: string
  branch?: string
  auto_tasks?: boolean
  auth_credential_id?: number | null
}
