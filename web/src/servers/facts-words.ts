// The words for a server's facts (docs/api-slice-8.md, "Server facts"),
// kept apart from React so tests can check them directly.

import type { Server, ServerFacts } from '../api/types.ts'

/** A root disk at or over this percentage used is said in words. */
export const diskFullPercent = 85

/** Facts read longer ago than this are old. */
const oldAfterMs = 7 * 864e5

export function diskFull(f: ServerFacts): boolean {
  return (f.root_disk?.used_percent ?? 0) >= diskFullPercent
}

export function factsOld(f: ServerFacts, now: number = Date.now()): boolean {
  const t = Date.parse(f.collected_at)
  return !Number.isNaN(t) && now - t > oldAfterMs
}

/** systemOf is the system's name and version, or '' when never read. */
export function systemOf(s: Server): string {
  const f = s.facts
  if (!f) return ''
  return [f.system, f.system_version].filter(Boolean).join(' ')
}

function memory(mb: number): string {
  return mb < 1024 ? `${mb} MB` : `${Math.round(mb / 1024)} GB`
}

/** diskWords says how full the root disk is, and that it is nearly full from 85%. */
export function diskWords(f: ServerFacts): string {
  if (!f.root_disk) return ''
  return `disk ${f.root_disk.used_percent}% used${diskFull(f) ? ', nearly full' : ''}`
}

function upFor(since: string, now: number): string {
  const ms = now - Date.parse(since)
  if (Number.isNaN(ms) || ms < 0) return ''
  const days = Math.floor(ms / 864e5)
  if (days >= 1) return `up ${days} ${days === 1 ? 'day' : 'days'}`
  const hours = Math.floor(ms / 3600e3)
  if (hours >= 1) return `up ${hours} ${hours === 1 ? 'hour' : 'hours'}`
  return 'up less than an hour'
}

/** factsLine is the one line the panel shows: "Ubuntu 22.04 · 4 CPU · 8 GB · disk 61% used · up 12 days". */
export function factsLine(f: ServerFacts, now: number = Date.now()): string {
  const system = [f.system, f.system_version].filter(Boolean).join(' ')
  return [
    system,
    f.cpus !== null ? `${f.cpus} CPU` : '',
    f.memory_mb !== null ? memory(f.memory_mb) : '',
    diskWords(f),
    f.up_since ? upFor(f.up_since, now) : '',
  ]
    .filter(Boolean)
    .join(' · ')
}

/** systemsOf lists the systems the servers run, each once, sorted. */
export function systemsOf(servers: Server[]): string[] {
  return [...new Set(servers.map(systemOf).filter(Boolean))].sort((a, b) => a.localeCompare(b))
}
