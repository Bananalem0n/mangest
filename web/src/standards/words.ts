// What the Standards page says about a cell (docs/api-slice-8.md, "State"):
// one named word and a mark for the grid, a sentence for the panel.

import type { Standard, StandardCell, StandardState, StandardTotals } from '../api/types.ts'
import { when } from '../tasks/words.ts'

export const stateWord: Record<StandardState, string> = {
  meets: 'Meets',
  differs: 'Differs',
  failed: 'Failed',
  unreachable: 'Unreachable',
  not_checked: 'Not checked',
}

/** The mark beside the word, in the run page's shapes: the word says it, the mark only helps. */
export const stateMark: Record<StandardState, string> = {
  meets: 'mark-ok',
  differs: 'mark-differs',
  failed: 'mark-failed',
  unreachable: 'mark-unreachable',
  not_checked: 'mark-not_targeted',
}

export const things = (n: number) => `${n} ${n === 1 ? 'thing' : 'things'}`
const steps = (n: number) => `${n} ${n === 1 ? 'step' : 'steps'}`

/** cellLabel names a cell's button: the standard, the server, the word, and what goes with it. */
export function cellLabel(standard: string, server: string, c: StandardCell): string {
  let out = `${standard} on ${server}: ${stateWord[c.state]}`
  if (c.state === 'differs') out += `, ${c.changes} ${c.changes === 1 ? 'change' : 'changes'}`
  if (c.stale) out += ', old check'
  return out
}

/** sentence says a cell's state as the panel's lead line. */
export function sentence(c: StandardCell, server: string): string {
  const t = when(c.checked_at)
  switch (c.state) {
    case 'not_checked':
      return `${server} has not been checked against this standard yet.`
    case 'differs':
      return `Would change ${things(c.changes)} on ${server}, checked ${t}.`
    case 'failed':
      // Only a valid report may say what was found; without one the old sentence stays honest.
      if (c.evidence?.status === 'accepted' && c.evidence.counts.not_met > 0) {
        const n = c.evidence.counts.not_met
        return `The check found ${n} ${n === 1 ? 'setting' : 'settings'} not met on ${server}, ${t}.`
      }
      return `The check failed on ${server}, ${t}. Open the run to see whether it found a problem or could not finish.`
    case 'unreachable':
      return `${server} could not be reached on the last check, ${t}. Test the connection on the Servers page.`
    case 'meets':
      if (c.dry_run === false) return c.changes > 0
        ? `The run changed ${things(c.changes)} on ${server}, ${t}. Check again to verify the result.`
        : `The run reported no changes on ${server}, ${t}. Open the run for details.`
      return `Nothing to change on ${server}, checked ${t}.`
  }
}

/** staleWhy says why a stale cell may no longer be true: its age, else a newer task version. */
export function staleWhy(c: StandardCell, days: number, now: number = Date.now()): string {
  const old = c.checked_at !== null && now - Date.parse(c.checked_at) > days * 864e5
  return old
    ? `This check is more than ${days} days old, so it may no longer be true. Check again.`
    : 'The task has a newer version than this check used, so it may no longer be true. Check again.'
}

export const untested = (n: number) => `The dry run could not test ${steps(n)}, so they may change something too.`

/** totalsWords lists the states a standard's cells are in, the empty ones left out. */
export function totalsWords(t: StandardTotals): string[] {
  const out: string[] = []
  if (t.meets) out.push(`${t.meets} meets`)
  if (t.differs) out.push(`${t.differs} differs`)
  if (t.failed) out.push(`${t.failed} failed`)
  if (t.unreachable) out.push(`${t.unreachable} unreachable`)
  if (t.not_checked) out.push(`${t.not_checked} not checked`)
  if (t.stale) out.push(`${t.stale} with an old check`)
  return out
}

export const standardsPath = (projectId: number, rest = '') => `/projects/${projectId}/standards${rest}`

export function canBring(std: Standard, c: StandardCell) {
  return std.may_run && std.changes_servers && c.task_id === std.task_id && std.server_ids.includes(c.server_id)
    && c.state === 'differs' && c.dry_run === true && !c.stale
}
