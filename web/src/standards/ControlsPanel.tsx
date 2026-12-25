// The controls one check reported for one server (docs/api-slice-9.md),
// under a cell's panel: not met first, then accepted exceptions, one line of
// counts, and the rest folded behind Show. Advisory only: nothing here
// starts a run or feeds Bring to standard.

import { useEffect, useMemo, useRef, useState } from 'react'
import { asApiError, type ApiError } from '../api/client.ts'
import { projectCalls, type ProjectCalls } from '../api/project-calls.ts'
import type { Control, ControlShown, ControlsReply } from '../api/types.ts'
import { useClient } from '../app/client-context.ts'
import { Confirm, Problem } from '../servers/parts.tsx'
import { ListFailed, ListLoading } from '../tasks/facts.tsx'
import { AcceptException } from './AcceptException.tsx'
import { acceptedLine, countedKinds, expiredLine, foldedKinds, freshness, ofKind, referenceLine, shownWord } from './controls-words.ts'

type Server = { id: number; name: string }

export function ControlsPanel({
  projectId,
  taskId,
  server,
  admin,
  onChanged,
  onControls,
}: {
  projectId: number
  taskId: number
  server: Server
  admin: boolean
  onChanged: () => void
  onControls?: (controls: Control[]) => void
}) {
  const client = useClient()
  const calls = useMemo(() => projectCalls(client, projectId), [client, projectId])
  const [reply, setReply] = useState<ControlsReply | null>(null)
  const [loadError, setLoadError] = useState<ApiError | null>(null)
  const [attempt, setAttempt] = useState(0)
  const [openKinds, setOpenKinds] = useState<Partial<Record<ControlShown, boolean>>>({})
  const [accepting, setAccepting] = useState<Control | null>(null)
  const [revoking, setRevoking] = useState<Control | null>(null)
  // The latest callback is kept in a ref so a new function from the parent
  // does not ask the server again.
  const onControlsRef = useRef(onControls)
  useEffect(() => {
    onControlsRef.current = onControls
  }, [onControls])

  useEffect(() => {
    const ctl = new AbortController()
    calls.controls(taskId, server.id, { signal: ctl.signal }).then(
      (r) => {
        if (ctl.signal.aborted) return
        setReply(r)
        setLoadError(null)
        onControlsRef.current?.(r.controls)
      },
      (err: unknown) => {
        if (!ctl.signal.aborted) setLoadError(asApiError(err))
      },
    )
    return () => ctl.abort()
  }, [calls, taskId, server.id, attempt])

  const reload = () => {
    setAttempt((n) => n + 1)
    onChanged()
  }
  const toggleKind = (k: ControlShown) => setOpenKinds((p) => ({ ...p, [k]: !p[k] }))

  if (reply === null)
    return (
      <section className="ctl" aria-label="Settings the check reported">
        {loadError ? <ListFailed what="the settings the check reported" error={loadError} onRetry={() => setAttempt((n) => n + 1)} /> : <ListLoading what="settings the check reported" />}
      </section>
    )

  const { report, controls } = reply
  const notMet = ofKind(controls, 'not_met')
  const accepted = ofKind(controls, 'accepted_exception')
  const meets = ofKind(controls, 'meets')
  return (
    <section className="ctl" aria-label="Settings the check reported">
      {report.status !== 'accepted' ? (
        report.message && <p className="pg-foot">{report.message}</p>
      ) : (
        <>
          {freshness(report).map((line) => (
            <p className={report.current ? 'pg-foot' : 'pg-foot stale'} key={line}>
              {line}
            </p>
          ))}
          <Group title={shownWord.not_met} rows={notMet} act={admin ? { text: 'Accept on this server', on: setAccepting } : null} />
          <Group title={shownWord.accepted_exception} rows={accepted} act={admin ? { text: 'Revoke', on: setRevoking } : null} />
          <p className="pg-foot ctl-counts">
            {countedKinds.map((k, i) => {
              const n = ofKind(controls, k).length
              const open = !!openKinds[k]
              return (
                <span className="ctl-count-item" key={k}>
                  {i > 0 && <span aria-hidden="true">· </span>}
                  <span>
                    {shownWord[k]} {n}
                  </span>{' '}
                  {n > 0 && (
                    <button
                      className="btn small quiet"
                      type="button"
                      aria-expanded={open}
                      aria-label={`${open ? 'Hide' : 'Show'} the ${n} ${shownWord[k].toLowerCase()} ${n === 1 ? 'setting' : 'settings'}`}
                      onClick={() => toggleKind(k)}
                    >
                      {open ? 'Hide' : 'Show'}
                    </button>
                  )}
                  {/* The spaces keep the line readable as plain text, where the flex gap does not exist. */}
                  {n > 0 && ' '}
                </span>
              )
            })}
          </p>
          <p className="ctl-meets">
            <span>
              {shownWord.meets} {meets.length}
            </span>{' '}
            <button
              className="btn small"
              type="button"
              aria-expanded={!!openKinds.meets}
              aria-label={`${openKinds.meets ? 'Hide' : 'Show'} the ${meets.length} ${meets.length === 1 ? 'setting' : 'settings'} that meet the standard`}
              onClick={() => toggleKind('meets')}
            >
              {openKinds.meets ? 'Hide' : 'Show'}
            </button>
          </p>
          {foldedKinds.map((k) => openKinds[k] && <Group key={k} title={shownWord[k]} rows={ofKind(controls, k)} act={null} />)}
        </>
      )}
      {accepting && <AcceptException calls={calls} taskId={taskId} server={server} control={accepting} onClose={() => setAccepting(null)} onDone={() => { setAccepting(null); reload() }} />}
      {revoking?.exception && <Revoke calls={calls} taskId={taskId} control={revoking} onClose={() => setRevoking(null)} onDone={() => { setRevoking(null); reload() }} />}
    </section>
  )
}

type RowAct = { text: string; on: (c: Control) => void }

/** Group is one heading and its controls; an empty group is left out. */
function Group({ title, rows, act }: { title: string; rows: Control[]; act: RowAct | null }) {
  if (rows.length === 0) return null
  return (
    <div className="ctl-group" data-group={title}>
      <h3>
        {title} <span>({rows.length})</span>
      </h3>
      <ul className="std-list" aria-label={title}>
        {rows.map((c) => (
          <li className="ctl-item" key={c.id} data-control={c.id}>
            <div className="ctl-main">
              <span className="ctl-row">
                <span className="ctl-title">
                  {c.title}
                  {c.observed ? ': ' : ''}
                </span>
                {(c.observed || (c.shown === 'not_met' && c.expected)) && (
                  <span className="ctl-seen">
                    {c.observed && <span className="ctl-obs">{c.observed}</span>}
                    {c.shown === 'not_met' && c.expected && ` (wants ${c.expected})`}
                  </span>
                )}
              </span>
              {c.shown === 'accepted_exception' && c.exception && <p className="ctl-exc">{acceptedLine(c.exception)}</p>}
              {c.shown === 'not_met' && expiredLine(c.exception) && <p className="ctl-exc">{expiredLine(c.exception)}</p>}
              {c.references.length > 0 && (
                <ul className="std-list ctl-refs" aria-label={`References for ${c.title}`}>
                  {c.references.map((r) => (
                    <li key={`${r.source}|${r.edition}|${r.profile}|${r.reference}`}>
                      <span>
                        {referenceLine(r)} ({r.status})
                      </span>
                      {r.limitations && <span className="ctl-ref-lim">{r.limitations}</span>}
                    </li>
                  ))}
                </ul>
              )}
            </div>
            {act && (
              <button className="btn small ctl-act" type="button" onClick={() => act.on(c)}>
                {act.text}
              </button>
            )}
          </li>
        ))}
      </ul>
    </div>
  )
}

function Revoke({ calls, taskId, control, onClose, onDone }: { calls: ProjectCalls; taskId: number; control: Control; onClose: () => void; onDone: () => void }) {
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState('')
  const go = async () => {
    if (busy || !control.exception) return
    setBusy(true)
    setProblem('')
    try {
      await calls.revokeException(taskId, control.exception.id)
      onDone()
    } catch (err) {
      setProblem(asApiError(err).message)
      setBusy(false)
    }
  }
  return (
    <Confirm title={`Revoke the exception for ${control.title}?`} action="Revoke" busy={busy} onCancel={onClose} onConfirm={() => void go()}>
      The setting will show as not met again.
      <Problem message={problem} />
    </Confirm>
  )
}
