// Shared tag filter control matching docs/api-slice-3.md ("Filtering a list"):
// offers key (any value), key:value (exact value), and key: (empty value).

import type { TagEntry } from '../api/types.ts'
import { tagFilterOptions } from './tag-filter.ts'

export function TagFilter({
  id,
  entries,
  value,
  onChange,
}: {
  id: string
  entries: TagEntry[]
  value: string
  onChange: (tag: string) => void
}) {
  if (entries.length === 0 && value === '') return null
  const opts = tagFilterOptions(entries, value)
  return (
    <>
      <label className="vh" htmlFor={id}>
        Tag
      </label>
      <select id={id} className="f-sel" value={value} onChange={(e) => onChange(e.target.value)}>
        <option value="">Any tag</option>
        {opts.map((o) => (
          <option key={o.value} value={o.value}>
            {o.label}
          </option>
        ))}
      </select>
    </>
  )
}
