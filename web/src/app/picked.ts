// The row chosen for the details rail on the right of a list,
// and a dialog open over it, kept in the address: base/6 is row 6, base/6/edit its edit dialog, base/new a new
// one. A reload or a shared link opens the same row or dialog; Back closes a
// dialog, because opening it was a step in the history.

import { useCallback, type KeyboardEvent } from 'react'
import { useLocation, useNavigate } from 'react-router'
import { parseId } from './paths.ts'

export type Picked = {
  /** The chosen row's id, or null. */
  id: number | null
  /** What follows base in the address, as parts: ['6', 'edit'], ['new']. */
  rest: string[]
  /** pick chooses a row: base/id. */
  pick: (id: number) => void
  /** open opens a dialog over the page: base/sub. */
  open: (sub: string) => void
  /** close leaves a dialog: Back when the page opened it, else the address under it. */
  close: () => void
  /** done leaves a dialog for an address, in its place in the history. */
  done: (sub?: string) => void
}

const opened = (state: unknown) => (state as { dialog?: boolean } | null)?.dialog === true

export function usePicked(base: string): Picked {
  const { pathname, state } = useLocation()
  const navigate = useNavigate()
  const rest = pathname.startsWith(base) ? pathname.slice(base.length).split('/').filter(Boolean) : []
  const id = parseId(rest[0])
  const pick = useCallback((n: number) => navigate(`${base}/${n}`), [base, navigate])
  const open = useCallback((sub: string) => navigate(`${base}/${sub}`, { state: { dialog: true } }), [base, navigate])
  const parent = rest.length > 1 ? `${base}/${rest.slice(0, -1).join('/')}` : base
  const close = useCallback(() => {
    if (opened(state)) navigate(-1)
    else navigate(parent, { replace: true })
  }, [state, parent, navigate])
  const done = useCallback((sub?: string) => navigate(sub ? `${base}/${sub}` : base, { replace: true }), [base, navigate])
  return { id, rest, pick, open, close, done }
}

/** pickRow is what makes a table row choose itself for the rail, by click, Enter or Space. */
export function pickRow(label: string, selected: boolean, onPick: () => void, extra = '') {
  return {
    className: ['click', selected ? 'sel' : '', extra].filter(Boolean).join(' '),
    tabIndex: 0,
    'aria-label': label,
    'aria-current': selected ? ('true' as const) : undefined,
    onClick: onPick,
    onKeyDown: (e: KeyboardEvent<HTMLTableRowElement>) => {
      if (e.target !== e.currentTarget) return
      if (e.key === 'Enter' || e.key === ' ') {
        e.preventDefault()
        onPick()
      }
    },
  }
}
