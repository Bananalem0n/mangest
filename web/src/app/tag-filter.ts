// Helpers for filtering lists by project tags in the contract's three forms
// (key, key:value, key:).

import type { Tag, TagEntry } from '../api/types.ts'

export type TagOption = { value: string; label: string }

/** Builds dropdown options for key, key:value, and key: forms from project tag entries. */
export function tagFilterOptions(entries: TagEntry[], current: string): TagOption[] {
  const byKey = new Map<string, { values: Set<string>; hasEmpty: boolean }>()
  for (const e of entries) {
    let info = byKey.get(e.key)
    if (!info) {
      info = { values: new Set<string>(), hasEmpty: false }
      byKey.set(e.key, info)
    }
    if (e.value === '') info.hasEmpty = true
    else info.values.add(e.value)
  }

  const out: TagOption[] = []
  for (const key of [...byKey.keys()].sort()) {
    const info = byKey.get(key)!
    out.push({ value: key, label: `${key} (any value)` })
    if (info.hasEmpty) out.push({ value: `${key}:`, label: `${key} (no value)` })
    for (const val of [...info.values].sort()) {
      out.push({ value: `${key}:${val}`, label: `${key}: ${val}` })
    }
  }
  if (current !== '' && !out.some((o) => o.value === current)) {
    out.push({ value: current, label: current })
  }
  return out
}

/** Matches tags using the API contract's three forms: key, key:value, and key:. */
export function matchTagFilter(tags: Tag[], filter: string): boolean {
  if (!filter) return true
  const idx = filter.indexOf(':')
  if (idx < 0) return tags.some((t) => t.key === filter)
  const key = filter.slice(0, idx)
  const val = filter.slice(idx + 1)
  return tags.some((t) => t.key === key && t.value === val)
}

/** Replaces the entries for one server/task/repository id in a TagEntry list. */
export function replaceTagEntries(entries: TagEntry[], kind: TagEntry['kind'], id: number, kept: Tag[]): TagEntry[] {
  return [...entries.filter((e) => !(e.kind === kind && e.id === id)), ...kept.map((t) => ({ kind, id, playbook: '', key: t.key, value: t.value }))]
}
