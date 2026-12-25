// Words and small rules of the run pages.

import type { Environment, Server, TaskField } from '../api/types.ts'

export { customRunPath, runPath } from './paths.ts'

export const RUN_WORDS: Record<string, string> = {
  running: 'Running',
  succeeded: 'Succeeded',
  failed: 'Failed',
  cancelled: 'Cancelled',
  timed_out: 'Timed out',
  ok: 'No changes needed',
  changed: 'Changed',
  unreachable: 'Could not be reached',
  not_targeted: 'Not part of this run',
  stopped: 'Stopped before it finished',
}
export const runTone = (s: string) =>
  s === 'succeeded' || s === 'changed' ? 'positive' : s === 'running' ? 'warning' : s === 'failed' || s === 'unreachable' || s === 'timed_out' ? 'negative' : 'neutral'

/**
 * Policy is the project's environments by id, as GET …/environments gives
 * them. A server's own environment says only whether it is protected, not
 * whether a second person approves its runs (docs/api-slice-7.md, D7, D11).
 */
export type Policy = { state: 'loading' } | { state: 'failed'; message: string } | { state: 'ready'; byId: ReadonlyMap<number, Environment> }

/** RunGate is the one decision behind the tick shown, Start allowed and confirm_protected sent. */
export type RunGate = {
  /** Protected environments of the picked servers whose policy is not known: Start waits for it. */
  unknown: string[]
  /** Environments of the picked servers where a second person approves every run, a dry run too. */
  approval: string[]
  /** How many picked servers the run would change in a protected environment. */
  changedProtected: number
  /** How many picked servers are in an environment that needs a second person. */
  inApproval: number
  /** Whether the tick is shown, needed before Start, and sent as confirm_protected. */
  tick: boolean
}

/**
 * runGate decides, for the picked servers, what a run needs before Start.
 * The server checks again and has the last word. A real run needs the tick
 * when it changes a server in a protected environment or goes to an
 * environment that needs a second person (D7: even a run that only reads).
 * A dry run never needs the tick; into a two-person environment it makes a
 * request too (D11). With no policy given (a custom run, which is never
 * approved, only refused) nothing is asked of the environments' policy.
 */
export function runGate(servers: Server[], changes: boolean, dry: boolean, policy?: Policy): RunGate {
  const unknown = new Set<string>()
  const approval = new Set<string>()
  let changedProtected = 0
  let inApproval = 0
  for (const s of servers) {
    const known = policy?.state === 'ready' ? policy.byId.get(s.environment.id) : undefined
    const prot = known ? known.protected : s.environment.protected
    if (policy && !known && s.environment.protected) unknown.add(s.environment.name)
    if (known?.require_approval) {
      approval.add(known.name)
      inApproval++
    }
    if (changes && prot) changedProtected++
  }
  return {
    unknown: [...unknown],
    approval: [...approval],
    changedProtected,
    inApproval,
    // No tick while a policy is unknown: a tick given then would confirm a second person it never named.
    tick: !dry && unknown.size === 0 && (inApproval > 0 || changedProtected > 0),
  }
}

const names = (list: string[]) => (list.length < 2 ? (list[0] ?? '') : `${list.slice(0, -1).join(', ')} and ${list[list.length - 1]}`)

/** ackWords is the sentence beside the tick. */
export function ackWords(g: RunGate): string {
  if (g.changedProtected > 0)
    return `I checked the list. ${g.changedProtected === 1 ? '1 server in a protected environment' : `${g.changedProtected} servers in protected environments`} will be changed.`
  return `I checked the list. ${g.inApproval === 1 ? '1 server is' : `${g.inApproval} servers are`} in ${names(g.approval)}, where a second person approves every run.`
}

/** approvalWords says, before Start, what Start does when a second person must approve. */
export function approvalWords(g: RunGate, changes: boolean, dry: boolean): string {
  if (g.approval.length === 0) return ''
  const where = names(g.approval)
  if (dry) return `A dry run in ${where} needs a second person’s approval too. Asking sends them a request; the preview runs only after they approve it.`
  return `${changes ? `Every run in ${where}` : `Every run in ${where}, even one that only reads,`} needs a second person’s approval. Asking sends them a request; nothing runs until they approve it.`
}

/** policyWords says why Start waits on the environments' policy. */
export function policyWords(g: RunGate, p: Policy): string {
  if (g.unknown.length === 0) return ''
  if (p.state === 'loading') return `Checking whether a second person must approve runs in ${names(g.unknown)}…`
  return `mangest could not check whether a second person must approve runs in ${names(g.unknown)}, so Start waits. Try again.`
}

/**
 * omitted is whether a task run leaves a value out of what it sends. The
 * server then fills in the field's current default, or leaves it out when
 * that is null (docs/api-slice-3.md, "A task run", step 4).
 */
export const omitted = (v: unknown) => v === null || v === undefined || v === ''

/** sentValues is what a task run sends: the form's values less the omitted ones. */
export const sentValues = (values: Record<string, unknown>) => Object.fromEntries(Object.entries(values).filter(([, v]) => !omitted(v)))

/** presetWords is the sentence a fill from one of the person's presets leaves in the fill bar. */
export const presetWords = (name: string) => `Filled from your preset “${name}” with what still applies. Nothing starts until you press Start.`

/** shownValue is a value as the check step writes it. */
export const shownValue = (v: unknown) => (typeof v === 'boolean' ? (v ? 'Yes' : 'No') : typeof v === 'object' ? JSON.stringify(v) : String(v))

const same = (a: unknown, b: unknown) => (omitted(a) && omitted(b)) || JSON.stringify(a) === JSON.stringify(b)

/**
 * checkedValue is what the run will use for one field that is not a
 * credential, and where it comes from. filled is what the last fill put in
 * the field; from names the run or preset it came from ("your run 41"), or
 * is null when it came from the task's default. A past run's arguments hold its defaults filled in,
 * so a remembered value is never said to be typed or a default: only which
 * run it is from, and the current default beside it when they differ.
 */
export function checkedValue(f: TaskField, value: unknown, filled: unknown, from: string | null): { value: string; source: string } {
  const edited = !same(value, filled)
  if (omitted(value)) {
    if (f.default === null) return { value: 'Not supplied', source: '' }
    return { value: shownValue(f.default), source: edited || from !== null ? 'left empty: the task’s default applies' : 'the task’s default' }
  }
  if (edited) return { value: shownValue(value), source: 'edited here' }
  if (from === null) return { value: shownValue(value), source: 'the task’s default' }
  const now = f.default !== null && !same(value, f.default) ? ` (the task’s default is now ${shownValue(f.default)})` : ''
  return { value: shownValue(value), source: `from ${from}${now}` }
}

/** readArguments checks the JSON the person wrote, as the contract does. */
export function readArguments(text: string): { value: Record<string, unknown> } | { error: string } {
  if (!text.trim()) return { value: {} }
  let v: unknown
  try {
    v = JSON.parse(text)
  } catch {
    return { error: 'This is not valid JSON. Write it like {"release": "2026.12.1"}.' }
  }
  if (!v || typeof v !== 'object' || Array.isArray(v)) return { error: 'Write the arguments as one JSON object, like {"release": "2026.12.1"}.' }
  const kept = Object.keys(v).filter((k) => /^(ansible_|mangest_)/.test(k))
  if (kept.length) return { error: `Names starting with ansible_ or mangest_ are kept for mangest. Rename ${kept.join(', ')}.` }
  return { value: v as Record<string, unknown> }
}

