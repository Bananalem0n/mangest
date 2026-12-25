// All exceptions recorded for the selected standard across its servers,
// folded by default and loaded only when first opened.

import { useEffect, useId, useMemo, useState } from 'react'
import { asApiError, type ApiError } from '../api/client.ts'
import { projectCalls } from '../api/project-calls.ts'
import type { Control, ControlException, StandardServer } from '../api/types.ts'
import { useClient } from '../app/client-context.ts'
import { ActionIcon } from '../app/icons.tsx'
import { Problem } from '../servers/parts.tsx'
import { ListFailed, ListLoading } from '../tasks/facts.tsx'
import { day, endsWord } from './controls-words.ts'

const groups: { key: ControlException['state']; title: string }[] = [
  { key: 'active', title: 'Active' },
  { key: 'expired', title: 'Ended' },
  { key: 'revoked', title: 'Revoked' },
]

export function ExceptionsList({
  projectId,
  taskId,
  admin,
  servers,
  controls,
  refreshKey = 0,
  onRevoked,
}: {
  projectId: number
  taskId: number
  admin: boolean
  servers: StandardServer[]
  controls: Control[]
  refreshKey?: number
  onRevoked: () => void
}) {
  const client = useClient()
  const calls = useMemo(() => projectCalls(client, projectId), [client, projectId])
  const bodyId = useId()
  const [open, setOpen] = useState(false)
  const [loadedOnce, setLoadedOnce] = useState(false)
  const [exceptions, setExceptions] = useState<ControlException[] | null>(null)
  const [loadError, setLoadError] = useState<ApiError | null>(null)
  const [attempt, setAttempt] = useState(0)
  const [busyId, setBusyId] = useState<number | null>(null)
  const [revokeError, setRevokeError] = useState('')

  useEffect(() => {
    if (!loadedOnce) return
    const ctl = new AbortController()
    calls.controlExceptions(taskId, { signal: ctl.signal }).then(
      (r) => {
        if (ctl.signal.aborted) return
        setExceptions(r.exceptions)
        setLoadError(null)
      },
      (err: unknown) => {
        if (!ctl.signal.aborted) setLoadError(asApiError(err))
      },
    )
    return () => ctl.abort()
  }, [calls, taskId, loadedOnce, attempt, refreshKey])

  const controlTitle = (id: string) => controls.find((c) => c.id === id)?.title ?? id
  const serverName = (id: number) => servers.find((s) => s.id === id)?.name ?? `Server #${id}`

  const revoke = async (e: ControlException) => {
    if (busyId !== null) return
    setBusyId(e.id)
    setRevokeError('')
    try {
      await calls.revokeException(taskId, e.id)
      setAttempt((n) => n + 1)
      onRevoked()
    } catch (err) {
      setRevokeError(asApiError(err).message)
    } finally {
      setBusyId(null)
    }
  }

  return (
    <section className="ctl-exceptions fold" aria-label="Exceptions for this standard">
      <div className="fold-h">
        <button className="fold-btn" type="button" aria-expanded={open} aria-controls={bodyId} onClick={() => { setOpen((v) => !v); setLoadedOnce(true) }}>
          <span className="chev" aria-hidden="true">
            <ActionIcon name="chev" />
          </span>
          <span className="fold-t">
            {exceptions === null ? 'Exceptions for this standard' : `Exceptions for this standard (${exceptions.length})`}
          </span>
        </button>
      </div>
      <div className="fold-b" id={bodyId} hidden={!open}>
        <Problem message={revokeError} />
        {exceptions === null ? (
          loadError ? (
            <ListFailed what="the exceptions for this standard" error={loadError} onRetry={() => setAttempt((n) => n + 1)} />
          ) : (
            <ListLoading what="exceptions for this standard" />
          )
        ) : exceptions.length === 0 ? (
          <p className="pg-foot">No exceptions have been recorded for this standard.</p>
        ) : (
          groups.map((g) => {
            const rows = exceptions.filter((e) => e.state === g.key)
            if (rows.length === 0) return null
            return (
              <div className="ctl-group" key={g.key} data-group={g.title}>
                <h3>
                  {g.title} <span>({rows.length})</span>
                </h3>
                <ul className="std-list" aria-label={g.title}>
                  {rows.map((e) => {
                    const ends = endsWord(e)
                    return (
                      <li className="ctl-item" key={e.id} data-exception={e.id}>
                        <div className="ctl-main">
                          <span className="ctl-title">{controlTitle(e.control_id)}</span>
                          <div className="ctl-exc-meta">
                            <span>{serverName(e.server_id)}</span>
                            <span>owner {e.owner.name}</span>
                            <span>until {day(e.expires_at)}</span>
                            {ends && <span className="pill pill-warning">{ends}</span>}
                          </div>
                          <p className="ctl-exc">“{e.reason}”</p>
                        </div>
                        {admin && e.state === 'active' && (
                          <button className="btn small ctl-act" type="button" disabled={busyId === e.id} onClick={() => void revoke(e)}>
                            {busyId === e.id ? 'Revoking…' : 'Revoke'}
                          </button>
                        )}
                      </li>
                    )
                  })}
                </ul>
              </div>
            )
          })
        )}
      </div>
    </section>
  )
}
