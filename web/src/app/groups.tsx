// Groups of rows that fold away: the repositories on the Tasks page and the
// inventory files on the Servers page. Which groups are folded is kept in
// the browser per page and project, so a reload keeps the list as it was.

import type { ReactNode } from 'react'

/** FoldAll is the "Collapse all / Expand all" pair for a list of groups. */
export function FoldAll({ keys, folded, onFold, onOpen }: { keys: string[]; folded: Set<string>; onFold: () => void; onOpen: () => void }) {
  if (keys.length < 2) return null
  const allFolded = keys.every((k) => folded.has(k))
  return (
    <button className="btn quiet small fold-all" type="button" onClick={allFolded ? onOpen : onFold}>
      <Chevron open={!allFolded} />
      {allFolded ? 'Expand all' : 'Collapse all'}
    </button>
  )
}

export function Chevron({ open }: { open: boolean }) {
  return (
    <svg className={open ? 'chev open' : 'chev'} width="12" height="12" viewBox="0 0 12 12" aria-hidden="true">
      <path d="M4.5 2.5L8 6l-3.5 3.5" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" />
    </svg>
  )
}

/** Group is one foldable group: a header with its name and count, then its rows. */
export function Group({
  id,
  title,
  count,
  note,
  open,
  onToggle,
  children,
}: {
  id: string
  title: ReactNode
  count: number
  note?: ReactNode
  open: boolean
  onToggle: () => void
  children: ReactNode
}) {
  const body = `grp-${id.replace(/[^A-Za-z0-9_-]/g, '_')}`
  return (
    <div className="task-group" data-group-key={id}>
      <h3 className="task-group-h">
        <button type="button" className="fold" aria-expanded={open} aria-controls={body} onClick={onToggle}>
          <Chevron open={open} />
          {title} <span className="count">{count}</span>
        </button>
        {note && <span className="group-note">{note}</span>}
      </h3>
      <div id={body} hidden={!open}>
        {children}
      </div>
    </div>
  )
}
