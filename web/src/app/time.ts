// One way to write a time: 24-hour, the day as "Today",
// "Tomorrow", "Yesterday" or "Sun 13 Dec", in the person's own zone unless
// a zone is given. The year shows only when it is not this year.

const WD = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat']
const MON = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec']
const pad = (n: number) => String(n).padStart(2, '0')

export type Wall = { y: number; mo: number; d: number; h: number; mi: number; s: number; wd: number }

const fmts = new Map<string, Intl.DateTimeFormat>()
function dtf(zone: string): Intl.DateTimeFormat {
  let f = fmts.get(zone)
  if (!f) {
    f = new Intl.DateTimeFormat('en-GB', {
      timeZone: zone,
      hourCycle: 'h23',
      year: 'numeric',
      month: 'numeric',
      day: 'numeric',
      hour: 'numeric',
      minute: 'numeric',
      second: 'numeric',
    })
    fmts.set(zone, f)
  }
  return f
}

/** wall is the wall clock in zone at the instant ms. */
export function wall(zone: string, ms: number): Wall {
  const p: Record<string, string> = {}
  for (const x of dtf(zone).formatToParts(new Date(ms))) p[x.type] = x.value
  const y = Number(p.year)
  const mo = Number(p.month) - 1
  const d = Number(p.day)
  return { y, mo, d, h: Number(p.hour) % 24, mi: Number(p.minute), s: Number(p.second), wd: new Date(Date.UTC(y, mo, d)).getUTCDay() }
}

/** ownZone is the person's own time zone, as the browser knows it. */
export function ownZone(): string {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC'
  } catch {
    return 'UTC'
  }
}

function validZone(zone: string): string {
  try {
    dtf(zone)
    return zone
  } catch {
    return 'UTC'
  }
}

/**
 * at writes a time in words: "Today, 02:00", "Sun 13 Dec, 02:00",
 * "Thu 3 Dec 2025, 14:50". With secs, the seconds too.
 */
export function at(t: string | number | null, zone: string = ownZone(), opts: { secs?: boolean; now?: number } = {}): string {
  if (t === null || t === '') return ''
  const ms = typeof t === 'number' ? t : Date.parse(t)
  if (Number.isNaN(ms)) return String(t)
  const z = validZone(zone)
  const p = wall(z, ms)
  const n = wall(z, opts.now ?? Date.now())
  const days = (Date.UTC(p.y, p.mo, p.d) - Date.UTC(n.y, n.mo, n.d)) / 864e5
  const day =
    days === 0 ? 'Today' : days === 1 ? 'Tomorrow' : days === -1 ? 'Yesterday' : `${WD[p.wd]} ${p.d} ${MON[p.mo]}${p.y !== n.y ? ` ${p.y}` : ''}`
  return `${day}, ${pad(p.h)}:${pad(p.mi)}${opts.secs ? `:${pad(p.s)}` : ''}`
}

/** left is the time until t, as written beside an expiry: "23 h", "40 min", "2 h 5 min". */
export function left(t: string | number, now: number = Date.now()): string {
  const ms = typeof t === 'number' ? t : Date.parse(t)
  const m = Math.round((ms - now) / 60000)
  if (m <= 0) return 'no time'
  if (m < 60) return `${m} min`
  const h = Math.floor(m / 60)
  if (h < 3) return `${h} h${m % 60 ? ` ${m % 60} min` : ''}`
  return h < 48 ? `${h} h` : `${Math.round(h / 24)} days`
}
