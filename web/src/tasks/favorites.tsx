// A person's own favorite tasks (docs/api-workspace.md). A favorite only
// points at a task: opening it goes to the task page and its usual checks.

import { useCallback, useEffect, useState } from 'react'
import { asApiError, type ApiError } from '../api/client.ts'
import type { ProjectCalls } from '../api/project-calls.ts'
import type { Favorite, FavoriteSuggestion } from '../api/types.ts'
import { ActionIcon } from '../app/icons.tsx'

export type Favorites = {
  /** null while loading, or when they could not load (the stars then hide). */
  list: Favorite[] | null
  error: ApiError | null
  retry: () => void
  /** save sends the whole new order and keeps what mangest answered. */
  save: (taskIds: number[]) => Promise<void>
  toggle: (taskId: number) => Promise<void>
  /** reorder moves one favorite at once and puts it back if mangest refuses. */
  reorder: (from: number, to: number) => Promise<void>
  /** Suggested tasks not already favorites; empty unless asked for and sent. */
  suggested: FavoriteSuggestion[]
}

/** cleanSuggested keeps well-formed entries once each, whatever an older or newer server sends. */
function cleanSuggested(raw: unknown): FavoriteSuggestion[] {
  if (!Array.isArray(raw)) return []
  const seen = new Set<number>()
  const out: FavoriteSuggestion[] = []
  for (const s of raw as Partial<FavoriteSuggestion>[]) {
    if (!s || !Number.isInteger(s.id) || typeof s.name !== 'string' || seen.has(s.id!)) continue
    seen.add(s.id!)
    out.push({ id: s.id!, name: s.name })
  }
  return out
}

export function useFavorites(calls: ProjectCalls, withSuggestions = false): Favorites {
  const [list, setList] = useState<Favorite[] | null>(null)
  const [suggestedRaw, setSuggested] = useState<FavoriteSuggestion[]>([])
  const [error, setError] = useState<ApiError | null>(null)
  const [attempt, setAttempt] = useState(0)
  useEffect(() => {
    const ctl = new AbortController()
    const read = withSuggestions
      ? calls.favoritesWithSuggestions({ signal: ctl.signal }).then((b) => {
          setSuggested(cleanSuggested(b.suggested))
          return b.favorites
        })
      : calls.favorites({ signal: ctl.signal })
    read.then(
      (l) => {
        setList(l)
        setError(null)
      },
      (err: unknown) => {
        if (!ctl.signal.aborted) setError(asApiError(err))
      },
    )
    return () => ctl.abort()
  }, [calls, attempt, withSuggestions])
  const save = useCallback(async (taskIds: number[]) => setList(await calls.setFavorites(taskIds)), [calls])
  const toggle = useCallback(
    async (taskId: number) => {
      const ids = (list ?? []).map((f) => f.task_id)
      await save(ids.includes(taskId) ? ids.filter((id) => id !== taskId) : [...ids, taskId])
    },
    [list, save],
  )
  const reorder = useCallback(
    async (from: number, to: number) => {
      const before = list
      if (!before || from === to || to < 0 || to >= before.length) return
      const next = [...before]
      next.splice(to, 0, ...next.splice(from, 1))
      setList(next)
      try {
        setList(await calls.orderFavorites(next.map((f) => f.task_id)))
      } catch (err) {
        setList(before)
        throw err
      }
    },
    [calls, list],
  )
  return {
    list,
    error,
    suggested: suggestedRaw.filter((s) => !(list ?? []).some((f) => f.task_id === s.id)),
    retry: () => {
      setError(null)
      setAttempt((n) => n + 1)
    },
    save,
    toggle,
    reorder,
  }
}

/** Star is the favorite toggle of a task row or page; it hides until the favorites load. */
export function Star({ favorites, taskId, name, onError }: { favorites: Favorites; taskId: number; name: string; onError: (message: string) => void }) {
  const [busy, setBusy] = useState(false)
  if (!favorites.list) return null
  const on = favorites.list.some((f) => f.task_id === taskId)
  return (
    <button
      className="ib star"
      type="button"
      aria-label={`Favorite ${name}`}
      aria-pressed={on}
      title={on ? `Remove ${name} from your quick operations` : `Add ${name} to your quick operations on the Overview`}
      disabled={busy}
      onClick={(e) => {
        e.stopPropagation()
        setBusy(true)
        favorites
          .toggle(taskId)
          .catch((err: unknown) => onError(asApiError(err).message))
          .finally(() => setBusy(false))
      }}
    >
      <ActionIcon name="star" />
    </button>
  )
}
