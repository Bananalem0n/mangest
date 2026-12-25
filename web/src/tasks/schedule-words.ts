// Time zones and states of a schedule, as the Schedules tab
// shows them.

import type { TaskSchedule } from '../api/types.ts'
import { at, ownZone } from '../app/time.ts'

export { ownZone }

const shortNames: Record<string, string> = { 'Asia/Jakarta': 'WIB', 'Asia/Makassar': 'WITA', 'Asia/Jayapura': 'WIT', UTC: 'UTC' }

/** zoneShort is a zone as people here say it: WIB, WITA, WIT, UTC, or the short name the browser gives ("CET"). */
export function zoneShort(zone: string, when?: string | number): string {
  if (shortNames[zone]) return shortNames[zone]
  try {
    const p = new Intl.DateTimeFormat('en-GB', { timeZone: zone, timeZoneName: 'short' })
      .formatToParts(when === undefined ? new Date() : new Date(when))
      .find((x) => x.type === 'timeZoneName')
    return p ? p.value : zone
  } catch {
    return zone
  }
}

/** zoneName is a zone with its IANA name: "WIB (Asia/Jakarta)". */
export function zoneName(zone: string): string {
  const short = zoneShort(zone)
  return short === zone ? zone : `${short} (${zone})`
}

/** city is the place a zone is named after: "Amsterdam" for Europe/Amsterdam. */
export function city(zone: string): string {
  return zone === 'UTC' ? 'UTC' : (zone.split('/').pop() ?? zone).replace(/_/g, ' ')
}

/** The short list, after the person's own. */
const offered = ['Asia/Jakarta', 'Asia/Makassar', 'Asia/Jayapura', 'Asia/Singapore', 'UTC']

/** zoneChoices: the person's own, WIB, WITA, WIT, Singapore, UTC, and any schedule's own. */
export function zoneChoices(...extra: string[]): [string, string][] {
  const out: [string, string][] = []
  for (const z of [ownZone(), ...offered, ...extra]) {
    if (z && !out.some(([k]) => k === z)) out.push([z, zoneName(z)])
  }
  return out
}

/** inZone writes a time as zone reads it, 24-hour: "Tomorrow, 02:00". */
export function inZone(iso: string | number, zone: string): string {
  return at(iso, zone)
}

/** recent: a skipped start is named in the list for a week after it. */
const recent = (iso: string | null) => iso !== null && Date.now() - Date.parse(iso) < 7 * 864e5

/** stateOf is the one named state a schedule shows, or null when all is well. */
export function stateOf(s: TaskSchedule): { word: string; tone: 'neutral' | 'warning' | 'negative' } | null {
  if (!s.enabled && s.paused_reason) return { word: 'Paused by mangest', tone: 'warning' }
  if (!s.enabled) return { word: 'Paused', tone: 'neutral' }
  if (s.approval?.status === 'held') return { word: 'Held for review', tone: 'warning' }
  if (s.approval?.status === 'pending') return { word: 'Waiting for approval', tone: 'warning' }
  if (s.approval?.status === 'rejected') return { word: 'Approval refused', tone: 'negative' }
  if (s.approval?.status === 'expired') return { word: 'Approval expired', tone: 'warning' }
  if (s.last_error) return { word: 'Last start did not begin', tone: 'negative' }
  if (recent(s.last_skip_at)) return { word: 'Skipped a start', tone: 'warning' }
  return null
}
