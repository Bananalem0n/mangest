// Which foldable groups are folded, kept in the browser per page and project.

import { useCallback, useState } from 'react'

function read(key: string): Set<string> {
  try {
    const v = JSON.parse(localStorage.getItem(key) ?? '[]')
    return new Set(Array.isArray(v) ? v.map(String) : [])
  } catch {
    return new Set()
  }
}

/** useFolded is the set of folded group keys, kept under storageKey. */
export function useFolded(storageKey: string) {
  const [folded, setFolded] = useState<Set<string>>(() => read(storageKey))
  const save = useCallback(
    (next: Set<string>) => {
      setFolded(next)
      try {
        localStorage.setItem(storageKey, JSON.stringify([...next]))
      } catch {
        // A browser that keeps nothing still folds, until the next reload.
      }
    },
    [storageKey],
  )
  const toggle = (k: string) => {
    const next = new Set(folded)
    if (next.has(k)) next.delete(k)
    else next.add(k)
    save(next)
  }
  return { folded, toggle, foldAll: (keys: string[]) => save(new Set(keys)), openAll: () => save(new Set()) }
}

