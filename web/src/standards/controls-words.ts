// What the controls panel says (docs/api-slice-9.md): labels,
// lines and the checks of the exception form, apart from React so tests can
// read them directly. The page trusts `shown` and never works it out.

import type { Control, ControlException, ControlReference, ControlShown, ControlsReport } from '../api/types.ts'
import { when } from '../tasks/words.ts'

export const shownWord: Record<ControlShown, string> = {
  not_met: 'Not met',
  accepted_exception: 'Accepted exception',
  check_failed: 'Could not read',
  not_judged: 'Not judged',
  not_reported: 'Not reported',
  not_applicable: 'Not applicable',
  meets: 'Meets',
}

/** The kinds counted on one line, in display order. */
export const countedKinds: ControlShown[] = ['check_failed', 'not_judged', 'not_reported', 'not_applicable']

/** The kinds folded behind Show, the counted ones first and Meets last. */
export const foldedKinds: ControlShown[] = [...countedKinds, 'meets']

export const ofKind = (controls: Control[], kind: ControlShown) => controls.filter((c) => c.shown === kind)

/** countsLine is "Could not read 0 · Not judged 1 · Not reported 0 · Not applicable 0". */
export function countsLine(controls: Control[]): string {
  return countedKinds.map((k) => `${shownWord[k]} ${ofKind(controls, k).length}`).join(' · ')
}

/** rowLine is a control's title and what the check saw, with what it wants when not met. */
export function rowLine(c: Control): string {
  const seen = c.observed ? `${c.title}: ${c.observed}` : c.title
  return c.shown === 'not_met' && c.expected ? `${seen} (wants ${c.expected})` : seen
}

const pad = (n: number) => String(n).padStart(2, '0')

/** day writes an instant as the person's own date, 2027-03-01. */
export function day(t: string | Date): string {
  const d = typeof t === 'string' ? new Date(t) : t
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`
}

export function acceptedLine(e: ControlException): string {
  return `Accepted until ${day(e.expires_at)}, owner ${e.owner.name}: “${e.reason}”`
}

/** expiredLine says an exception on a not-met control ran out (design 3.3). */
export function expiredLine(e: ControlException | null): string {
  return e && e.state === 'expired' ? `Its exception expired on ${day(e.expires_at)}.` : ''
}

export function referenceLine(r: ControlReference): string {
  return `${r.source} ${r.edition}, ${r.profile}, ${r.reference}`
}

/** freshness says whether the findings are current, old, or from an earlier run. Never blends runs. */
export function freshness(r: ControlsReport): string[] {
  const out: string[] = []
  if (r.earlier) out.push(`From an earlier run, ${when(r.observed_at)}.`)
  if (!r.current) out.push('These findings are from an older check. Check again to refresh them.')
  if (r.current && !r.earlier) out.push('Current.')
  return out
}

const encoder = new TextEncoder()
export const utf8Bytes = (s: string) => encoder.encode(s).length

export const reasonMax = 500
export const reasonWarnAt = 50
export const longestDays = 365

/** daysUntil is whole calendar days from now's local date to expiresAt's local date. */
export function daysUntil(expiresAt: string, now: Date = new Date()): number {
  const exp = new Date(expiresAt)
  const a = new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime()
  const b = new Date(exp.getFullYear(), exp.getMonth(), exp.getDate()).getTime()
  return Math.round((b - a) / 864e5)
}

/** endsWord marks an active exception ending today or within 30 days. */
export function endsWord(e: ControlException, now: Date = new Date()): string {
  if (e.state !== 'active') return ''
  const d = daysUntil(e.expires_at, now)
  if (d < 0 || d > 30) return ''
  if (d === 0) return 'Ends today'
  return `Ends in ${d} ${d === 1 ? 'day' : 'days'}`
}

/** expiryRange is the first and last date the form allows: tomorrow, and 365 days ahead. */
export function expiryRange(now: Date = new Date()): { min: string; max: string } {
  const at = (days: number) => day(new Date(now.getFullYear(), now.getMonth(), now.getDate() + days))
  return { min: at(1), max: at(longestDays) }
}

/** expiresAt is the start of the chosen day in the person's zone, so it is always after now. */
export function expiresAt(date: string): string {
  const [y, m, d] = date.split('-').map(Number)
  return new Date(y!, m! - 1, d!).toISOString()
}

export type FormErrors = { reason?: string; owner?: string; expires?: string }

/** checkForm finds what the form lacks before anything is sent. */
export function checkForm(f: { reason: string; owner: string; expires: string }, now: Date = new Date()): FormErrors {
  const e: FormErrors = {}
  const reason = f.reason.trim()
  if (reason === '') e.reason = 'Say why this setting may stay as it is.'
  else if (utf8Bytes(reason) > reasonMax) e.reason = `Keep the reason to ${reasonMax} bytes or fewer.`
  if (f.owner === '') e.owner = 'Choose who answers for this exception.'
  const { min, max } = expiryRange(now)
  if (f.expires === '') e.expires = 'Choose the day this exception ends.'
  else if (f.expires < min || f.expires > max) e.expires = `Choose a day after today and at most ${longestDays} days ahead.`
  return e
}
