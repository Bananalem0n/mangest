// The repeat picker (toPicker and fromPicker): the
// person chooses how often in plain words, and the page writes the cron
// expression the API takes. An expression the picker cannot say opens as
// "advanced", typed as it is, so nothing in it is lost.

export type RepeatKind = 'hourly' | 'daily' | 'weekdays' | 'weekly' | 'monthly' | 'cron'

/** Repeat is the picker's state. Numbers are kept as typed, so a half-typed field is not rewritten. */
export type Repeat = { kind: RepeatKind; minute: string; at: string; dow: string; dom: string; cron: string }

export const repeatKinds: [RepeatKind, string][] = [
  ['hourly', 'Every hour'],
  ['daily', 'Every day'],
  ['weekdays', 'Weekdays, Monday to Friday'],
  ['weekly', 'Every week'],
  ['monthly', 'Every month'],
  ['cron', 'A cron expression'],
]

export const weekDays = ['Sunday', 'Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday', 'Saturday']

const macros: Record<string, string> = { '@hourly': '0 * * * *', '@daily': '0 0 * * *', '@midnight': '0 0 * * *', '@weekly': '0 0 * * 0', '@monthly': '0 0 1 * *' }
const pad = (n: number) => String(n).padStart(2, '0')

/** num reads a plain whole number from lo to hi, or null. */
function num(s: string | undefined, lo: number, hi: number): number | null {
  if (s === undefined || !/^\d{1,2}$/.test(s)) return null
  const n = Number(s)
  return n >= lo && n <= hi ? n : null
}

/** toRepeat reads an expression into the choice that writes it, or "advanced" with the expression as it is. */
export function toRepeat(expr: string): Repeat {
  const out: Repeat = { kind: 'cron', minute: '0', at: '02:00', dow: '1', dom: '1', cron: expr }
  const trimmed = expr.trim()
  const f = (macros[trimmed] ?? trimmed).split(/\s+/)
  if (f.length !== 5) return out
  const [mi, h, dom, mon, dow] = f
  const minute = num(mi, 0, 59)
  if (minute === null || mon !== '*') return out
  if (h === '*' && dom === '*' && dow === '*') return { ...out, kind: 'hourly', minute: String(minute) }
  const hour = num(h, 0, 23)
  if (hour === null) return out
  const at = `${pad(hour)}:${pad(minute)}`
  if (dom === '*' && dow === '*') return { ...out, kind: 'daily', at }
  if (dom === '*' && dow === '1-5') return { ...out, kind: 'weekdays', at }
  const day = num(dow, 0, 7)
  if (dom === '*' && day !== null) return { ...out, kind: 'weekly', at, dow: String(day % 7) }
  const date = num(dom, 1, 31)
  if (date !== null && dow === '*') return { ...out, kind: 'monthly', at, dom: String(date) }
  return out
}

/** repeatCron writes the expression for the choice, or says in plain words what to fix. */
export function repeatCron(r: Repeat): { cron: string } | { problem: string } {
  if (r.kind === 'cron') {
    const cron = r.cron.trim()
    return cron ? { cron } : { problem: 'Type the cron expression, or choose how often in the list.' }
  }
  if (r.kind === 'hourly') {
    const m = num(r.minute.trim(), 0, 59)
    return m === null ? { problem: 'Choose a minute from 0 to 59.' } : { cron: `${m} * * * *` }
  }
  const t = /^(\d{2}):(\d{2})/.exec(r.at)
  const h = t ? num(t[1], 0, 23) : null
  const m = t ? num(t[2], 0, 59) : null
  if (h === null || m === null) return { problem: 'Choose the time of day it starts.' }
  switch (r.kind) {
    case 'daily':
      return { cron: `${m} ${h} * * *` }
    case 'weekdays':
      return { cron: `${m} ${h} * * 1-5` }
    case 'weekly': {
      const d = num(r.dow, 0, 6)
      return d === null ? { problem: 'Choose the day of the week.' } : { cron: `${m} ${h} * * ${d}` }
    }
    case 'monthly': {
      const d = num(r.dom.trim(), 1, 31)
      return d === null ? { problem: 'Choose a day of the month from 1 to 31.' } : { cron: `${m} ${h} ${d} * *` }
    }
  }
}

/** sayRepeat is the choice in plain words, or null for an advanced expression. */
export function sayRepeat(r: Repeat): string | null {
  if (r.kind === 'cron') return null
  const out = repeatCron(r)
  if ('problem' in out) return null
  if (r.kind === 'hourly') return `Every hour at :${pad(Number(r.minute))}`
  if (r.kind === 'daily') return `Every day at ${r.at.slice(0, 5)}`
  if (r.kind === 'weekdays') return `Weekdays at ${r.at.slice(0, 5)}`
  if (r.kind === 'weekly') return `${weekDays[Number(r.dow)]}s at ${r.at.slice(0, 5)}`
  return `Day ${Number(r.dom)} of each month at ${r.at.slice(0, 5)}`
}

/** repeatWords says a saved expression in plain words, or null when words would be guesswork. */
export function repeatWords(expr: string): string | null {
  return sayRepeat(toRepeat(expr))
}

/** sameRepeat: the picker still says what the saved expression said, so the expression is kept as it was. */
export function sameRepeat(a: Repeat, b: Repeat): boolean {
  if (a.kind !== b.kind) return false
  const ca = repeatCron(a)
  const cb = repeatCron(b)
  return 'cron' in ca && 'cron' in cb && ca.cron === cb.cron
}
