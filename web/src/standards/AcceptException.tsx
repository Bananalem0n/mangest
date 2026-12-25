// The dialog that accepts one not-met control on one server until a date
// (docs/api-slice-9.md). It asks for a reason, an owner and an expiry,
// with no default expiry, and shows the server's refusal in its own words.

import { useEffect, useState } from 'react'
import { asApiError } from '../api/client.ts'
import type { ProjectCalls } from '../api/project-calls.ts'
import type { AccessPerson, Control } from '../api/types.ts'
import { Dialog, Problem } from '../servers/parts.tsx'
import { checkForm, expiresAt, expiryRange, reasonMax, reasonWarnAt, utf8Bytes, type FormErrors } from './controls-words.ts'

export function AcceptException({
  calls,
  taskId,
  server,
  control,
  onClose,
  onDone,
}: {
  calls: ProjectCalls
  taskId: number
  server: { id: number; name: string }
  control: Control
  onClose: () => void
  onDone: () => void
}) {
  const [people, setPeople] = useState<AccessPerson[] | null>(null)
  const [reason, setReason] = useState('')
  const [owner, setOwner] = useState('')
  const [expires, setExpires] = useState('')
  const [errs, setErrs] = useState<FormErrors>({})
  const [problem, setProblem] = useState('')
  const [busy, setBusy] = useState(false)
  const range = expiryRange()
  const bytesLeft = reasonMax - utf8Bytes(reason.trim())

  // The people of the project, as the Access page lists them; any role may read them.
  useEffect(() => {
    const ctl = new AbortController()
    calls.access({ signal: ctl.signal }).then(
      (a) => {
        if (!ctl.signal.aborted) setPeople(a.people)
      },
      (err: unknown) => {
        if (!ctl.signal.aborted) setProblem(asApiError(err).message)
      },
    )
    return () => ctl.abort()
  }, [calls])

  const save = async () => {
    if (busy) return
    const e = checkForm({ reason, owner, expires })
    setErrs(e)
    if (e.reason || e.owner || e.expires) return
    setBusy(true)
    setProblem('')
    try {
      await calls.acceptException(taskId, { control_id: control.id, server_id: server.id, reason: reason.trim(), owner_user_id: Number(owner), expires_at: expiresAt(expires) })
      onDone()
    } catch (err) {
      setProblem(asApiError(err).message)
      setBusy(false)
    }
  }

  return (
    <Dialog
      small
      title={`Accept on ${server.name}?`}
      sub={control.title}
      onClose={onClose}
      onSubmit={() => void save()}
      foot={
        <>
          <button className="btn" type="button" onClick={onClose} disabled={busy}>
            Cancel
          </button>
          <button className="btn primary" type="submit" disabled={busy}>
            {busy ? 'Saving…' : 'Accept on this server'}
          </button>
        </>
      }
    >
      <div className="field">
        <label htmlFor="ctl-reason">Reason</label>
        <textarea
          id="ctl-reason"
          value={reason}
          aria-describedby="ctl-reason-e"
          aria-invalid={errs.reason ? true : undefined}
          onChange={(e) => setReason(e.target.value)}
        />
        {bytesLeft < reasonWarnAt && (
          <small className="ctl-bytes" aria-live="polite">
            {bytesLeft >= 0 ? `${bytesLeft} ${bytesLeft === 1 ? 'byte' : 'bytes'} left` : `${-bytesLeft} ${-bytesLeft === 1 ? 'byte' : 'bytes'} over`}
          </small>
        )}
        <span className="field-err" id="ctl-reason-e" role="alert">
          {errs.reason}
        </span>
      </div>
      <div className="field">
        <label htmlFor="ctl-owner">Owner</label>
        <select id="ctl-owner" value={owner} aria-describedby="ctl-owner-e" aria-invalid={errs.owner ? true : undefined} onChange={(e) => setOwner(e.target.value)}>
          <option value="">{people ? 'Choose a person' : 'Loading the people…'}</option>
          {(people ?? []).map((p) => (
            <option key={p.user.id} value={String(p.user.id)}>
              {p.user.display_name}
            </option>
          ))}
        </select>
        <span className="field-err" id="ctl-owner-e" role="alert">
          {errs.owner}
        </span>
      </div>
      <div className="field">
        <label htmlFor="ctl-expires">Expires</label>
        <input
          id="ctl-expires"
          type="date"
          min={range.min}
          max={range.max}
          value={expires}
          aria-describedby="ctl-expires-e"
          aria-invalid={errs.expires ? true : undefined}
          onChange={(e) => setExpires(e.target.value)}
        />
        <span className="field-err" id="ctl-expires-e" role="alert">
          {errs.expires}
        </span>
      </div>
      <Problem message={problem} />
    </Dialog>
  )
}
