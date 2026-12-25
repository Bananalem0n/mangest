import type { Environment } from './projects.ts'

/**
 * docs/api-slice-7.md, "Host keys": confirmed for the present address and
 * port, changed since (D14), seen before D13, or none of these.
 */
export type HostKeyState = 'confirmed' | 'changed' | 'seen' | 'none'

/** The six words of the contract's "Status" table. */
export type ServerStatus = 'ready' | 'unreachable' | 'login_failed' | 'sudo_failed' | 'failed' | 'not_tested'

export type Check = {
  name: 'login' | 'python' | 'sudo'
  status: 'passed' | 'failed' | 'skipped'
  message: string
  detail: string
}

export type Server = {
  id: number
  name: string
  connection: 'ssh' | 'local'
  address: string
  ssh_user: string
  ssh_port: number
  ssh_key_path: string
  ssh_credential_id?: number | null
  become_credential_id?: number | null
  host_key_trusted?: boolean
  host_key_fingerprint?: string
  host_key_state?: HostKeyState
  host_key_type?: string
  /** Ruling D14 (docs/api-slice-7.md, "A changed key"). */
  host_key_confirmed_at?: string | null
  host_key_confirmed_by?: string
  host_key_changed_fingerprint?: string
  host_key_changed_type?: string
  host_key_changed_at?: string | null
  groups: string[]
  uses_sudo: boolean
  created_at: string
  test: { status: string; tested_at: string | null; checks: Check[] } | null
  environment: Environment
  origin: 'manual' | 'inventory'
  inventory_source_id: number | null
  in_inventory: boolean
  left_inventory_at: string | null
  status: ServerStatus
  status_reason: string
  /** What mangest last read from the server (docs/api-slice-8.md, "Server facts"); null when never read. */
  facts?: ServerFacts | null
}

/** A server's facts: the allow-list of docs/api-slice-8.md. A text not given is "", a number null. */
export type ServerFacts = {
  collected_at: string
  system: string
  system_version: string
  family: string
  kernel: string
  architecture: string
  cpus: number | null
  memory_mb: number | null
  root_disk: { size_bytes: number; used_bytes: number; used_percent: number } | null
  up_since: string | null
  python_version: string
  package_manager: string
  virtualization: string
  time_zone: string
  utc_offset: string
}

/** The body of POST …/servers. */
export type NewServer = {
  name: string
  connection: 'ssh' | 'local'
  address?: string
  ssh_user?: string
  ssh_port?: number
  ssh_key_path?: string
  ssh_credential_id?: number | null
  become_credential_id?: number | null
  groups: string[]
  uses_sudo: boolean
  environment_id?: number
}

/** The body of PATCH …/servers/{id}. */
export type ServerChange = {
  name?: string
  address?: string
  ssh_user?: string
  ssh_port?: number
  ssh_key_path?: string
  ssh_credential_id?: number | null
  become_credential_id?: number | null
  groups?: string[]
  uses_sudo?: boolean
  environment_id?: number
}

export type Skipped = { name: string; reason: string }

export type InventorySource = {
  id: number
  repository_id: number
  path: string
  environment: Environment
  ssh_user: string
  ssh_key_path: string
  ssh_credential_id?: number | null
  become_credential_id?: number | null
  uses_sudo: boolean
  status: 'read' | 'unreadable'
  error: string
  read_at: string | null
  server_count: number
  skipped: Skipped[]
}

/** The body of POST …/inventory-sources. */
export type NewInventorySource = {
  repository_id: number
  path: string
  environment_id: number
  ssh_user: string
  ssh_key_path: string
  ssh_credential_id?: number | null
  become_credential_id?: number | null
  uses_sudo?: boolean
}

/** The body of PATCH …/inventory-sources/{id}. */
export type InventorySourceChange = {
  environment_id?: number
  ssh_user?: string
  ssh_key_path?: string
  ssh_credential_id?: number | null
  become_credential_id?: number | null
  uses_sudo?: boolean
}

export type HostKey = { type: string; fingerprint: string; same_as_confirmed?: boolean }

/** The answer of a scan, POST …/host-key-probe, for a server or a git host. */
export type HostKeyProbe = {
  server_id?: number
  repository_id?: number | null
  host: string
  port: number
  keys: HostKey[]
  confirmed_fingerprint: string
  seen_fingerprint: string
}

/** The answer of a confirmation, POST …/trust-host-key. */
export type TrustHostKeyResult = {
  server_id?: number
  repository_id?: number | null
  host: string
  port: number
  fingerprints: string[]
  host_key_trusted: boolean
  fingerprint: string
  key_type: string
  host_key_state?: HostKeyState
}
