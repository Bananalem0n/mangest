// The next starts of a cron expression read in a time zone, worked out in
// the page so the schedule dialog can show them while the person types.
// It follows the server's rule
// (internal/schedules/cron.go, docs/api-slice-7.md "Schedule object"): the
// walk is over wall-clock minutes; a wall time the clocks skip has no start
// that day; a wall time the clocks repeat starts once, at the instant Go's
// time.Date picks. For a saved schedule the server's next_runs win.

import { wall } from '../app/time.ts'

const MACROS: Record<string, string> = { '@hourly': '0 * * * *', '@daily': '0 0 * * *', '@midnight': '0 0 * * *', '@weekly': '0 0 * * 0', '@monthly': '0 0 1 * *' }

type Parsed = { min: Set<number>; hour: Set<number>; dom: Set<number>; mon: Set<number>; dow: Set<number>; domStar: boolean; dowStar: boolean }

function field(src: string, lo: number, hi: number, name: string, foldSunday = false): Set<number> {
  const out = new Set<number>()
  for (const part of src.split(',')) {
    const m = /^(\*|(\d+)(?:-(\d+))?)(?:\/(\d+))?$/.exec(part)
    if (!m) throw new Error(`The ${name} part, "${part}", is not a number, a range or *.`)
    const step = m[4] !== undefined ? Number(m[4]) : 1
    let a: number
    let b: number
    if (m[1] === '*') {
      a = lo
      b = hi
    } else {
      a = Number(m[2])
      b = m[3] !== undefined ? Number(m[3]) : m[4] !== undefined ? hi : a
    }
    if (a < lo || b > hi || a > b || step < 1) throw new Error(`The ${name} part takes ${lo} to ${hi}.`)
    for (let v = a; v <= b; v += step) out.add(foldSunday && v === 7 ? 0 : v)
  }
  return out
}

/** parse reads an expression, or throws an Error whose message says what to fix, in the page's words. */
export function parse(expr: string): Parsed {
  const trimmed = expr.trim()
  const e = MACROS[trimmed.toLowerCase()] ?? trimmed
  const f = e.split(/\s+/).filter(Boolean)
  if (f.length !== 5) throw new Error('Write five parts: minute, hour, day of month, month, day of week. Or @hourly, @daily, @weekly, @monthly.')
  const star = (x: string) => x === '*' || x.startsWith('*/')
  return {
    min: field(f[0]!, 0, 59, 'minute'),
    hour: field(f[1]!, 0, 23, 'hour'),
    dom: field(f[2]!, 1, 31, 'day of month'),
    mon: field(f[3]!, 1, 12, 'month'),
    dow: field(f[4]!, 0, 7, 'day of week', true),
    domStar: star(f[2]!),
    dowStar: star(f[4]!),
  }
}

/** offset is zone's offset from UTC at the instant ms, in ms. */
function offset(zone: string, ms: number): number {
  const p = wall(zone, ms)
  return Date.UTC(p.y, p.mo, p.d, p.h, p.mi, p.s) - Math.floor(ms / 1000) * 1000
}

/** place puts a wall time (carried as UTC ms) in zone the way Go's time.Date does. */
function place(zone: string, wallMs: number): number {
  const o1 = offset(zone, wallMs)
  let t = wallMs - o1
  const o2 = offset(zone, t)
  if (o2 !== o1) t = wallMs - o2
  return t
}

/** first is the first start after fromMs within 5 years of wall time, or null. */
function first(c: Parsed, zone: string, fromMs: number): number | null {
  const s = wall(zone, fromMs)
  const start = Date.UTC(s.y, s.mo, s.d)
  const hours = [...c.hour].sort((a, b) => a - b)
  const mins = [...c.min].sort((a, b) => a - b)
  for (let i = 0; i <= 5 * 366 + 1; i++) {
    const day = new Date(start + i * 864e5)
    const y = day.getUTCFullYear()
    const mo = day.getUTCMonth()
    const d = day.getUTCDate()
    if (!c.mon.has(mo + 1)) continue
    const domOk = c.dom.has(d)
    const dowOk = c.dow.has(day.getUTCDay())
    if (!c.domStar && !c.dowStar ? !(domOk || dowOk) : !(domOk && dowOk)) continue
    for (const h of hours) {
      for (const mi of mins) {
        const t = place(zone, Date.UTC(y, mo, d, h, mi))
        const back = wall(zone, t)
        // A wall time the clocks skip does not exist: no start that day.
        if (back.d !== d || back.h !== h || back.mi !== mi) continue
        if (t > fromMs) return t
      }
    }
  }
  return null
}

/**
 * next is the next n starts after fromMs, in UTC milliseconds, each found
 * after the one before, as the server finds next_runs. It throws when there
 * is none in the next 5 years.
 */
export function next(expr: string, zone: string, fromMs: number, n: number): number[] {
  const c = parse(expr)
  const out: number[] = []
  let from = fromMs
  while (out.length < n) {
    const t = first(c, zone, from)
    if (t === null) break
    out.push(t)
    from = t
  }
  if (out.length === 0) throw new Error('This matches no time in the next 5 years. Check the day and the month.')
  return out
}
