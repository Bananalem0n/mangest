// Small pieces the Servers pages share: icon buttons, the status of a
// server in a row, the toast, the error notice and the confirm step.

import { useEffect, useRef, type ReactNode } from 'react'
import type { Server } from '../api/types.ts'
import { ActionIcon, type ActionName } from '../app/icons.tsx'
import { ago, statusToneOf, statusWord } from './words.ts'

/**
 * IconButton is one of a row's icon buttons. Its label is both the tooltip
 * and the spoken name. A click on it does not also pick the row.
 */
export function IconButton({
  icon,
  label,
  why,
  onClick,
  disabled = false,
  spin = false,
}: {
  icon: ActionName
  label: string
  /** Why the button cannot be used yet, added to its tooltip. */
  why?: string
  onClick?: () => void
  disabled?: boolean
  spin?: boolean
}) {
  return (
    <button
      className={spin ? 'ib spin' : why ? 'ib off' : 'ib'}
      type="button"
      title={why ? `${label}. ${why}` : label}
      aria-label={label}
      disabled={disabled}
      onClick={(e) => {
        e.stopPropagation()
        onClick?.()
      }}
    >
      <ActionIcon name={icon} />
    </button>
  )
}

/** StatusCell is quiet for a ready server and names any other status. */
export function StatusCell({ server, now }: { server: Server; now?: Date }) {
  if (server.status === 'ready') return <span className="faint">Ready</span>
  const at = server.test?.tested_at ?? null
  return (
    <>
      <span className={`state ${statusToneOf(server.status)}`}>
        <i className="dot" />
        {statusWord(server.status)}
      </span>
      {at && server.status !== 'not_tested' && <span className="faint small"> {ago(at, now)}</span>}
    </>
  )
}

export function StatusBadge({ server }: { server: Server }) {
  if (server.status === 'ready') return <span className="muted">Ready</span>
  return <span className={`pill pill-${statusToneOf(server.status)}`}>{statusWord(server.status)}</span>
}

/** Toast says what an action did, for a few seconds. */
export function Toast({ message, onDone }: { message: string; onDone: () => void }) {
  useEffect(() => {
    const t = setTimeout(onDone, 4000)
    return () => clearTimeout(t)
  }, [message, onDone])
  return (
    <div id="toast" className="show" role="status">
      {message}
    </div>
  )
}

/** Problem shows a failed call in the API's own words. */
export function Problem({ message }: { message: string }) {
  if (message === '') return null
  return (
    <p className="notice bad problem" role="alert">
      {message}
    </p>
  )
}

/**
 * Dialog is the page's one dialog: a heading and a
 * line under it, a body that scrolls, and the buttons at the foot. It closes
 * on Escape and on a click outside it, as on Cancel. A dialog that has its
 * own address closes when the address changes, because its page stops
 * drawing it.
 */
export function Dialog({
  title,
  sub,
  children,
  foot,
  small = false,
  className = '',
  onClose,
  onSubmit,
}: {
  title: string
  sub?: ReactNode
  children?: ReactNode
  foot: ReactNode
  small?: boolean
  className?: string
  onClose: () => void
  onSubmit?: () => void
}) {
  const ref = useRef<HTMLDialogElement>(null)
  useEffect(() => {
    const d = ref.current
    if (!d || d.open) return
    if (typeof d.showModal === 'function') d.showModal()
    else d.setAttribute('open', '')
  }, [])
  const inner = (
    <>
      <header className="sheet-head">
        <h2 id="dlg-h">{title}</h2>
        {sub && <p>{sub}</p>}
      </header>
      {children !== undefined && children !== null && children !== false && <div className="sheet-body">{children}</div>}
      <footer className="sheet-foot">{foot}</footer>
    </>
  )
  return (
    <dialog
      ref={ref}
      className={['sheet', small ? 'small' : '', className].filter(Boolean).join(' ')}
      aria-labelledby="dlg-h"
      onCancel={(e) => {
        e.preventDefault()
        onClose()
      }}
      onClick={(e) => {
        if (e.target === e.currentTarget) onClose()
      }}
    >
      {onSubmit ? (
        <form
          className="sheet-form"
          noValidate
          onSubmit={(e) => {
            e.preventDefault()
            onSubmit()
          }}
        >
          {inner}
        </form>
      ) : (
        // A dialog may be drawn inside another form; a form in a form is not allowed.
        <div className="sheet-form">{inner}</div>
      )}
    </dialog>
  )
}

/**
 * Confirm is the step before something that cannot be undone, as the
 * mockup's dialog before a run: the small size of the one Dialog. Escape,
 * a click outside and Cancel all leave it.
 */
export function Confirm({
  title,
  children,
  action,
  icon,
  busy,
  cancel = 'Cancel',
  onCancel,
  onConfirm,
}: {
  title: string
  children: ReactNode
  action: string
  /** An icon for the action's button, such as trash for a removal. */
  icon?: ActionName
  busy: boolean
  cancel?: string
  onCancel: () => void
  onConfirm: () => void
}) {
  return (
    <Dialog
      title={title}
      small
      className="confirm"
      onClose={onCancel}
      foot={
        <>
          <button className="btn" type="button" onClick={onCancel} disabled={busy}>
            {cancel}
          </button>
          <button className="btn primary danger-primary" type="button" onClick={onConfirm} disabled={busy}>
            {icon && <ActionIcon name={icon} />}
            {busy ? 'Working…' : action}
          </button>
        </>
      }
    >
      <div className="muted cf-text">{children}</div>
    </Dialog>
  )
}
