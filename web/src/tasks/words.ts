// Words and small rules the task pages share. Tag rules mirror
// docs/api-slice-3.md, "Tags", so a person hears about a mistake before the
// call; the API stays the judge.

import type { Tag, TagEntry, Task, TaskDefinition, TaskField } from '../api/types.ts'
import { at } from '../app/time.ts'

export const tasksPath = (projectId: number, taskId?: number, rest = '') =>
  `/projects/${projectId}/tasks${taskId ? `/${taskId}` : ''}${rest}`

export const tagWord = (t: Tag) => (t.value ? `${t.key}: ${t.value}` : t.key)
export const tagsWords = (list: Tag[]) => list.map(tagWord).join(', ')

/** tagsByID groups GET …/tags entries of one kind by the thing's id. */
export function tagsByID(entries: TagEntry[]): Map<number, Tag[]> {
  const out = new Map<number, Tag[]>()
  for (const e of entries) {
    const list = out.get(e.id) ?? []
    list.push({ key: e.key, value: e.value })
    out.set(e.id, list)
  }
  return out
}

/** tagOptions is every distinct "key: value" of the things, sorted. */
export function tagOptions(lists: Tag[][]): string[] {
  return [...new Set(lists.flatMap((l) => l.map(tagWord)))].sort()
}

/**
 * parseTags reads "team: web, canary" into tags. Keys are lower-cased, as a
 * person types them; everything else follows the contract.
 */
export function parseTags(text: string): { tags: Tag[] } | { error: string } {
  const out: Tag[] = []
  const seen = new Set<string>()
  for (const raw of text.split(',').map((x) => x.trim()).filter(Boolean)) {
    const i = raw.indexOf(':')
    const key = (i < 0 ? raw : raw.slice(0, i)).trim().toLowerCase()
    const value = i < 0 ? '' : raw.slice(i + 1).trim()
    if (!/^[a-z0-9][a-z0-9._/-]{0,63}$/.test(key))
      return { error: `“${raw}”: a key is lower-case letters, digits and . _ / -, up to 64 characters.` }
    if (key.startsWith('mangest')) return { error: 'Keys that start with mangest are kept for mangest. Choose another key.' }
    if ([...value].length > 128) return { error: `The value of ${key} is longer than 128 characters.` }
    if (seen.has(key)) return { error: `${key} is there twice. A key has one value.` }
    seen.add(key)
    out.push({ key, value })
  }
  if (out.length > 20) return { error: 'A thing has up to 20 tags.' }
  return { tags: out }
}

export function minutesWord(seconds: number): string {
  if (seconds % 3600 === 0) return seconds === 3600 ? '1 hour' : `${seconds / 3600} hours`
  if (seconds % 60 === 0) return seconds === 60 ? '1 minute' : `${seconds / 60} minutes`
  return `${seconds} seconds`
}

/** hostsWord says which servers a playbook runs on, from its plays' hosts. */
export function hostsWord(t: Task): string {
  if (t.playbook_status !== 'present') return 'Not known: the playbook is missing or unreadable'
  const h = t.playbook_hosts
  if (h.length === 0) return 'Not known'
  if (h.some((x) => x.includes('{{'))) return `Servers a variable names (${h.join(', ')})`
  if (h.length === 1 && h[0] === 'all') return 'Any server'
  return h.map((x) => (/^[\w.-]+$/.test(x) ? `the ${x} group` : x)).join(', ')
}

export function whoRuns(t: Task): string {
  const gs = t.groups.map((g) => g.name)
  if (t.run_access === 'operators') return ['Operators'].concat(gs).join(', ')
  return gs.length ? `Only ${gs.join(', ')}` : 'Only project admins'
}

export function fieldAsks(f: TaskField): string {
  if (f.kind === 'yes_no') return f.default === true ? 'Ticked unless you change it' : 'Not ticked unless you change it'
  if (f.kind === 'choice') return `One of ${f.choices.join(', ')}`
  if (f.default !== null && f.default !== '') return `Usually ${String(f.default)}`
  return f.required ? 'You type it in' : 'Optional'
}

const FIELD_WORDS: Record<keyof TaskDefinition, string> = {
  playbook: 'Playbook',
  name: 'Name',
  summary: 'One-line description',
  guidance: 'When to use it',
  changes_servers: 'Changes the server',
  timeout_seconds: 'Stops after',
  fields: 'Form fields',
}

/** changeWords turns a version's changes into lines a person reads. */
export function changeWords(changes: Record<string, [unknown, unknown]>): { field: string; before: string; after: string }[] {
  const show = (k: string, v: unknown): string => {
    if (k === 'changes_servers') return v ? 'Yes' : 'No, it only reads'
    if (k === 'timeout_seconds' && typeof v === 'number') return minutesWord(v)
    if (k === 'fields' && Array.isArray(v)) return v.length ? (v as TaskField[]).map((f) => `${f.label} (${f.variable})`).join(', ') : 'None'
    return v === '' || v === null || v === undefined ? '(empty)' : String(v)
  }
  return Object.entries(changes).map(([k, [a, b]]) => ({
    field: FIELD_WORDS[k as keyof TaskDefinition] ?? k,
    before: show(k, a),
    after: show(k, b),
  }))
}

/** when writes a time in the person's own zone, 24-hour ("Sun 13 Dec, 02:00"). */
export function when(iso: string | null): string {
  if (!iso) return ''
  return at(iso)
}

export function shortCommit(c: string): string {
  return c.slice(0, 8)
}
