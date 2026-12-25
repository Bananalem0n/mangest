// The words and sorting of the Servers page, kept apart from React so tests
// can check them directly. There is one word per status the contract names.

import type { Role, Server, ServerStatus } from '../api/types.ts'
import { systemOf } from './facts-words.ts'

/** What a role may do on these pages, as "Who may call what" says. */
export type Can = { run: boolean; admin: boolean }

export function canOf(role: Role): Can {
  return { run: role === 'admin' || role === 'operator', admin: role === 'admin' }
}

export const serversPath = (projectId: number, serverId?: number) =>
  `/projects/${projectId}/servers${serverId ? `/${serverId}` : ''}`

/** What a page hands the Servers page when it sends the person there. */
export type Flash = { toast?: string }

/** The six status words, in the contract's order. */
export const statusOrder: ServerStatus[] = ['ready', 'unreachable', 'login_failed', 'sudo_failed', 'failed', 'not_tested']

export const statusWords: Record<ServerStatus, string> = {
  ready: 'Ready',
  unreachable: 'Unreachable',
  login_failed: 'Login refused',
  sudo_failed: 'sudo failed',
  failed: 'Failed',
  not_tested: 'Not tested',
}

export type Tone = 'neutral' | 'negative' | 'warning' | 'positive'

export const statusTone: Record<ServerStatus, Tone> = {
  ready: 'neutral',
  unreachable: 'negative',
  login_failed: 'negative',
  sudo_failed: 'negative',
  failed: 'negative',
  not_tested: 'warning',
}

/** A status mangest may add later still gets a word: its own. */
export function statusWord(s: string): string {
  return statusWords[s as ServerStatus] ?? s
}

export function statusToneOf(s: string): Tone {
  return statusTone[s as ServerStatus] ?? 'neutral'
}

/** Words for a server's result in a run. */
const resultWords: Record<string, string> = {
  ok: 'No changes needed',
  changed: 'Changed',
  failed: 'Failed',
  unreachable: 'Could not be reached',
  not_targeted: 'Not part of this run',
  stopped: 'Stopped before it finished',
  running: 'Running',
}

export function resultWord(s: string): string {
  return resultWords[s] ?? s
}

/** The mark for a result: a quiet square, a red circle, or an outline. */
export function resultMark(s: string): string {
  return ['ok', 'changed', 'failed', 'unreachable', 'not_targeted', 'stopped', 'running'].includes(s) ? s : 'ok'
}

export const checkWords: Record<string, string> = { login: 'Login', python: 'Python', sudo: 'sudo' }

export type Tab = 'all' | ServerStatus

export type Filters = {
  tab: Tab
  /** An environment id, or '' for any. */
  env: string
  /** A group name, or '' for any. */
  group: string
  /** A system and version as systemOf writes it, or '' for any. */
  system: string
  q: string
}

export const noFilters: Filters = { tab: 'all', env: '', group: '', system: '', q: '' }

/** narrowed applies the environment, group and search, but not the tab. */
export function narrowed(servers: Server[], f: Filters): Server[] {
  const q = f.q.trim().toLowerCase()
  return servers.filter(
    (s) =>
      (f.env === '' || String(s.environment.id) === f.env) &&
      (f.group === '' || s.groups.includes(f.group)) &&
      (f.system === '' || systemOf(s) === f.system) &&
      (q === '' || [s.name, s.address, ...s.groups].join(' ').toLowerCase().includes(q)),
  )
}

export type TabInfo = { key: Tab; label: string; count: number }

/**
 * tabsOf gives All, then one tab per status some server of the project is
 * in, named by that status. Counts are of the servers the filters leave.
 */
export function tabsOf(servers: Server[], f: Filters): TabInfo[] {
  const left = narrowed(servers, f)
  const present = statusOrder.filter((st) => servers.some((s) => s.status === st))
  return [
    { key: 'all', label: 'All', count: left.length },
    ...present.map((st) => ({ key: st, label: statusWords[st], count: left.filter((s) => s.status === st).length })),
  ]
}

/** activeTab falls back to All when no server is in the tab's status any more. */
export function activeTab(servers: Server[], f: Filters): Tab {
  return f.tab === 'all' || servers.some((s) => s.status === f.tab) ? f.tab : 'all'
}

/** rowsOf is what the table shows. */
export function rowsOf(servers: Server[], f: Filters): Server[] {
  const tab = activeTab(servers, f)
  return narrowed(servers, f).filter((s) => tab === 'all' || s.status === tab)
}

export function environmentsOf(servers: Server[]): { id: number; name: string }[] {
  const seen = new Map<number, string>()
  for (const s of servers) seen.set(s.environment.id, s.environment.name)
  return [...seen].map(([id, name]) => ({ id, name })).sort((a, b) => a.name.localeCompare(b.name))
}

export function groupsOf(servers: Server[]): string[] {
  return [...new Set(servers.flatMap((s) => s.groups))].sort()
}

/** Where the page says a server is: this machine, or user@address. */
export function whereOf(s: { connection: string; address: string; ssh_user: string }): string {
  if (s.connection === 'local') return 'This machine'
  return s.ssh_user ? `${s.ssh_user}@${s.address}` : s.address
}

export function plural(n: number, one: string, many = one + 's'): string {
  return `${n} ${n === 1 ? one : many}`
}

/** ago says how long ago a time was. */
export function ago(iso: string | null, now: Date = new Date()): string {
  if (!iso) return 'never'
  const t = Date.parse(iso)
  if (Number.isNaN(t)) return 'at an unknown time'
  const min = Math.floor((now.getTime() - t) / 60000)
  if (min < 1) return 'just now'
  if (min < 60) return `${min} min ago`
  if (min < 1440) return `${Math.round(min / 60)} h ago`
  const d = Math.round(min / 1440)
  return d === 1 ? 'yesterday' : `${d} days ago`
}

const pad = (n: number) => String(n).padStart(2, '0')

/** when names the day and time of a run. */
export function when(iso: string, now: Date = new Date()): string {
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return ''
  const days = Math.round(
    (new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime() -
      new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime()) /
      86400000,
  )
  const hm = `${pad(d.getHours())}:${pad(d.getMinutes())}`
  if (days === 0) return `Today ${hm}`
  if (days === 1) return `Yesterday ${hm}`
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${hm}`
}
