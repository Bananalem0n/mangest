// A person's own choices, kept in this browser. They change where the page
// opens and nothing else: never a server, an environment or a target of a
// run, and never what a person may see or do.
// ponytail: per browser; move to the server when people ask for the same choice on every device.

export type StartPage = 'overview' | 'tasks' | 'servers' | 'history'

export const startPages: { key: StartPage; title: string }[] = [
  { key: 'overview', title: 'Overview' },
  { key: 'tasks', title: 'Tasks' },
  { key: 'servers', title: 'Servers' },
  { key: 'history', title: 'History' },
]

export type Prefs = { start: StartPage }

export const defaultPrefs: Prefs = { start: 'overview' }

// The version is in the value: a shape this page does not know reads as the defaults.
export const prefsKey = 'mangest.prefs'
const version = 1

type Store = Pick<Storage, 'getItem' | 'setItem'>

/** readPrefs never throws: missing, garbled or blocked storage gives the defaults. */
export function readPrefs(store?: Store): Prefs {
  try {
    const v: unknown = JSON.parse((store ?? localStorage).getItem(prefsKey) ?? 'null')
    if (typeof v !== 'object' || v === null || (v as { v?: unknown }).v !== version) return defaultPrefs
    const start = (v as { start?: unknown }).start
    return { start: startPages.some((p) => p.key === start) ? (start as StartPage) : defaultPrefs.start }
  } catch {
    return defaultPrefs
  }
}

/** writePrefs reports whether the browser kept the choice. */
export function writePrefs(prefs: Prefs, store?: Store): boolean {
  try {
    ;(store ?? localStorage).setItem(prefsKey, JSON.stringify({ v: version, ...prefs }))
    return true
  } catch {
    return false
  }
}
